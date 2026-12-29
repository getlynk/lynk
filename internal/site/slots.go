package site

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
)

type disks struct {
	Boot  string
	Paths map[string]string
}

func (d disks) current() bool {
	if d.Boot == "" || d.Boot != bootID() {
		return false
	}
	for path, id := range d.Paths {
		if id == "" || fileID(path) != id {
			return false
		}
	}
	return true
}
func fileID(path string) string {
	var st syscall.Stat_t
	if syscall.Stat(path, &st) != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}
func (s Site) guarded() bool { return containerized(s) && (len(s.Data) > 0 || len(s.WaitFor) > 0) }
func (s Site) disks() disks {
	d := disks{bootID(), map[string]string{}}
	for _, p := range s.WaitFor {
		d.Paths[p] = fileID(p)
	}
	for _, v := range s.Data {
		d.Paths[v.Host] = fileID(v.Host)
	}
	return d
}
func (s Site) matches(d deployment) bool {
	return !s.guarded() || d.Disks.current() && maps.Equal(s.disks().Paths, d.Disks.Paths)
}
func (j *job) access(ctx context.Context, s Site) error {
	if !containerized(s) {
		return nil
	}
	if err := mounted(s); err != nil {
		return err
	}
	for _, f := range s.Data {
		if e := safeMount(j.Node, f.Host); e != nil {
			return e
		}
		script := `ls -A . >/dev/null`
		var restoreTime func()
		if !f.Read {
			// Docker Desktop's touch rounds directory times to whole seconds.
			restoreTime = keepDesktopTime(f.Host)
			script += `; at=$(date -r . +%s.%N); tmp=$(mktemp .lynk-transfer-XXXXXXXX); rm "$tmp"; touch -m -d "@$at" . || true`
		}
		if err := j.volume(ctx, f.Host, !f.Read, nil, nil, script); err != nil {
			var st syscall.Stat_t
			_ = syscall.Stat(f.Host, &st)
			return fmt.Errorf("Docker cannot access %s (owner %d:%d). Change the machine's docker setting or change the folder owner: %w", f.Host, st.Uid, st.Gid, err)
		}
		if restoreTime != nil {
			restoreTime()
		}
	}
	return nil
}

// unusable tells that a data folder is gone or its disk went read-only, while the machine still answers.
func (j *job) unusable(ctx context.Context, s Site) bool {
	for _, f := range s.Data {
		if _, e := os.Stat(f.Host); os.IsNotExist(e) {
			return true
		}
	}
	e := j.access(ctx, s)
	return e != nil && strings.Contains(e.Error(), "Read-only file system")
}

