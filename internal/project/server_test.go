package project

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

func TestLauncher(t *testing.T) {
	n := &node.Node{Home: t.TempDir()}
	dir := "/work/t3-1234"
	if protected(n, instance{Args: []string{dir + "/node", dir + "/script.js"}, Server: Server{Dir: dir, Name: "demo"}}) {
		t.Fatal("protected a worktree path")
	}
	ps := map[int]process{100: {name: "node", parent: 101}, 101: {name: "sh", parent: 102}, 102: {name: "npm run dev", parent: 103}, 103: {name: "codex"}}
	if launcher(100, ps, map[int]string{100: dir, 101: dir, 102: dir, 103: dir}) != 102 {
		t.Fatal("wrong launcher")
	}
	if !slices.Equal(restartArgs([]string{"npm run dev", ""}), []string{"npm", "run", "dev"}) {
		t.Fatal("saved process title")
	}
	t.Setenv("INVOCATION_ID", "demo")
	args := scopeArgs([]string{"node"})
	if (runtime.GOOS == "linux") != slices.Contains(args, "--scope") {
		t.Fatal("missing scope")
	}
}

func TestStopTree(t *testing.T) {
	for _, ignore := range []bool{false, true} {
		root := t.TempDir()
		script := "sleep 8 & touch ready; wait"
		if ignore {
			script = "trap '' TERM; " + script
		}
		cmd := exec.Command("sh", "-c", script)
		cmd.Dir = root
		must(t, cmd.Start())
		go cmd.Wait()
		pid := cmd.Process.Pid
		deadline := time.Now().Add(3 * time.Second)
		for missing(filepath.Join(root, "ready")) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		ps := processes(t.Context())
		if ps[pid].name == "" {
			t.Fatal("missing test process")
		}
		var children []int
		for id, x := range ps {
			if x.parent == pid {
				children = append(children, id)
			}
		}
		if len(children) == 0 {
			t.Fatal("missing test child")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		e := stopTree(ctx, pid, ps)
		cancel()
		if ignore {
			cmd.Process.Kill()
			for _, id := range children {
				if x, ok := processes(t.Context())[id]; ok && x.since.Equal(ps[id].since) {
					p, _ := os.FindProcess(id)
					p.Kill()
				}
			}
		}
		if (e != nil) != ignore {
			t.Fatal("incorrect stop result", e)
		}
	}
}

// Half a list must not pass for a whole one: what is missing in it would count as stopped, or as not in use.
func TestHalfAList(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "ps", fmt.Sprintf("#!/bin/sh\necho '7 1 %d 100 Tue Dec 29 10:00:00 2026 7 S node'\ntouch ready\nexec sleep 5\n", os.Getuid()))
	must(t, os.Chmod(filepath.Join(dir, "ps"), 0700))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Chdir(dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for missing(filepath.Join(dir, "ready")) && ctx.Err() == nil {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	if got := processes(ctx); len(got) != 0 {
		t.Fatal("trusted half a list", got)
	}
}

func TestIPv6(t *testing.T) {
	l, e := net.Listen("tcp6", "[::1]:0")
	if e != nil {
		t.Skip("no IPv6")
	}
	defer l.Close()
	if !answers(l.Addr().(*net.TCPAddr).Port) {
		t.Fatal("missed IPv6")
	}
}

func TestTransient(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd")
	}
	dir := t.TempDir()
	put(t, dir, "systemctl", "#!/bin/sh\ncase \"$*\" in *Transient*) echo yes;; *LoadState*) echo LoadState=loaded; echo MainPID=$PPID;; esac\n")
	put(t, dir, "systemd-run", "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$RESULT\"\n")
	for _, name := range []string{"systemctl", "systemd-run"} {
		must(t, os.Chmod(filepath.Join(dir, name), 0700))
	}
	t.Setenv("PATH", dir)
	t.Setenv("RESULT", filepath.Join(dir, "args"))
	s := instance{ID: "sample.service", Server: Server{Name: "sample", Kind: "service"}}
	must(t, rememberTransient(t.Context(), &s))
	if len(s.Args) == 0 || s.Dir == "" {
		t.Fatal("lost transient command")
	}
	put(t, dir, "systemctl", "#!/bin/sh\necho LoadState=not-found\n") // it is forgotten once it has stopped
	must(t, os.Chmod(filepath.Join(dir, "systemctl"), 0700))
	s.Args = []string{"node", "server.js"}
	must(t, action(t.Context(), &node.Node{Home: dir}, s, "start"))
	if !strings.Contains(read(t, dir, "args"), "--unit=sample.service") || !strings.Contains(read(t, dir, "args"), "node\nserver.js") {
		t.Fatal("missing restart command")
	}
}
