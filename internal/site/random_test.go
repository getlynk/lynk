package site

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Run a seed against disposable peer daemons and the real data helper.
func TestRandomRecovery(t *testing.T) {
	slow(t)
	seed, e := strconv.ParseInt(os.Getenv("LYNK_RANDOM_SEED"), 10, 64)
	if e != nil {
		t.Skip("set LYNK_RANDOM_SEED for the long recovery test")
	}
	t.Log("seed", seed)
	rng := rand.New(rand.NewSource(seed))
	ctx := t.Context()
	testHelper(t)
	nw := setup(t)
	m := nw.hosts["two"]
	j := m.lock("stack")
	defer func() { j.unlock() }()
	root := t.TempDir()
	sub := filepath.Join(root, "sub", "logs")
	omit := filepath.Join(root, "keep")
	s := Site{Name: "stack", Kind: "stack", On: "two", Stopped: time.Now(), Service: "web", Inner: 80, Port: 8501, Backup: &Backup{To: "one", Keep: 2, Exclude: []string{omit}}, Data: []Folder{{Host: root, Inside: "/root"}, {Host: root, Inside: "/again"}, {Host: sub, Inside: "/logs"}, {Host: omit, Inside: "/keep"}}}
	must(t, os.MkdirAll(j.dir, 0700))
	defer func() { must(t, j.volume(context.Background(), root, true, nil, nil, `find . -mindepth 1 -delete`)) }()
	written := map[string]bool{}
	n := 0
	addFile := func(dir string) string {
		n++
		file := filepath.Join(dir, fmt.Sprintf("- odd\n*' %d", n))
		data := fmt.Sprintf("written-%d", n)
		write(t, file, data)
		written[data] = true
		return file
	}
	first := addFile(root)
	must(t, os.Link(first, filepath.Join(root, "other")))
	addFile(omit)
	addFile(sub)
	check := func(clean bool) {
		seen := map[string]bool{}
		must(t, filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if !d.IsDir() && (!clean || !strings.Contains(path, "/.lynk-before-")) {
				seen[string(fileBytes(path))] = true
			}
			return nil
		}))
		for data := range written {
			if !seen[data] {
				if clean {
					delete(written, data)
				} else {
					t.Fatal("lost", data)
				}
			}
		}
	}
	j.tell()
	_, e = j.backup(ctx, s)
	must(t, e)
	start := time.Now()
	actions := []string{"backup", "restore", "undo", "move", "gone", "publish", "clean", "dead disk", "damaged record", "damaged manifest", "failed start", "remove", "third host"}
	for round := 0; round == 0 || time.Since(start) < 40*time.Second; round++ {
		for _, i := range rng.Perm(len(actions)) {
			if round > 0 && time.Since(start) >= 40*time.Second {
				return
			}
			t.Log(actions[i])
			addFile([]string{root, omit, sub}[rng.Intn(3)])
			switch actions[i] {
			case "backup":
				_, e = j.backup(ctx, s)
				must(t, e)
			case "restore":
				must(t, j.restore(ctx, s, request{}))
			case "undo":
				stream, e := j.stream(ctx, s, snapshot{}, false)
				must(t, e)
				t.Setenv("LYNK_KILL_INDEX", strconv.Itoa(rng.Intn(2)))
				killReceiver(t, j, s, "restore", t.TempDir(), stream)
				stream.Close()
				j.unlock()
				j = m.lock(s.Name)
				must(t, j.undoRestore(ctx, s))
			case "dead disk":
				t.Run("disk", TestRecoveryDeadDiskLiveMachine)
			case "damaged record":
				t.Run("record", TestRecoveryGoneDamagedRecord)
			case "damaged manifest":
				t.Run("manifest", TestRecoveryBadManifestBlocksAll)
			case "failed start":
				t.Run("start", TestRecoveryGoneAppDoesNotStart)
			case "remove":
				t.Run("remove", TestRecoveryCleanAfterRm)
			case "third host":
				t.Run("third", TestRecoveryGoneTwice)
			case "move":
				t.Run("nested", TestMoveNestedThroughCLI)
			case "gone":
				t.Run("gone", TestGone)
			case "publish":
				dir := t.TempDir()
				write(t, filepath.Join(dir, "index.html"), "publish")
				nw.call(true, "publish", "demo", dir)
			case "clean":
				check(true)
				must(t, j.cleanBefore(ctx, s))
			}
			check(false)
		}
	}
}

func TestMoveNestedThroughCLI(t *testing.T) {
	slow(t)
	testHelper(t)
	n := threeMachines(t)
	src, dst := t.TempDir(), t.TempDir()
	srcSub, dstSub := filepath.Join(src, "app", "logs"), filepath.Join(dst, "app", "logs")
	write(t, filepath.Join(srcSub, "odd\nname"), "log")
	write(t, filepath.Join(src, "app", "db"), "value")
	must(t, os.MkdirAll(dstSub, 0700))
	j, _ := stackFixture(t, n, src, srcSub)
	write(t, filepath.Join(j.version(1), "version.json"), "{}")
	j.tell()
	j.unlock()
	d := n.hosts["three"]
	defer func() {
		job := d.lock("demo")
		if job != nil {
			defer job.unlock()
			must(t, job.volume(context.Background(), dst, true, nil, nil, "find . -mindepth 1 -delete"))
		}
	}()
	if out, ok := runSite(t, "move", "demo", "three", "--data", dst+":/d0", "--data", dstSub+":/d1"); !ok {
		t.Fatal(out)
	}
	if n.site().On != "three" || string(fileBytes(filepath.Join(dstSub, "odd\nname"))) != "log" || string(fileBytes(filepath.Join(dst, "app", "db"))) != "value" {
		t.Fatal("wrong nested move")
	}
}
