package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

// Jobs on a Mac: Xcode and the simulators work in no container, so the job runs as the person, in a folder that goes afterwards.

type process struct {
	Run
	PID int
}

func (w *worker) folder(id string) string { return w.d.Data("runner", "runs", id) }

func (w *worker) native(ctx context.Context, o order) error {
	if runtime.GOOS != "darwin" {
		return errors.New(w.d.Name + " is no Mac")
	}
	if o.Runner.Public {
		return notPrivate{o.Runner}
	}
	program, err := w.program(ctx)
	if err != nil {
		return fmt.Errorf("could not get GitHub's runner: %w", err)
	}
	dir := w.folder(o.ID)
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "/bin/cp", "-Rc", program, dir).CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return fmt.Errorf("could not copy GitHub's runner: %s", strings.TrimSpace(string(out)))
	}
	return w.launch(o, dir, "/usr/bin/caffeinate", "-i", "/usr/bin/nice", "-n", "5", "./run.sh")
}

func (w *worker) launch(o order, dir string, argv ...string) error {
	_ = os.MkdirAll(w.d.State("runner-logs"), 0700)
	log, err := os.OpenFile(w.log(o.ID), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
	cmd.Env = append(os.Environ(), jitName+"="+o.JIT, "RUNNER_TOOL_CACHE="+w.d.Data("runner", "tools"), "AGENT_TOOLSDIRECTORY="+w.d.Data("runner", "tools"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	p := process{Run{ID: o.ID, Runner: o.Runner.Name, Machine: w.d.Name, Since: time.Now(), State: "running"}, cmd.Process.Pid}
	if err := node.WriteJSON(filepath.Join(dir, "lynk.json"), p); err != nil {
		_ = syscall.Kill(-p.PID, syscall.SIGKILL)
		return err
	}
	return nil
}

// lives: a process number may be somebody else's by now, so its age counts too.
func (p process) lives() bool {
	return p.PID > 1 && syscall.Kill(-p.PID, 0) == nil && began(p.PID, p.Since)
}

func began(pid int, since time.Time) bool {
	out, err := exec.Command("ps", "-o", "etime=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	var age time.Duration
	days, rest, ok := strings.Cut(strings.TrimSpace(string(out)), "-")
	if !ok {
		days, rest = "0", days
	}
	d, _ := strconv.Atoi(days)
	for part := range strings.SplitSeq(rest, ":") {
		n, _ := strconv.Atoi(part)
		age = age*60 + time.Duration(n)
	}
	first := time.Now().Add(-age*time.Second - time.Duration(d)*24*time.Hour)
	return first.Sub(since).Abs() < 2*time.Minute
}

func (w *worker) processes() []process {
	files, _ := filepath.Glob(w.folder("*") + "/lynk.json")
	var out []process
	for _, f := range files {
		var p process
		if raw, err := os.ReadFile(f); err == nil && json.Unmarshal(raw, &p) == nil && p.ID == filepath.Base(filepath.Dir(f)) {
			out = append(out, p)
		}
	}
	return out
}

func (w *worker) natives() []Run {
	var out []Run
	for _, p := range w.processes() {
		if p.lives() {
			p.native = true
			out = append(out, p.Run)
			continue
		}
		output, _ := os.ReadFile(w.log(p.ID))
		exit := 0
		if !strings.Contains(string(output), "Running job") {
			exit = 1
		}
		w.ended(p.Run, exit, output)
		_ = remove(w.folder(p.ID))
	}
	return out
}

// end stops one of the processes here.
func (w *worker) end(id string) (found bool, err error) {
	for _, p := range w.processes() {
		if p.ID != id {
			continue
		}
		if p.lives() {
			_ = syscall.Kill(-p.PID, syscall.SIGINT) // the runner tells GitHub and ends the job
			for range 40 {
				if !p.lives() {
					break
				}
				time.Sleep(250 * time.Millisecond)
			}
			_ = syscall.Kill(-p.PID, syscall.SIGKILL)
		}
		return true, remove(w.folder(id))
	}
	return false, nil
}

// remove also manages folders that a job made read-only, such as Go's.
func remove(dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if e != nil && e.IsDir() {
			_ = os.Chmod(p, 0700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// program is GitHub's runner, unpacked. A new version is looked for once a day.
func (w *worker) program(ctx context.Context) (string, error) {
	w.build.Lock()
	defer w.build.Unlock()
	have, _ := filepath.Glob(w.d.Data("runner", "actions-*"))
	have = slices.DeleteFunc(have, func(p string) bool { return strings.HasSuffix(p, ".new") })
	last := ""
	if len(have) > 0 {
		last = slices.MaxFunc(have, func(a, b string) int { return modified(a).Compare(modified(b)) })
	}
	if last != "" && time.Since(modified(last)) < 24*time.Hour {
		return last, nil
	}
	dir, err := w.fetch(ctx)
	if err != nil {
		if last != "" && time.Since(modified(last)) < 14*24*time.Hour {
			return last, nil // GitHub takes it for a month
		}
		return "", err
	}
	_ = os.Chtimes(dir, time.Now(), time.Now())
	for _, old := range have {
		if old != dir {
			_ = remove(old)
		}
	}
	return dir, nil
}

func modified(p string) time.Time {
	if i, err := os.Stat(p); err == nil {
		return i.ModTime()
	}
	return time.Time{}
}

func (w *worker) fetch(ctx context.Context) (string, error) {
	get := func(url string) (io.ReadCloser, error) {
		q, err := http.NewRequestWithContext(ctx, "GET", url, nil)
		if err != nil {
			return nil, err
		}
		q.Header.Set("User-Agent", "lynk")
		r, err := http.DefaultClient.Do(q)
		if err != nil {
			return nil, err
		}
		if r.StatusCode != 200 {
			r.Body.Close()
			return nil, fmt.Errorf("%s answered %s", q.URL.Host, r.Status)
		}
		return r.Body, nil
	}
	body, err := get("https://api.github.com/repos/actions/runner/releases/latest")
	if err != nil {
		return "", err
	}
	var latest struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name   string
			Digest string
			URL    string `json:"browser_download_url"`
		}
	}
	err = json.NewDecoder(io.LimitReader(body, 4<<20)).Decode(&latest)
	body.Close()
	if err != nil {
		return "", err
	}
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	version := strings.TrimPrefix(latest.Tag, "v")
	name := fmt.Sprintf("actions-runner-osx-%s-%s.tar.gz", arch, version)
	i := slices.IndexFunc(latest.Assets, func(a struct {
		Name   string
		Digest string
		URL    string `json:"browser_download_url"`
	}) bool {
		return a.Name == name
	})
	if i < 0 || version != filepath.Base(version) {
		return "", errors.New("the latest release has no " + name)
	}
	dir := w.d.Data("runner", "actions-"+version)
	if _, err := os.Stat(dir); err == nil {
		return dir, nil
	}
	if body, err = get(latest.Assets[i].URL); err != nil {
		return "", err
	}
	defer body.Close()
	fresh := dir + ".new"
	_ = remove(fresh)
	if err := os.MkdirAll(fresh, 0700); err != nil {
		return "", err
	}
	defer remove(fresh)
	pack := filepath.Join(fresh, "pack.tar.gz")
	file, err := os.Create(pack)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(file, sum), body)
	if err = errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	if got := fmt.Sprintf("sha256:%x", sum.Sum(nil)); got != latest.Assets[i].Digest {
		return "", errors.New("the download is not what GitHub says it is")
	}
	if out, err := exec.CommandContext(ctx, "/usr/bin/tar", "-xzf", pack, "-C", fresh).CombinedOutput(); err != nil {
		return "", fmt.Errorf("could not unpack it: %s", strings.TrimSpace(string(out)))
	}
	_ = os.Remove(pack)
	return dir, os.Rename(fresh, dir)
}