// alone refuses to start on a folder that a container from elsewhere writes to, such as the stack before LYNK.
func (j *job) alone(ctx context.Context, s Site) error {
	if !containerized(s) || len(s.Data) == 0 {
		return nil
	}
	var out string
	for try := 0; ; try++ {
		ids, e := docker.Output(ctx, j.Node, "ps", "-q")
		if e != nil || strings.TrimSpace(ids) == "" {
			return e
		}
		out, e = docker.Output(ctx, j.Node, append([]string{"inspect", "--format", `{{json .Name}} {{json .Config.Labels}} {{json .Mounts}}`}, strings.Fields(ids)...)...)
		if e == nil {
			break
		}
		if try == 3 { // one can end between the two questions
			return e
		}
	}
	in := json.NewDecoder(strings.NewReader(out))
	for in.More() {
		var name string
		var labels map[string]string
		var mounted []struct {
			Source string
			RW     bool
		}
		if e := errors.Join(in.Decode(&name), in.Decode(&labels), in.Decode(&mounted)); e != nil {
			return e
		}
		project := labels["com.docker.compose.project"]
		if project == "lynk-"+j.name || strings.HasPrefix(name, "/"+helperPrefix) {
			continue
		}
		for _, m := range mounted {
			for _, f := range s.Data {
				if m.RW && !f.Read && m.Source != "" && inside(f.Host, strings.TrimPrefix(m.Source, "/host_mnt")) {
					what := "Stop it with docker stop " + strings.TrimPrefix(name, "/")
					if project != "" {
						what = "Run docker compose down for the project " + project
					}
					return fmt.Errorf("the container %s still writes to %s. %s first", strings.TrimPrefix(name, "/"), f.Host, what)
				}
			}
		}
	}
	return nil
}
func managedPath(n *node.Node, name, kind, path string) string {
	return n.Data("sites", name, "data", ".lynk-"+kind, fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.Clean(path)))))
}
func disk(path string) string {
	if real, e := filepath.EvalSymlinks(path); e == nil {
		path = real
	}
	for filepath.IsAbs(path) && path != "/" {
		if isMount(path) {
			return path
		}
		path = filepath.Dir(path)
	}
	return ""
}
func mounts(s *Site) error {
	for _, v := range s.Data {
		stat, e := os.Stat(v.Host)
		if e != nil && !os.IsNotExist(e) {
			return fmt.Errorf("LYNK's account cannot reach %s. Let it pass through the folders above, for each: sudo setfacl -m u:$USER:x FOLDER (%w)", v.Host, e)
		}
		if e != nil || !stat.IsDir() {
			return fmt.Errorf("data folder missing: %s", v.Host)
		}
		if m := disk(v.Host); m != "" && !slices.Contains(s.WaitFor, m) {
			s.WaitFor = append(s.WaitFor, m)
		}
	}
	return mounted(*s)
}
func prepareImages(ctx context.Context, n *node.Node, s *Site, d *deployment, doc object) error {
	if err := inspectImages(ctx, n, s, d, doc); err != nil {
		return err
	}
	return openVolumes(ctx, n, s.Name, doc)
}
func inspectImages(ctx context.Context, n *node.Node, s *Site, d *deployment, doc object) error {
	if err := mounts(s); err != nil {
		return err
	}
	images := map[string]string{}
	for key, raw := range doc["services"].(object) {
		a := raw.(object)
		image, _ := a["image"].(string)
		if strings.Contains(image, "$") {
			out, e := compose(ctx, n, s.Name, *d, "config", "--images", key)
			if e != nil {
				return e
			}
			image = strings.TrimSpace(out)
			images[key] = image
		}
		inspect := func() (string, error) {
			return docker.Output(ctx, n, "image", "inspect", "--format", "{{json .Config.Volumes}}", image)
		}
		out, err := inspect()
		if err != nil {
			if _, err = compose(ctx, n, s.Name, *d, "pull", key); err != nil {
				return err
			}
			out, err = inspect()
			if err != nil {
				return errors.New("cannot inspect service image")
			}
		}
		var declared map[string]any
		if json.Unmarshal([]byte(out), &declared) != nil {
			return errors.New("cannot read image volumes")
		}
		volumes, _ := a["volumes"].([]any)
		for target := range declared {
			if slices.ContainsFunc(volumes, func(v any) bool { return v.(object)["target"] == target }) {
				continue
			}
			host := managedPath(n, s.Name, "image", strings.TrimSuffix(key, "-"+d.Slot)+target)

			volumes = append(volumes, object{"type": "bind", "source": host, "target": target, "bind": object{"create_host_path": false}})
		}
		if len(volumes) > 0 {
			a["volumes"] = volumes
		}
		if a["build"] != nil {
			d.Images = append(d.Images, image)
		}
	}
	if err := node.WriteJSON(d.File, doc); err != nil {
		return err
	}
	for key, image := range images {
		doc["services"].(object)[key].(object)["image"] = image
	}
	return nil
}

