package site

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/service"
	"github.com/getlynk/lynk/internal/settings"
)

type deployment struct {
	Disks                    disks
	ID                       string
	Port                     int
	Images                   []string
	Profiles                 []string `json:"profiles,omitempty"`
	Version                  int
	Root, Target, File, Slot string
	Unit                     string `json:"unit,omitempty"`
}
type release struct {
	Version
	Left                                       []DataMount `json:"left,omitempty"`
	Kind, To, Compose, Docker, Service, Health string
	Inner                                      int
	Server                                     *devServer `json:"server,omitempty"`
}

func read(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type manager struct {
	afterSwap func(int) error
	*node.Daemon
	starting sync.Map
	busy     sync.Map
	mu       sync.Mutex
	told     Told
	lookups  map[string]int
}
type job struct {
	omit     map[string]bool
	skipped  []string
	warnings []string
	*manager
	name, dir string
	st        State
	live      deployment
	receiving bool
	priming   bool
	resumed   bool
	prev      snapshot
}

func (m *manager) lock(name string) *job {
	if _, loaded := m.busy.LoadOrStore(name, true); loaded {
		return nil
	}
	j := &job{manager: m, name: name, dir: m.Data("sites", name)}
	read(j.path("state.json"), &j.st)
	read(j.path("live.json"), &j.live)
	return j
}
func (j *job) unlock()                     { j.busy.Delete(j.name) }
func (j *job) path(parts ...string) string { return filepath.Join(j.dir, filepath.Join(parts...)) }
func (j *job) version(v int) string        { return j.path("versions", strconv.Itoa(v)) }
func (j *job) tell() {
	j.st.Env, _ = envNames(fileBytes(j.path("env")))
	j.st.Keys = keyStatus(j.st.Keys, j.st.Env)
	node.WriteJSON(j.path("state.json"), j.st)
	j.mu.Lock()
	defer j.mu.Unlock()
	cp := j.st
	cp.Progress = j.told[j.name].Progress
	cp.Steps = slices.Clone(j.st.Steps)
	cp.Versions = slices.Clone(j.st.Versions)
	j.told[j.name] = cp
	j.Tell("sites", j.told)
}
func fileBytes(path string) []byte { b, _ := os.ReadFile(path); return b }
func (j *job) forget() {
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.told, j.name)
	j.Tell("sites", j.told)
}
func (j *job) step(name string, do func() error) error {
	j.st.Steps = append(j.st.Steps, Step{Name: name, Start: time.Now(), State: "running"})
	j.tell()
	err := do()
	p := &j.st.Steps[len(j.st.Steps)-1]
	p.End = time.Now()
	p.State = "done"
	if p.Text != "" {
		p.Text += "\n"
	}
	p.Text += "Completed in " + p.End.Sub(p.Start).Round(time.Millisecond).String()
	if err != nil {
		p.State = "failed"
		p.Text = err.Error()
	}
	j.tell()
	return err
}

// removed also takes the site out of every task. Another site under this name must not get its permissions.
func removed(f settings.Files, name string) map[string]string {
	changes := map[string]string{"sites/" + name + ".yaml": ""}
	for _, t := range f.Tasks() {
		if slices.Contains(t.Sites, name) {
			t.Sites = slices.DeleteFunc(slices.Clone(t.Sites), func(s string) bool { return s == name })
			changes["tasks/"+t.Name+".yaml"] = settings.Encode(t)
		}
	}
	return changes
}

func (j *job) save(ctx context.Context, q request, s Site) error {
	_, err := j.Save(ctx, q.By, "site "+q.Action+" "+j.name, func(f settings.Files) (map[string]string, error) {
		path := "sites/" + j.name + ".yaml"
		if f.Data[path] != q.Base {
			return nil, node.Fix("settings_conflict", "this site has changed. Check it before trying again", "lynk site show "+j.name, false)
		}
		if q.Action == "rm" {
			return removed(f, j.name), nil
		}
		if err := validate(f, s); err != nil {
			return nil, err
		}
		return map[string]string{path: settings.Encode(s)}, nil
	})
	return err
}

type startingApp struct {
	cancel context.CancelFunc
	slot   deployment
}

