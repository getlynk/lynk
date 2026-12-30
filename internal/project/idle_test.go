package project

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
)

func TestUnusedWorktrees(t *testing.T) {
	n := &node.Node{Home: t.TempDir()}
	must(t, n.Become(node.Identity{Name: "one"}))
	must(t, node.WriteJSON(n.Data("settings.json"), settings.Files{Data: map[string]string{"projects/shop.yaml": "repo: house/shop\n"}}))
	n, e := node.OpenAt(n.Home)
	must(t, e)
	main := filepath.Join(n.Home, "code/shop")
	must(t, os.MkdirAll(filepath.Dir(main), 0700))
	gitOK(t, n.Home, "clone", "-q", repo(t), main)
	work := filepath.Join(n.Home, "work")
	gitOK(t, main, "worktree", "add", "-q", "--detach", work)
	gitdir := gitOK(t, work, "rev-parse", "--absolute-git-dir")

	open := map[int]bool{}
	old := connected
	defer func() { connected = old }()
	connected = func(context.Context) map[int]bool { return open }
	start := time.Now().Add(time.Hour) // after the files above were written
	server := func(dir string) instance {
		return instance{Server: Server{Name: "web", Kind: "dev", Project: "shop", Dir: dir, Ports: []int{3000}, Can: []string{"stop"}, Since: start.Add(-time.Hour)}}
	}
	servers := []instance{server(work), server(main)}
	now := start
	look := func(pause time.Duration, want time.Duration) {
		t.Helper()
		now = now.Add(pause)
		all, e := idleTrees(t.Context(), n, servers, now)
		if e != nil || len(all) != 1 || all[work] == nil || all[work].unused != want {
			t.Fatal(want, all[work], len(all), e)
		}
	}
	look(0, 0)
	look(5*time.Minute, 5*time.Minute)
	look(8*time.Hour, 15*time.Minute) // the machine slept
	open[3000] = true
	look(5*time.Minute, 0)
	delete(open, 3000)
	look(5*time.Minute, 5*time.Minute)
	must(t, os.Chtimes(filepath.Join(gitdir, "index"), now, now.Add(time.Minute)))
	look(5*time.Minute, 0)
	look(5*time.Minute, 5*time.Minute)
	open = nil // could not look
	look(5*time.Minute, 0)
	open = map[int]bool{}
	look(5*time.Minute, 5*time.Minute)
	servers[0].Since = now.Add(time.Minute)
	look(5*time.Minute, 0)

	// Stopping it leaves the way back that `lynk server start` uses.
	cmd := exec.Command("sleep", "60")
	cmd.Dir = work
	must(t, cmd.Start())
	defer cmd.Process.Kill()
	go cmd.Wait()
	web := server(work)
	web.PID, web.Args, web.Since = cmd.Process.Pid, []string{"sleep", "60"}, processes(t.Context())[cmd.Process.Pid].since
	all := map[string]*tree{work: {root: work, gitdir: gitdir, servers: []instance{web}, unused: serverIdle - time.Minute}}
	var labels []string
	offer := func(kind, root, label string, do func() error) {
		labels = append(labels, kind+" "+root+" "+label)
		must(t, do())
	}
	offerUnused(t.Context(), n, all, offer)
	all[work].unused = serverIdle
	put(t, gitdir, "locked", "")
	offerUnused(t.Context(), n, all, offer)
	if len(labels) != 0 {
		t.Fatal(labels)
	}
	must(t, os.Remove(filepath.Join(gitdir, "locked")))
	offerUnused(t.Context(), n, all, offer)
	stopped, e := history(n)
	if want := "servers " + work + " stop web in " + work + ", unused for 1 day"; e != nil || len(labels) != 1 || labels[0] != want || len(stopped) != 1 || !slices.Contains(stopped[0].Can, "start") {
		t.Fatal(labels, stopped, e)
	}
	if _, alive := processes(t.Context())[web.PID]; alive {
		t.Fatal("still running")
	}
}