func openVolumes(ctx context.Context, n *node.Node, name string, doc object) error {
	for _, raw := range doc["services"].(object) {
		a := raw.(object)
		image, _ := a["image"].(string)
		volumes, _ := a["volumes"].([]any)
		for _, v := range volumes {
			mount, _ := v.(object)
			host, _ := mount["source"].(string)
			target, _ := mount["target"].(string)
			if mount["type"] == "bind" && strings.HasPrefix(host, n.Data("sites", name, "data")+"/") {
				if err := openFolder(host); err != nil {
					return err
				}
				if err := populate(ctx, n, image, target, host); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// populate gives a new data folder what the image has at that place, and its owner, as Docker does with a new volume.
// Without it a program that is not root could not write there.
func populate(ctx context.Context, n *node.Node, image, target, host string) error {
	if files, e := os.ReadDir(host); e != nil || len(files) > 0 { // unreadable: the program in the container has it already
		return nil
	}
	id, e := docker.Output(ctx, n, "create", "--network", "none", image, "true")
	if e != nil {
		return fmt.Errorf("prepare data folder for %s: %w", target, e)
	}
	defer docker.Command(context.WithoutCancel(ctx), n, "rm", "-fv", id).Run()
	from := docker.Command(ctx, n, "cp", id+":"+target+"/.", "-")
	to := docker.Command(ctx, n, "run", "--rm", "-i", "--network", "none", "--mount", "type=bind,src="+host+",dst=/work", "--entrypoint", "tar", volumeImage, "-xp", "--numeric-owner", "-C", "/work")
	pipe, e := from.StdoutPipe()
	if e != nil {
		return e
	}
	var why, why2 bytes.Buffer
	from.Stderr, to.Stderr = &why, &why2
	if e = from.Start(); e != nil {
		return e
	}
	files := bufio.NewReader(pipe)
	if _, e = files.Peek(1); e != nil { // the image has no such folder
		_ = from.Wait()
		return nil
	}
	to.Stdin = files
	if e = errors.Join(to.Run(), from.Wait()); e != nil {
		return fmt.Errorf("prepare data folder for %s: %w: %.300s", target, e, why.String()+why2.String())
	}
	return nil
}

func owns(ctx context.Context, n *node.Node, id, target string) bool {
	ok, _ := ownership(ctx, n, id, target)
	return ok
}
func ownership(ctx context.Context, n *node.Node, id, target string) (bool, bool) {
	if len(id) != 64 {
		return false, true
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, e := docker.Output(ctx, n, "inspect", "--type", "container", "--format", "{{if .State.Running}}{{json .NetworkSettings.Ports}}{{end}}", id)
	var ports map[string][]struct{ HostIp, HostPort string }
	if e != nil {
		return false, strings.Contains(strings.ToLower(e.Error()), "no such")
	}
	if out == "" {
		return false, true
	}
	if json.Unmarshal([]byte(out), &ports) != nil {
		return false, false
	}
	for port, bindings := range ports {
		for _, b := range bindings {
			if strings.HasSuffix(port, "/tcp") && b.HostIp == "127.0.0.1" && target == "http://"+net.JoinHostPort(b.HostIp, b.HostPort) {
				return true, true
			}
		}
	}
	return false, true
}
func exclusive(ctx context.Context, n *node.Node, name string, d deployment) error {
	root := n.Data("sites", name)
	var rec restoreRecord
	if exists(filepath.Join(root, journal)) && (read(filepath.Join(root, journal), &rec) != nil || rec.Step != "swapped" || rec.Next != nil) {
		return errors.New("unfinished site switch. Resolve it before starting")
	}
	runs := filepath.Join(root, "runs")
	slots, e := os.ReadDir(runs)
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	for _, entry := range slots {
		if !entry.IsDir() || entry.Name() == d.Slot {
			continue
		}
		other := deployment{File: filepath.Join(runs, entry.Name(), "compose.json"), Slot: entry.Name(), Profiles: []string{"*"}}
		if exists(other.File) {
			if e = down(ctx, n, name, other); e != nil {
				return e
			}
		}
	}
	out, e := docker.Output(ctx, n, "ps", "-a", "--filter", "label=com.docker.compose.project=lynk-"+name, "--format", `{{.Label "com.docker.compose.service"}}`)
	if e != nil {
		return errors.New("cannot confirm the old services stopped")
	}
	for _, service := range strings.Fields(out) {
		if !strings.HasSuffix(service, "-"+d.Slot) {
			return errors.New("another slot still exists. Refusing to start")
		}
	}
	return nil
}
func startSlot(ctx context.Context, n *node.Node, s Site, d *deployment) error {
	if err := exclusive(ctx, n, s.Name, *d); err != nil {
		return err
	}
	if d.Port == 0 {
		l, e := net.Listen("tcp", "127.0.0.1:0")
		if e != nil {
			return e
		}
		d.Port = l.Addr().(*net.TCPAddr).Port
		l.Close()
		var doc struct {
			Services                   map[string]object
			Networks, Configs, Secrets object
		}
		if err := read(d.File, &doc); err != nil {
			return err
		}
		a := doc.Services[s.Service+"-"+d.Slot]
		if a == nil {
			return errors.New("missing web service")
		}
		a["ports"] = []string{local(d.Port) + ":" + strconv.Itoa(s.Inner)}
		config := object{"services": doc.Services, "networks": doc.Networks}
		if doc.Secrets != nil {
			config["secrets"] = doc.Secrets
		}
		if doc.Configs != nil {
			config["configs"] = doc.Configs
		}
		if e = node.WriteJSON(d.File, config); e != nil {
			return e
		}
	}
	if err := mounted(s); err != nil {
		return err
	}
	args := []string{"up", "-d", "--no-build", "--pull", "never"}
	if s.guarded() {
		args = append(args, "--force-recreate")
		d.Disks = s.disks()
		if !d.Disks.current() {
			return errors.New("cannot identify data disk or boot")
		}
	}
	if _, err := compose(ctx, n, s.Name, *d, args...); err != nil {
		return err
	}
	d.Target = "http://" + local(d.Port)
	until := s.deadline(ctx)
	for attempt := 0; ; attempt++ {
		err := servicesReady(ctx, n, s, *d)
		if err == nil {
			id, e := compose(ctx, n, s.Name, *d, "ps", "-q", s.Service+"-"+d.Slot)
			if e != nil {
				return e
			}
			d.ID = strings.TrimSpace(id)
			if owns(ctx, n, d.ID, d.Target) {
				return nil
			}
			err = errStarting
		}
		if attempt%10 == 0 {
			if log, ok := ctx.Value(logKey{}).(func(string)); ok {
				log(s.waiting(until, err))
			}
		}
		if !errors.Is(err, errStarting) || time.Now().After(until) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

var errStarting = errors.New("services still starting")

func servicesReady(ctx context.Context, n *node.Node, s Site, d deployment) error {
	expected, e := compose(ctx, n, s.Name, d, "config", "--services")
	if e != nil {
		return e
	}
	out, e := compose(ctx, n, s.Name, d, "ps", "-a", "--format", "json")
	if e != nil {
		return e
	}
	dec := json.NewDecoder(strings.NewReader(out))
	seen := map[string]bool{}
	starting := ""
	for dec.More() {
		var row struct {
			State, Health, Service string
			ExitCode               int
		}
		if err := dec.Decode(&row); err != nil {
			return err
		}
		seen[row.Service] = true
		if row.State == "exited" && row.ExitCode == 0 && row.Service != s.Service+"-"+d.Slot {
			continue
		}
		if row.State == "running" && row.Health == "starting" || row.State == "created" || row.State == "restarting" {
			starting = row.Service
			continue
		}
		if row.State != "running" || row.Health == "unhealthy" {
			return fmt.Errorf("%s is %s %s", row.Service, row.State, row.Health)
		}
	}
	if starting != "" {
		return fmt.Errorf("%s: %w", starting, errStarting)
	}
	for _, key := range strings.Fields(expected) {
		if !seen[key] {
			return errors.New("missing service " + key)
		}
	}
	return nil
}

// The disk may disappear for an entire check before a replacement arrives.
func (j *job) checkReplacement(ctx context.Context, s Site) error {
	if !s.guarded() {
		return nil
	}
	prev := j.live.Disks
	if j.live.File == "" {
		_ = read(j.path("last-disks.json"), &prev)
	}
	for _, v := range s.Data {
		id := prev.Paths[v.Host]
		if now := fileID(v.Host); id == "" || now == "" || id == now {
			continue
		}
		var files bytes.Buffer
		if err := j.volume(ctx, v.Host, false, nil, &files, `find . -mindepth 1 -maxdepth 1 ! -name lost+found ! -name '.lynk-*' -print -quit`); err != nil {
			return err
		}
		if files.Len() != 0 {
			continue
		}
		msg := fmt.Sprintf("%s is empty on a replacement disk. Backups are paused. Use site restore %s or site start %s if this is intended", v.Host, s.Name, s.Name)
		if err := node.WriteFile(j.path("check-data"), []byte(msg)); err != nil {
			return err
		}
		if j.live.File != "" {
			if err := j.stop(ctx); err != nil {
				return err
			}
		}
		j.st.State = "waiting"
		j.st.Text = msg
		j.tell()
		return errors.New(msg)
	}
	return nil
}