func (m *manager) tail(ctx context.Context, name string, d deployment) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	text, _ := compose(ctx, m.Node, name, d, "logs", "--no-color", "--tail", "40")
	text = redact(m.Node, name, text)
	return text[max(0, len(text)-8192):]
}
func (m *manager) handle(w http.ResponseWriter, r *http.Request) {
	var q request
	if json.Unmarshal([]byte(r.Header.Get("X-Lynk-Site-Request")), &q) != nil || settings.GoodName(q.Name) != nil {
		http.Error(w, "invalid site request", 400)
		return
	}
	if q.Action == "tools" || q.Action == "call" {
		ans, err := m.lookup(r.Context(), q, r.Body)
		if err != nil {
			http.Error(w, err.Error(), 422)
			return
		}
		node.Reply(w, ans)
		return
	}
	if q.Action == "progress" || q.Action == "copies" {
		m.mu.Lock()
		st := m.told[q.Name]
		m.mu.Unlock()
		if q.Action == "progress" || st.Progress != nil {
			node.Reply(w, response{State: st})
			return
		}
	}
	if q.Action == "home" {
		node.Reply(w, response{Text: m.Home})
		return
	}
	if q.Action == "republish" || q.Action == "repository" {
		ans, err := m.republish(r.Context(), q)
		if err != nil {
			node.Reject(w, err, 422)
			return
		}
		node.Reply(w, ans)
		return
	}
	if v, ok := m.starting.Load(q.Name); ok {
		app := v.(startingApp)
		switch q.Action {
		case "logs":
			m.mu.Lock()
			st := m.told[q.Name]
			m.mu.Unlock()
			var tail string
			if app.slot.Unit != "" {
				j := &job{manager: m, name: q.Name, dir: m.Data("sites", q.Name)}
				tail = j.serverTail(r.Context(), app.slot.Unit)
			} else {
				tail = m.tail(r.Context(), q.Name, app.slot)
			}
			node.Reply(w, response{Text: stepLog(st) + tail})
			return
		case "stop":
			app.cancel()
			for {
				if _, busy := m.busy.Load(q.Name); !busy {
					break
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
	}
	if q.Action == "logs" {
		m.mu.Lock()
		st, ok := m.told[q.Name]
		m.mu.Unlock()
		if ok && len(st.Steps) > 0 && st.Steps[len(st.Steps)-1].State == "running" {
			node.Reply(w, response{Text: stepLog(st)})
			return
		}
	}
	if _, busy := m.busy.Load("warm/" + q.Name); busy && q.Action != "logs" {
		http.Error(w, "backup in progress", 409)
		return
	}
	j := m.lock(q.Name)
	// A failed upload may return to the sender before its receiver has
	// finished unwinding. Give that receiver time to release the site.
	for i := 0; j == nil && q.Action == "preflight" && i < 30; i++ {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(100 * time.Millisecond):
			j = m.lock(q.Name)
		}
	}
	if j == nil {
		http.Error(w, "this site is busy. Try again when it finishes", 409)
		return
	}
	defer j.unlock()
	end, e := operation(j.Node)
	if e != nil {
		node.Reject(w, e, 500)
		return
	}
	defer end()
	ans, err := j.run(r.Context(), q, r.Body)
	if err != nil && r.Context().Err() != nil {
		err = fmt.Errorf("stopped, because the command that started it ended first. Let a long one run in the background. %w", err)
	}
	if err != nil {
		if !exists(j.path(journal)) && (q.Action == "publish" || q.Action == "rollback" || q.Action == "start" || q.Action == "set") {
			j.st.Text = err.Error()
			j.st.State = "failed"
			var p *cli.Problem
			if errors.As(err, &p) && j.live.File != "" && owns(r.Context(), j.Node, j.live.ID, j.live.Target) {
				j.st.State = "live"
			}
			j.tell()
			j.report(r.Context(), "publish", err)
		}
		node.Reject(w, err, 422)
		return
	}
	node.Reply(w, ans)
}

var reportTrouble = notify.Report

func (j *job) report(ctx context.Context, kind string, err error) {
	key := "site/" + j.name + "/" + kind
	if err == nil {
		notify.Solved(ctx, j.Node, key)
		return
	}
	reportTrouble(ctx, j.Node, notify.Trouble{Key: key, Title: j.name + " " + kind, Show: siteShow(j.name), Log: err.Error(), Do: "tell"})
}
func (j *job) run(ctx context.Context, q request, r io.Reader) (ans response, err error) {
	if q.Action == "copies" {
		ans.Copies, err = j.saved(ctx, true)
		return
	}
	if q.Action != "plan" {
		if e := j.quarantine(); e != nil {
			return ans, e
		}
	}
	f, err := j.Newest(ctx)
	if err != nil {
		if q.Action != "files" && q.Action != "logs" && q.Action != "undo" {
			return ans, err
		}
		f = j.Settings()
	}
	if q.Base != f.Data["sites/"+j.name+".yaml"] {
		return ans, node.Fix("settings_conflict", "this site changed. Check it before trying again", "lynk site show "+j.name, false)
	}
	var s Site
	if err = settings.Decode(q.Spec, &s); err != nil {
		return ans, errors.New("invalid site settings")
	}
	s.Name = j.name
	old, _ := Get(f, s.Name)
	// An older LYNK reads a site without the settings it does not know, and would send it back without them.
	if q.Knows < 1 && q.Spec != "" && (old.Repo != s.Repo || old.Salt != s.Salt || old.Who != s.Who || len(old.Tools) != len(s.Tools)) {
		return ans, node.Fix("update_needed", "LYNK on that machine is too old for the settings of this site", "lynk admin update --all", true)
	}
	if q.Action == "plan" {
		return j.preview(ctx, q, old, s, r)
	}
	if (q.Action == "env" || q.Action == "files") && j.st.Keys == nil && old.Kind == "stack" {
		if doc, e := resolve(ctx, j.Node, old, filepath.Join(j.version(old.Version), "source")); e == nil {
			j.st.Keys = keyStatus(composeKeys(doc), j.st.Env)
		}
	}
	// Retry an uncommitted receive only after the hub confirms its source.
	if q.Action == "preflight" && old.On != "" && old.On != j.Name && j.record().Move {
		j.failedMove(ctx, s)
	}
	if exists(j.path(journal)) && !slices.Contains([]string{"logs", "files", "undo", "lost", "stop"}, q.Action) {
		return ans, node.Fix("site_move", "unfinished site operation. Check the site before continuing", "lynk site show "+j.name, false)
	}
	if q.Action == "publish" && s.Repo != "" && j.sameCommit(old, s, q.Version) {
		return response{Text: "Already live. No changes.", Site: old, State: j.st}, nil
	}
	if slices.Contains([]string{"set", "publish", "rollback", "backup"}, q.Action) && old.On == j.Name {
		if e := j.checkReplacement(ctx, old); e != nil {
			return ans, e
		}
	}
	if exists(j.path("check-data")) && slices.Contains([]string{"set", "publish", "rollback", "backup", "move"}, q.Action) {
		return ans, node.Fix("site_disk", "check the data before starting or restoring the site", "lynk site show "+j.name, false)
	}
	if q.Action == "clean" {
		return response{Text: "Removed saved restore and move copies on " + j.Name}, j.cleanSaved(ctx)
	}
	if q.Action == "undo" && old.On != j.Name {
		rec := j.record()
		if rec.Next != nil || rec.Step == "live" {
			return ans, errors.New("cannot reverse a committed switch")
		}
		return response{Text: "Recovered interrupted swap on " + j.Name}, j.undoRestore(ctx, Site{})
	}
	if s.On != j.Name || old.On != "" && old.On != j.Name && q.Action != "receive" && q.Action != "prime" && q.Action != "preflight" && q.Action != "recover" {
		return ans, errors.New("wrong site machine")
	}
	if (q.Action == "publish" || q.Action == "write-env") && old.On == "" && exists(j.path("state.json")) && (exists(j.path("returned")) || j.live.Version != 0) {
		if j.live.Version != 0 {
			if err = j.stop(ctx); err != nil {
				return ans, err
			}
		}
		if err = j.archive("moved-sites"); err != nil {
			return ans, err
		}
	}
	if q.Action == "files" {
		r := j.record()
		j.st.Undo = r.Stage != "" && r.Next == nil && r.Step != "live" && !r.Move
		if old.Kind == "proxy" && active(old) && old.On == j.Name && j.live.Version == old.Version && !exists(j.path(journal)) && !exists(j.path("check-data")) && j.st.State != "building" && j.st.State != "starting" {
			j.probeLive(ctx, old)
		}
		return response{Files: j.files(old), State: j.st}, nil
	}
	if q.Action == "env" || q.Action == "write-env" {
		if q.Action == "write-env" {
			b, e := io.ReadAll(io.LimitReader(r, 1<<20))
			if e != nil || len(b) >= 1<<20 {
				return ans, errors.New("send less than 1 MB of env values")
			}
			if b, e = mergeEnv(j.path("env"), b, q.Remove); e != nil {
				return ans, e
			}
			if e = node.WriteFile(j.path("env"), b); e != nil {
				return ans, e
			}
		}
		j.tell()
		ans.Text = strings.Join(j.st.Env, " ")
		ans.State = j.st
		return ans, nil
	}
	if q.Action == "lost" {
		if mounted(old) == nil && !j.st.DiskError && !j.unusable(ctx, old) {
			return ans, node.Fix("machine_online", j.Name+" is still answering. Move without --gone or use --skip-damaged. For recovery, unmount the disk or turn off the machine", "lynk site move "+j.name+" MACHINE", true)
		}
		if e := node.WriteJSON(j.originalPath(), originalData{Folders: old.Data}); e != nil {
			return ans, e
		}
		old.Stopped = time.Now()
		if err = j.save(ctx, q, old); err != nil {
			return ans, err
		}
		return ans, j.stop(context.WithoutCancel(ctx))
	}
	if q.Action == "preflight" || q.Action == "receive" || q.Action == "recover" || q.Action == "prime" {
		if err = mounts(&s); err != nil {
			return ans, err
		}
	}
	if err = validate(f, s); err != nil {
		return ans, err
	}
	for _, v := range s.Data {
		if err = safeMount(j.Node, v.Host); err != nil {
			return ans, err
		}
	}
	if slices.Contains([]string{"publish", "preflight", "restore", "start", "set", "rollback"}, q.Action) {
		if err = j.access(ctx, s); err != nil {
			return ans, err
		}
	}
	if q.Action == "publish" || q.Action == "start" {
		if err = j.alone(ctx, s); err != nil {
			return ans, err
		}
	}
	if q.Action == "backup" || q.Action == "move" {
		defer func() { j.diskError(err) }()
		source := s
		if q.Action == "move" {
			source = old
			from := old // it is only read, which a disk that went read-only after an error still allows
			from.Data = slices.Clone(old.Data)
			for i := range from.Data {
				from.Data[i].Read = true
			}
			if err = j.access(ctx, from); err != nil {
				return ans, err
			}
			source.Backup = nil
		}
		if q.Skip {
			j.omit = make(map[string]bool)
			j.omit, err = j.scan(ctx, source)
			if err != nil {
				return ans, err
			}

		}
	}
	switch q.Action {
	case "preflight":
		if q.Copy == "" {
			base := j.base(ctx, s, true)
			ans.Base = &base
		}
		if caches, _ := filepath.Glob(j.path(".gone-*")); len(caches) > 0 && !exists(j.path(".gone-"+q.Copy)) {
			if err = j.archive("failed-moves"); err != nil {
				return ans, err
			}
		}
		if old.On != j.Name && exists(j.path("state.json")) && !exists(j.path(".gone-"+q.Copy)) {
			if j.live.Version != 0 {
				if err = j.stop(ctx); err != nil {
					return ans, err
				}
			}
			if err = j.archive("moved-sites"); err != nil {
				return ans, err
			}
		}
		if _, e := time.Parse(stamp, q.Copy); e == nil && exists(j.path(".gone-"+q.Copy)) {
			return ans, mounted(s)
		}
		if err = mounted(s); err != nil {
			return ans, err
		}
		for key, path := range j.folders(s, true) {
			if containerized(s) && (key == "data" || strings.HasPrefix(key, "host")) {
				if key != "data" && !exists(path) {
					return ans, errors.New("create the destination data folder first")
				}
				if q.Space[key] > 0 && (ans.Base == nil || ans.Base.ID == "") {
					if e := j.space(ctx, path, q.Space[key]); e != nil {
						return ans, e
					}
				}
				if e := j.emptyVolume(ctx, path, j.folders(s, false)); e != nil && !j.returning(ctx, path) {
					return ans, e
				}
				continue
			}
			if !exists(path) {
				continue
			}
			entries, e := os.ReadDir(path)
			if e != nil || len(entries) > 0 {
				return ans, fmt.Errorf("%s already has data. Choose an empty destination", path)
			}
		}
		return ans, nil
	case "prime":
		if err = node.WriteJSON(filepath.Join(j.moveCache(), "from"), old.On); err != nil {
			return ans, err
		}
		j.priming = true
		j.receiving = true
		j.prev = j.base(ctx, s, false)
		if e := os.MkdirAll(j.dir, 0700); e != nil {
			return ans, e
		}
		tmp, e := os.MkdirTemp(j.dir, ".move-")
		if e != nil {
			return ans, e
		}
		defer os.RemoveAll(tmp)
		if e = j.receiveData(ctx, s, r, tmp, true); e != nil {
			return ans, e
		}
		if err = os.MkdirAll(j.moveCache(), 0700); err != nil {
			return ans, err
		}
		if src := filepath.Join(tmp, "site", "versions"); exists(src) {
			dir := filepath.Join(j.moveCache(), "versions")
			if err = os.RemoveAll(dir); err != nil {
				return ans, err
			}
			if err = os.Rename(src, dir); err != nil {
				return ans, err
			}
		}
		if !containerized(s) {
			dir := filepath.Join(j.moveCache(), "static")
			if err = os.RemoveAll(dir); err != nil {
				return ans, err
			}
			if err = os.Rename(tmp, dir); err != nil {
				return ans, err
			}
		}
		base := j.base(ctx, s, false)
		ans.Base = &base
		return ans, nil
	case "recover":
		err = j.recoverBackup(ctx, &s, q)
		if len(j.skipped) > 0 {
			ans.Text = "Skipped " + strings.Join(j.skipped, ", ")
		}
	case "logs":
		ans.Text = stepLog(j.st)
		if j.live.File != "" {
			args := []string{"logs", "--no-color", "--tail", strconv.Itoa(max(1, min(q.Lines, 1000)))}
			if q.Service != "" {
				if !serviceName.MatchString(q.Service) {
					return ans, errors.New("invalid service")
				}
				args = append(args, q.Service+"-"+j.live.Slot)
			}
			out, e := compose(ctx, j.Node, j.name, j.live, args...)
			if e != nil {
				return ans, e
			}
			ans.Text += redact(j.Node, j.name, out)
		} else if unit := j.managedUnit(); unit != "" {
			out, e := unitLogs(ctx, unit, max(1, min(q.Lines, 1000)))
			if e != nil {
				return ans, e
			}
			ans.Text += redact(j.Node, j.name, out)
		}
		return ans, nil
	case "publish", "rollback", "start", "set", "receive":

		if q.Action == "receive" {
			j.receiving = true
			j.prev = j.base(ctx, s, false)
			before, _ := os.ReadDir(j.dir)
			for _, v := range before {
				if v.Name() != "data" {
					return ans, node.Fix("settings_conflict", "destination changed", "lynk site show "+j.name, false)
				}
			}
			defer func() {
				if err != nil {
					j.failedMove(ctx, s)
				} else {
					if exists(j.path(journal)) {
						err = j.commit(j.record())
					}
					if err == nil {
						j.finishUploads(ctx, j.record().Stage)
						os.RemoveAll(j.moveCache())
					}
				}
			}()
			ctx = context.WithoutCancel(ctx)
			if err = j.receive(ctx, r, s); err != nil {
				return ans, err
			}
		}
		if q.Action == "rollback" {
			if id := j.savedVersion(old.Version).Copy; id != "" {
				ans.Text = fmt.Sprintf("Backup before version %d: %s", old.Version, id)
			}
			n := q.Version.N
			if n == 0 {
				for _, v := range j.st.Versions {
					if v.N != s.Version && v.N > n {
						n = v.N
					}
				}
			}
			var v release
			if n < 1 || read(filepath.Join(j.version(n), "version.json"), &v) != nil {
				return ans, node.Fix("version_missing", "choose a saved version", "lynk site show "+j.name, false)
			}
			s.Version = n
			s.Kind = v.Kind
			s.To = v.To
			s.Compose = v.Compose
			s.Docker = v.Docker
			s.Service = v.Service
			s.Inner = v.Inner
			s.Health = v.Health
			q.Server = v.Server
		}
		if q.Action == "set" && !active(s) {
			err = j.setStopped(ctx, q, old, s)
		} else if !active(s) || q.Action == "set" && (s.Salt == old.Salt || !containerized(s)) && s.Service == old.Service && s.Inner == old.Inner && s.Health == old.Health && slices.Equal(s.Data, old.Data) && slices.Equal(s.WaitFor, old.WaitFor) {
			err = j.save(ctx, q, s)
		} else {
			err = j.deploy(ctx, q, &s, r)
		}
	case "stop", "rm":
		mark := q
		mark.Action = "stop"
		if s.Stopped.IsZero() {
			s.Stopped = time.Now()
		}
		if err = j.save(ctx, mark, s); err != nil {
			return ans, err
		}
		if err = j.stop(ctx); err != nil {
			if q.Action == "rm" {
				j.report(ctx, "cleanup", err)
			}
			return ans, err
		}
		if q.Action == "rm" {
			q.Base = settings.Encode(s)
			if err = j.save(ctx, q, s); err != nil {
				return ans, err
			}
			err = j.remove(ctx, s, q.Data)
			if err != nil {
				j.report(ctx, "cleanup", err)
			}
			text := "Removed " + j.name + ". Kept its data."
			if q.Data {
				text = "Removed " + j.name + ", its versions, keys and managed data. Kept owner folders and backups."
			}
			return response{Text: text}, err
		}
	case "keep", "private", "public", "tools-save":
		err = j.save(ctx, q, s)
	case "backup":
		ans.Text, err = j.confirmedBackup(ctx, s)
		if err == nil && old.Backup == nil && s.Backup != nil {
			err = j.save(ctx, q, s)
		}
	case "restore":
		err = j.restore(ctx, s, q)
		ans.Text = "Previous data kept in " + strings.Join(j.st.Before, ", ")
		if len(j.skipped) > 0 {
			ans.Text += "\nSkipped " + strings.Join(j.skipped, ", ")
		}
	case "undo":
		if rec := j.record(); rec.Move || rec.Next != nil || rec.Step == "live" {
			j.resolve(ctx, s)
			return ans, errors.New("no interrupted restore to undo")
		}
		err = j.undoRestore(ctx, s)
	case "move":
		return j.move(ctx, q, old)
	default:
		return ans, errors.New("unknown site action")
	}
	if err == nil && (q.Action == "start" || q.Action == "restore") && exists(j.path("check-data")) {
		if err = os.Remove(j.path("check-data")); err != nil {
			return ans, err
		}
		if j.live.File == "" {
			_ = os.Remove(j.path("last-disks.json"))
		}
		j.report(ctx, "journal", nil)
	}
	if j.resumed {
		ans.Text += "\nResumed a previous transfer."
	}
	ans.Site = s
	ans.State = j.st
	ans.Unit = j.live.Unit
	ans.Warnings = j.warnings
	return
}

func (j *job) stop(ctx context.Context) error {
	if len(j.live.Disks.Paths) > 0 {
		if err := node.WriteJSON(j.path("last-disks.json"), j.live.Disks); err != nil {
			return err
		}
	}
	if err := j.retire(ctx, j.live); err != nil {
		return err
	}
	if j.live.Unit == "" {
		if srv, ok := j.savedServer(); ok {
			if err := removeUnit(ctx, srv.Unit); err != nil {
				return err
			}
		}
	}
	os.Remove(j.path("live.json"))
	j.live = deployment{}
	j.st.State = "stopped"
	j.st.Containers = nil
	j.tell()
	return nil
}
func (j *job) remove(ctx context.Context, s Site, data bool) error {
	j.forget()
	if data {
		if containerized(s) && exists(j.path("data")) {
			if err := j.clearManaged(ctx); err != nil {
				return err
			}
		}
		return os.RemoveAll(j.dir)
	}
	for _, part := range []string{"versions", "runs", "state.json", "server.json", "server.log"} {
		if err := os.RemoveAll(j.path(part)); err != nil {
			return err
		}
	}
	return nil
}
func (j *job) deploy(ctx context.Context, q request, s *Site, r io.Reader) (err error) {
	if exists(j.path(journal)) && !(j.record().Step == "swapped" && (q.Action == "restore" || q.Action == "receive" || q.Action == "recover")) {
		return errors.New("unfinished switch. Verify the data and hub before deploying")
	}
	if err = mounted(*s); err != nil {
		return err
	}
	j.st.State = "building"
	j.st.Text = ""
	j.st.Steps = nil
	ctx = context.WithValue(ctx, logKey{}, func(text string) {
		if len(j.st.Steps) == 0 {
			return
		}
		if strings.HasPrefix(text, "Waiting for ") {
			j.st.Text = text
		}
		step := &j.st.Steps[len(j.st.Steps)-1]
		step.Text = text[max(0, len(text)-8192):]
		j.tell()
	})
	if q.Action == "publish" {
		n := s.Version + 1
		for _, v := range j.st.Versions {
			n = max(n, v.N+1)
		}
		for {
			_, e := os.Stat(j.version(n))
			if errors.Is(e, os.ErrNotExist) {
				break
			}
			if e != nil {
				return e
			}
			n++
		}
		s.Version = n
		q.Version.N = n
		err = j.step("Upload", func() error {
			if e := extract(r, filepath.Join(j.version(n), "source"), false); e != nil {
				return e
			}
			var savedSrv *devServer
			if q.Server != nil {
				cp := *q.Server
				cp.Unit = siteUnit(j.name)
				savedSrv = &cp
			} else if s.Kind == "proxy" && j.live.Unit != "" && j.live.Target == "http://"+s.To {
				if prev, ok := j.savedServer(); ok {
					savedSrv = &prev
				}
			}
			return node.WriteJSON(filepath.Join(j.version(n), "version.json"), release{Version: q.Version, Kind: s.Kind, To: s.To, Compose: s.Compose, Docker: s.Docker, Service: s.Service, Health: s.Health, Inner: s.Inner, Server: savedSrv})
		})
		if err != nil {
			os.RemoveAll(j.version(n))
			return err
		}
		defer func() {
			if err != nil && j.live.Version != n && j.record().Next == nil {
				os.RemoveAll(j.version(n))
			}
		}()
	}
	src := filepath.Join(j.version(s.Version), "source")
	old := j.live
	d := deployment{Version: s.Version, Slot: "v" + strings.ToLower(rand.Text()[:10])}
	q.Name = j.name
	var srv devServer
	managed := false
	prevSrv, hadPrev := j.savedServer()
	if s.Kind == "proxy" {
		if q.Server != nil {
			srv = *q.Server
			srv.Unit = siteUnit(j.name)
			managed = true
		} else if q.Action == "rollback" {
			managed = false
		} else if q.Action != "publish" && hadPrev {
			srv = prevSrv
			managed = true
		} else if q.Action == "publish" && hadPrev && old.Unit != "" && old.Target == "http://"+s.To {
			if owner, ok := portInspector(ctx, proxyPort(*s)); ok && sameSiteUnit(owner.Unit, j.name) {
				srv = prevSrv
				managed = true
			} else if st, e := lookUnit(ctx, old.Unit); e == nil && st.Running {
				srv = prevSrv
				managed = true
			}
		}
		if q.Action == "publish" && !managed {
			var warn string
			warn, err = checkPortSession(ctx, j.name, proxyPort(*s))
			if err != nil {
				return err
			}
			if warn != "" {
				j.warnings = append(j.warnings, warn)
			}
		}
	}
	u, err := j.checkUpgrade(ctx, q, *s, src, d.Slot)
	if err != nil {
		return err
	}
	switch s.Kind {
	case "static":
		d.Root = src
	case "proxy":
		d.Target = "http://" + s.To
		if managed {
			d.Unit = srv.Unit
		}
	default:
		d.File = j.path("runs", d.Slot, "compose.json")
		if err = j.step("Build", func() error { return build(ctx, j.Node, s, u.doc, &d) }); err != nil {
			os.RemoveAll(filepath.Dir(d.File))
			return err
		}
	}
	if d.File != "" {
		u.Mounts = j.dataMounts(u.doc, d.Profiles, u.names)
	}
	if err = j.checkData(ctx, &u, u.before, q); err != nil {
		if d.File != "" {
			os.RemoveAll(filepath.Dir(d.File))
			j.dropImages(context.WithoutCancel(ctx), d.Images, nil)
		}
		return err
	}
	j.st.State = "starting"
	shared := old.File != ""
	attempted := false
	serverTouched := false
	paused := false
	defer func() {
		if err == nil || j.record().Next != nil {
			return
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.startupWait()+time.Minute)
		defer cancel()

		if d.File != "" && attempted {
			clean = context.WithValue(clean, logKey{}, false)
			if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
				err = fmt.Errorf("%s did not become ready within %s. Check site logs or allow more time with --wait", s.Service, s.startupWait())
			}
			if logs := j.tail(clean, j.name, d); logs != "" {
				err = fmt.Errorf("%w\n%s", err, logs)
				j.st.Steps = append(j.st.Steps, Step{Name: "Container logs", State: "failed", Start: time.Now(), End: time.Now(), Text: logs})
				j.tell()
			}
		}
		if d.Unit != "" && serverTouched {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
				err = fmt.Errorf("dev server did not become ready on %s within %s (%w). Check site logs or allow more time with --wait", s.To, s.startupWait(), err)
			}
			if logs := j.serverTail(clean, d.Unit); logs != "" {
				err = fmt.Errorf("%w\n%s", err, logs)
				j.st.Steps = append(j.st.Steps, Step{Name: "Server logs", State: "failed", Start: time.Now(), End: time.Now(), Text: logs})
				j.tell()
			}
			if old.Unit != "" && hadPrev {
				if e := install(clean, prevSrv.serviceUnit(j)); e != nil {
					err = errors.Join(err, e)
				}
			} else if e := removeUnit(clean, d.Unit); e != nil {
				err = errors.Join(err, e)
			}
		} else if d.Unit == "" && attempted {
			j.retire(clean, d)
		} else if d.File != "" {
			os.RemoveAll(filepath.Dir(d.File))
		}
		j.dropImages(clean, d.Images, nil)
		if paused {
			if e := up(clean, j.Node, u.old, &old); e != nil {
				err = errors.Join(err, e)
			} else {
				j.live = old
				if e := node.WriteJSON(j.path("live.json"), old); e != nil {
					err = errors.Join(err, e)
				}
			}
		}
		if attempted && u.Version.Copy != "" {
			err = changedData(q, s.Backup, u.Version.Copy, err)
		}
	}()
	if u.Version.N != 0 && !q.NoBackup && s.Backup != nil && containerized(u.old) && (writable(u.before) || writable(u.Mounts)) {
		u.old.Backup = s.Backup
		err = j.step("Backup", func() error {
			var e error
			u.Version.Copy, e = j.backupUpgrade(ctx, q, u.old, &paused)
			return e
		})
		if err != nil {
			return err
		}
	}
	if d.File != "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.startupWait())
		j.starting.Store(j.name, startingApp{cancel, d})
		defer j.starting.Delete(j.name)
		defer cancel()
		err = j.step("Start", func() error {
			if shared && !paused {
				paused = true
				if e := down(ctx, j.Node, j.name, old); e != nil {
					return e
				}
			}
			// A final write or the backup hook may have filled a previously empty folder.
			if shared {
				if e := j.checkData(ctx, &u, u.before, q); e != nil {
					return e
				}
			}
			if e := openVolumes(ctx, j.Node, s.Name, u.doc); e != nil {
				return e
			}
			attempted = true
			return up(ctx, j.Node, *s, &d)
		})
		if err != nil {
			return err
		}
	}
	if d.Unit != "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.startupWait())
		j.starting.Store(j.name, startingApp{cancel, d})
		defer j.starting.Delete(j.name)
		defer cancel()
		err = j.step("Start", func() error {
			attempted = true
			touched, e := j.startServer(ctx, *s, old, srv, prevSrv, hadPrev, q.Action == "publish")
			serverTouched = touched
			return e
		})
		if err != nil {
			return err
		}
	}
	if err = j.step("Check", func() error {
		return j.ready(ctx, *s, d)
	}); err != nil {
		return err
	}
	err = j.step("Switch", func() error {
		if e := mounted(*s); e != nil {
			return e
		}
		// If the daemon exits between saving settings and renaming this file,
		// the gateway and the next daemon can finish the same switch.
		if !s.matches(d) {
			return errors.New("data disk changed during startup")
		}
		if q.Action == "reconcile" && q.Base == j.Settings().Data["sites/"+j.name+".yaml"] && q.Base == settings.Encode(*s) {
			if e := node.WriteJSON(j.path("live.json"), d); e != nil {
				return e
			}
			return j.applyUpgrade(&u)
		}
		ctx = context.WithoutCancel(ctx)
		rec := j.record()
		rec.Next = &d
		rec.Update = &u
		rec.Spec = settings.Encode(*s)
		rec.Move = q.Action == "receive" || rec.Move
		if e := j.mark(rec, "swapped"); e != nil {
			return e
		}
		if e := j.save(ctx, q, *s); e != nil {
			recheck, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			now, lookup := j.Newest(recheck)
			if lookup != nil {
				return e
			}
			if now.Data["sites/"+s.Name+".yaml"] != settings.Encode(*s) {
				if rec.Stage == "" {
					os.Remove(j.path(journal))
				} else {
					rec.Next = nil
					_ = j.mark(rec, "swapped")
				}
				return e
			}
		}
		return j.commit(rec)
	})
	if err != nil {
		return err
	}
	j.live = d
	if d.Unit != "" {
		if e := node.WriteJSON(j.path("server.json"), srv); e != nil {
			j.report(ctx, "publish", e)
		}
	}
	if len(s.Data) > 0 {
		if e := node.WriteJSON(j.path("folders.json"), s.Data); e != nil {
			j.report(ctx, "original data", e)
		}
	}

	j.prune(ctx, d)
	j.st.State = "live"
	j.st.Checked = time.Now()
	j.tell()
	j.routed(context.WithoutCancel(ctx), d.Slot)
	if !paused && old.File != "" {
		if e := j.retire(context.WithoutCancel(ctx), old); e != nil {
			j.report(ctx, "retire", e)
		}
	} else if paused {
		os.RemoveAll(filepath.Dir(old.File))
	}
	if old.Unit != "" && d.Unit == "" {
		if e := j.retire(context.WithoutCancel(ctx), old); e != nil {
			j.report(ctx, "retire", e)
		}
	}
	if !managed && hadPrev {
		_ = os.Remove(j.path("server.json"))
	}
	j.report(ctx, "publish", nil)
	return nil
}
func (j *job) retire(ctx context.Context, d deployment) error {
	if d.Unit != "" {
		return removeUnit(ctx, d.Unit)
	}
	if d.File == "" {
		return nil
	}
	if err := down(ctx, j.Node, j.name, d); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Dir(d.File))
}

// Reconcile only directories made by this site, never unrelated projects.
func (j *job) recover(ctx context.Context, s Site) {
	if exists(j.path(journal)) {
		j.resolve(ctx, s)
		if exists(j.path(journal)) {
			return
		}
	}
	entries, _ := os.ReadDir(j.path("runs"))
	for _, entry := range entries {
		slot := entry.Name()
		if !entry.IsDir() || slot == j.live.Slot {
			continue
		}
		d := deployment{File: j.path("runs", slot, "compose.json"), Slot: slot, Profiles: []string{"*"}}
		if exists(d.File) {
			if e := j.retire(ctx, d); e != nil {
				j.report(ctx, "retire", e)
			}
		}
	}
}
func exists(path string) bool { _, e := os.Stat(path); return e == nil }

// check also returns the HTTP answer, 0 when there was none.
func check(ctx context.Context, s Site, d deployment) (int, error) {
	if err := mounted(s); err != nil {
		return 0, err
	}
	if d.Version != s.Version {
		return 0, errors.New("no route for this version")
	}
	if d.Root != "" {
		p := strings.TrimPrefix(s.Health, "/")
		if p == "" {
			p = "index.html"
		}
		f, err := os.OpenInRoot(d.Root, p)
		if err != nil {
			return 0, err
		}
		return 0, f.Close()
	}
	path := s.Health
	if path == "" {
		path = "/"
	}
	req, err := http.NewRequestWithContext(ctx, "GET", d.Target+path, nil)
	if err != nil {
		return 0, err
	}
	if s.Host != "" {
		req.Host = s.Host
	}
	resp, err := probe.Do(req)
	if err != nil {
		return 0, errors.New("the app did not answer on " + d.Target)
	}
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return resp.StatusCode, fmt.Errorf("health check got HTTP %d. Set --health to a working path", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

var probe = http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

var startupLimit = 10 * time.Minute

func (s Site) startupWait() time.Duration {
	if s.Wait == "" {
		return startupLimit
	}
	d, _ := time.ParseDuration(s.Wait)
	return d
}
func (s Site) deadline(ctx context.Context) time.Time {
	if end, ok := ctx.Deadline(); ok {
		return end
	}
	return time.Now().Add(s.startupWait())
}
func (s Site) waiting(end time.Time, err error) string {
	return fmt.Sprintf("Waiting for %s (%s left). %s", s.Service, max(time.Duration(0), time.Until(end).Round(time.Second)), err)
}

func (j *job) ready(ctx context.Context, s Site, d deployment) error {
	end := s.deadline(ctx)
	interval := time.Second
	if d.Unit != "" {
		interval = 250 * time.Millisecond
	}
	steady4xx := 0
	var lastErr error
	for attempt := 0; ; attempt++ {
		var err error
		if d.File != "" {
			err = servicesReady(ctx, j.Node, s, d)
			if err != nil && !errors.Is(err, errStarting) {
				return err
			}
		}
		if d.Unit != "" {
			st, e := lookUnit(ctx, d.Unit)
			if e == nil {
				if st.Failed {
					return fmt.Errorf("dev server failed (%s)", cmp.Or(st.Why, "exited"))
				}
				if !st.Exists {
					return errors.New("dev server service is missing")
				}
				if !st.Running && st.Restarts > 0 {
					return fmt.Errorf("dev server stopped (%s)", cmp.Or(st.Why, "exited"))
				}
			}
		}
		if err == nil && containerized(s) && !owns(ctx, j.Node, d.ID, d.Target) {
			err = errors.New("waiting for the web container port")
		}
		ans := 0
		if err == nil {
			ans, err = check(ctx, s, d)
			if err != nil && s.Kind == "proxy" {
				err = dialHint(proxyPort(s), err)
			}
		}
		if err == nil && d.Unit != "" {
			port := proxyPort(s)
			if owner, ok := portInspector(ctx, port); ok && owner.Unit != "" && !sameSiteUnit(owner.Unit, j.name) {
				return fmt.Errorf("port %d is answered by another process (%s), not %s", port, owner.Unit, d.Unit)
			}
		}
		if d.Unit != "" && err != nil {
			lastErr = err
			if ans >= 400 {
				steady4xx++
				if steady4xx >= 3 {
					return err
				}
			} else {
				steady4xx = 0
			}
		}
		if err != nil && (d.File != "" && attempt%10 == 0 || d.Unit != "" && attempt%20 == 0) {
			if d.File != "" {
				j.st.Text = s.waiting(end, err)
			} else {
				j.st.Text = fmt.Sprintf("Waiting for %s (%s left). %s", s.To, max(time.Duration(0), time.Until(end).Round(time.Second)), err)
			}
			j.tell()
		}
		if err == nil || d.File == "" && d.Unit == "" || time.Now().After(end) {
			return err
		}
		select {
		case <-ctx.Done():
			if lastErr != nil {
				return fmt.Errorf("%w: %v", ctx.Err(), lastErr)
			}
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

var install = service.Install

func Start(d *node.Daemon) {
	d.OnChange(func(old, next settings.Files) { appFiles(d.Node, old, next) })
	m := &manager{Daemon: d, told: Told{}}
	m.cleanInBackground()
	d.Mux.HandleFunc("POST /site/do", m.handle)
	d.Mux.HandleFunc("GET /site/listeners", func(w http.ResponseWriter, _ *http.Request) { node.Reply(w, gatewayErrors(d.Node)) })
	d.Mux.HandleFunc("/site/copy/{name}", m.copy)
	d.Mux.HandleFunc("POST /site/domain", m.setup)
	d.Every("site gateway", 5*time.Second, func(ctx context.Context) error {
		if net.ParseIP(hostIP(d.Me().Address)).IsLoopback() {
			return nil
		}
		if err := tunnelCleanup(ctx, d.Node); err != nil {
			d.Log.Error("Tunnel cleanup", "error", err)
		}
		f := d.Settings()
		g := f.Network()
		if d.IsHub() || g.Gateway == d.Name || g.Funnel != nil && g.Funnel.On == d.Name || localHooks(f, d.Name) || slices.ContainsFunc(All(f), func(s Site) bool { return s.On == d.Name }) {
			if state, e := service.Look(ctx, "lynk-gateway"); e == nil && state.Running {
				return nil
			}
			return install(ctx, machine.Unit(d.Node, "lynk-gateway"))
		}
		return nil
	})
	d.Go(func(ctx context.Context) {
		var tasks sync.WaitGroup
		defer tasks.Wait()
		for ctx.Err() == nil {
			m.stopMoved(ctx)
			for _, s := range All(d.Settings()) {
				if s.On != d.Name {
					continue
				}
				if j := m.lock(s.Name); j != nil {
					tasks.Go(func() { defer j.unlock(); j.inspect(ctx, s) })
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(15 * time.Second):
			}
		}
	})
}
func (j *job) inspect(ctx context.Context, s Site) {
	current, err := Get(j.Settings(), j.name)
	if err != nil || current.On != j.Name {
		return
	}
	s = current
	if exists(j.path("check-data")) {
		j.st.State = "waiting"
		j.st.Text = string(fileBytes(j.path("check-data")))
		if j.st.Text == "" {
			j.st.Text = "Data needs checking. Backups are paused. Check the files and use site start or restore"
		}
		j.tell()
		j.report(ctx, "journal", errors.New(j.st.Text))
		return
	}
	j.recover(ctx, s)
	r := j.record()
	j.st.Undo = r.Stage != "" && r.Next == nil && r.Step != "live" && !r.Move
	if exists(j.path(journal)) {
		j.st.State = "waiting"
		j.st.Text = "Waiting for the hub to finish a switch"
		if j.st.Undo {
			j.st.Text = "A restore was interrupted. Go back with lynk site restore " + s.Name + " --undo"
		}
		j.tell()
		return
	}
	now := time.Now()
	if !active(s) {
		if s.Stopped.IsZero() || j.live.Version != 0 {
			if s.Stopped.IsZero() {
				s.Stopped = s.Until
				if err := j.save(ctx, request{Base: j.Settings().Data["sites/"+s.Name+".yaml"], Action: "expire"}, s); err != nil {
					j.report(ctx, "expire", err)
				}
			}
			if err := j.stop(ctx); err != nil {
				j.report(ctx, "stop", err)
				return
			}
			return
		}
		if s.Kind == "proxy" {
			if srv, ok := j.savedServer(); ok {
				if st, e := lookUnit(ctx, srv.Unit); e == nil && st.Exists {
					if e := removeUnit(ctx, srv.Unit); e != nil {
						j.report(ctx, "stop", e)
					}
				}
			}
		}
		if len(s.Data) == 0 && s.Backup == nil && len(j.st.Before) == 0 && !s.Until.IsZero() && now.After(s.Until.AddDate(0, 0, 11)) {
			if !now.After(s.Until.AddDate(0, 0, 14)) {
				j.report(ctx, "expiry", errors.New("managed data will be removed on "+s.Until.AddDate(0, 0, 14).Format(time.DateOnly)))
				return
			}
			if err := j.save(ctx, request{Action: "rm", Base: j.Settings().Data["sites/"+s.Name+".yaml"]}, s); err == nil {
				if e := j.remove(ctx, s, true); e != nil {
					j.report(ctx, "cleanup", e)
				}
				return
			}
		}
		j.st.State = "stopped"
		j.tell()
		return
	}
	if err := mounts(&s); err != nil {
		j.diskError(err)
		if j.live.File != "" {
			j.stop(ctx)
		}
		j.st.State = "waiting"
		j.st.Text = err.Error()
		j.tell()
		j.report(ctx, "disk", err)
		return
	}
	if err := j.checkReplacement(ctx, s); err != nil {
		j.st.State = "waiting"
		j.st.Text = err.Error()
		j.tell()
		j.report(ctx, "journal", err)
		return
	}
	if j.live.File != "" && !s.matches(j.live) {
		if e := j.stop(ctx); e != nil {
			j.health(ctx, e)
			j.tell()
			return
		}
	}
	needs := j.live.Version != s.Version
	if containerized(s) && !needs {
		ok, known := ownership(ctx, j.Node, j.live.ID, j.live.Target)
		if !known {
			return
		}
		needs = !ok
		if ok {
			if e := servicesReady(ctx, j.Node, s, j.live); e != nil {
				j.st.SideFailures++
				if j.st.SideFailures < 3 {
					j.health(ctx, e)
					j.tell()
					return
				}
				needs = true
			} else {
				j.st.SideFailures = 0
			}
		}
	}
	if s.Kind == "proxy" && !needs && j.live.Unit != "" {
		if st, e := lookUnit(ctx, j.live.Unit); e == nil && !st.Exists {
			needs = true
		}
	}
	if needs {
		if now.Before(j.st.Retry) {
			return
		}
		if err = j.deploy(ctx, request{Action: "reconcile", Base: j.Settings().Data["sites/"+s.Name+".yaml"]}, &s, nil); err != nil {
			j.st.Attempts++
			j.st.Retry = now.Add(time.Second * 15 << min(6, j.st.Attempts-1))
			j.health(ctx, err)
			j.tell()
			return
		}
	}
	j.st.Retry = time.Time{}
	j.st.Attempts = 0
	begin := time.Now()
	j.st.Answer, err = check(ctx, s, j.live)
	j.st.Took = int(time.Since(begin).Milliseconds())
	if err == nil && j.live.Unit != "" {
		port := proxyPort(s)
		if owner, ok := portInspector(ctx, port); ok && owner.Unit != "" && !sameSiteUnit(owner.Unit, j.name) {
			err = fmt.Errorf("port %d is answered by another process (%s), not %s", port, owner.Unit, j.live.Unit)
		}
	}
	if err == nil {
		err = j.listener(ctx, s)
	}
	if err != nil {
		if s.Kind == "proxy" {
			err = dialHint(proxyPort(s), err)
		}
		err = j.explainDown(ctx, s, err)
	}
	j.st.Checked = now
	j.health(ctx, err)
	if j.live.File != "" {
		j.st.Containers = containers(ctx, j.Node, j.name, j.live)

	}

	_, warming := j.busy.Load("warm/" + j.name)
	due := j.st.NextBackup
	if !warming && j.st.due(s.Backup, j.Settings().Network().Zone, now) {
		_, e := j.confirmedBackup(ctx, s)
		key := "owner/" + j.name
		if errors.Is(e, errBackupOwner) {
			if due.IsZero() {
				due = now
			}
			j.st.NextBackup = due
			since, _ := j.busy.LoadOrStore(key, now)
			if now.Sub(since.(time.Time)) >= 5*time.Minute {
				j.st.Text = e.Error()
			}
		} else {
			j.busy.Delete(key)
			j.report(ctx, "backup", e)
		}
	}
	if j.st.Cert.IsZero() || j.st.Cert.Before(now.Add(14*24*time.Hour)) {
		if until, e := certificate(ctx, Address(j.Settings(), s)); e == nil {
			j.st.Cert = until
			if until.Before(now.Add(10 * 24 * time.Hour)) {
				e = fmt.Errorf("certificate expires %s", until.Format(time.DateOnly))
			}
			j.report(ctx, "certificate", e)
		}
	}
	j.tell()
}
func certificate(ctx context.Context, address string) (time.Time, error) {
	addr := strings.TrimPrefix(address, "https://")
	if !strings.Contains(addr, ":") {
		addr += ":443"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := (&tls.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return time.Time{}, err
	}
	defer conn.Close()
	return conn.(*tls.Conn).ConnectionState().PeerCertificates[0].NotAfter, nil
}

func stepLog(st State) string {
	var b strings.Builder
	for _, step := range st.Steps {
		fmt.Fprintf(&b, "%s  %s  %s  %s\n", step.Start.Format(time.RFC3339), step.Name, step.State, step.Text)
	}
	return b.String()
}
func (j *job) diskError(err error) {
	if !j.st.DiskError && errors.Is(err, syscall.EIO) {
		j.st.DiskError = true
		j.tell()
	}
}
func (j *job) probeLive(ctx context.Context, s Site) {
	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	begin := time.Now()
	ans, err := check(checkCtx, s, j.live)
	took := int(time.Since(begin).Milliseconds())
	if ctx.Err() != nil {
		return
	}
	if err == nil && j.live.Unit != "" {
		port := proxyPort(s)
		if owner, ok := portInspector(checkCtx, port); ok && owner.Unit != "" && !sameSiteUnit(owner.Unit, j.name) {
			err = fmt.Errorf("port %d is answered by another process (%s), not %s", port, owner.Unit, j.live.Unit)
		}
	}
	if err == nil {
		err = j.listener(checkCtx, s)
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		err = j.explainDown(checkCtx, s, dialHint(proxyPort(s), err))
	}
	j.st.Answer = ans
	j.st.Took = took
	j.st.Checked = time.Now()
	if err != nil {
		j.st.State = "unhealthy"
		j.st.Text = err.Error()
	} else {
		j.st.State = "live"
		j.st.Text = ""
	}
	j.tell()
}
func (j *job) health(ctx context.Context, err error) {
	j.diskError(err)
	if err != nil {
		j.st.Failures++
		j.st.State = "unhealthy"
		j.st.Text = err.Error()
		if j.st.Failures == 3 {
			j.report(ctx, "health", err)
		}
		return
	}
	if j.st.Failures > 0 {
		j.report(ctx, "health", nil)
	}
	j.st.Failures = 0
	j.st.State = "live"
	j.st.Text = ""
}
func (st *State) due(b *Backup, zone string, now time.Time) bool {
	if b == nil || b.When == "" {
		st.Schedule = ""
		st.NextBackup = time.Time{}
		return false
	}
	key := zone + " " + b.When
	if st.Schedule != key || st.NextBackup.IsZero() {
		start := now.Truncate(time.Minute).Add(-time.Second)
		if st.Schedule == "" && !st.LastBackup.IsZero() {
			start = st.LastBackup
		}
		next, e := cron.Next(b.When, zone, start, 1)
		if e != nil || len(next) == 0 {
			return false
		}
		st.NextBackup = next[0]
		st.Schedule = key
	}
	if st.NextBackup.After(now) {
		return false
	}
	due := st.NextBackup.After(st.LastBackup)
	next, e := cron.Next(b.When, zone, now, 1)
	if e == nil && len(next) > 0 {
		st.NextBackup = next[0]
	}
	return due
}

var lookUnit = service.Look
var removeUnit = service.Remove

func tunnelCleanup(ctx context.Context, n *node.Node) error {
	g := n.Settings().Network()
	if g.Gateway == n.Name && g.Route == "tunnel" {
		return nil
	}
	if st, e := lookUnit(ctx, "lynk-tunnel"); e == nil && st.Exists {
		return removeUnit(ctx, "lynk-tunnel")
	}
	return nil
}
func (j *job) dropImages(ctx context.Context, tags, keep []string) {
	for _, tag := range tags {
		if strings.HasPrefix(tag, "lynk-"+j.name+"-") && !slices.Contains(keep, tag) {
			if err := docker.Command(ctx, j.Node, "image", "rm", "--no-prune", tag).Run(); err != nil {
				j.report(ctx, "cleanup", err)
			}
		}
	}
}
func (j *job) prune(ctx context.Context, d deployment) {
	file := filepath.Join(j.version(d.Version), "images.json")
	var old []string
	read(file, &old)
	if e := node.WriteJSON(file, d.Images); e != nil {
		j.report(ctx, "cleanup", e)
		return
	}
	j.dropImages(ctx, old, d.Images)
	for len(j.st.Versions) > 3 {
		v := j.st.Versions[0]
		var tags []string
		read(filepath.Join(j.version(v.N), "images.json"), &tags)
		j.dropImages(ctx, tags, d.Images)
		if err := os.RemoveAll(j.version(v.N)); err != nil {
			j.report(ctx, "cleanup", err)
			return
		}
		j.st.Versions = j.st.Versions[1:]
	}
}

func (m *manager) cleanInBackground() { m.Go(func(context.Context) { m.cleanPartials() }) }
