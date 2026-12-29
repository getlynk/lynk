package artifact

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getlynk/lynk/internal/artifact/store"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/testnet"
)

// Interrupt a real HTTP stream after the receiver has written the first bytes.
type partialResponse struct {
	http.ResponseWriter
	ctx context.Context
}

func (p partialResponse) Write(b []byte) (int, error) {
	n, err := p.ResponseWriter.Write(b[:len(b)/2])
	if err != nil {
		return n, err
	}
	p.ResponseWriter.(http.Flusher).Flush()
	<-p.ctx.Done()
	return n, p.ctx.Err()
}

func TestBackupProcess(t *testing.T) {
	home := os.Getenv("LYNK_TEST_COPY_HOME")
	if home == "" {
		t.Skip("subprocess only")
	}
	n, e := node.OpenAt(home)
	if e != nil {
		t.Fatal(e)
	}
	if !n.IsHub() {
		if e := takeBackup(t.Context(), n, &backupStatus{}, false); e == nil {
			t.Fatal("accepted a partial response")
		}
		return
	}
	s, e := store.Open(n.Data("artifacts"))
	if e != nil {
		t.Fatal(e)
	}
	d := node.NewDaemon(n)
	serveCopies(d, s)
	routes := d.Mux
	d.Mux = http.NewServeMux()
	d.Mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/copies/live/"+os.Getenv("LYNK_TEST_PART")) {
			w = partialResponse{w, r.Context()}
		}
		routes.ServeHTTP(w, r)
	})
	if err := d.Serve(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestBackupProcessDeath(t *testing.T) {
	if testing.Short() {
		t.Skip("runs before a release")
	}
	for _, part := range []string{"objects", "vault"} {
		for _, victim := range []string{"hub", "peer"} {
			t.Run(part+"/"+victim, func(t *testing.T) {
				w := testnet.New(t, "hub", "peer")
				hub, peer := w.Node["hub"], w.Node["peer"]
				ctx := t.Context()
				must := func(e error) {
					t.Helper()
					if e != nil {
						t.Fatal(e)
					}
				}
				vault := hub.Data("vault")
				must(os.MkdirAll(vault, 0700))
				must(git(ctx, vault, "init", "-b", "main"))
				must(os.WriteFile(hub.Data("vault", "sample.age"), []byte("synthetic fixture"), 0600))
				must(git(ctx, vault, "add", "sample.age"))
				must(git(ctx, vault, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-m", "fixture"))
				hook := func(d *node.Daemon) { start(d, 0) }
				w.Start("hub", hook)
				var state backupStatus
				must(takeBackup(ctx, peer, &state, false))
				w.Stop("hub")
				s, e := store.Open(hub.Data("artifacts"))
				must(e)
				s.MinFree = 0
				who, e := s.Writer(ctx, "hub", true)
				must(e)
				data := strings.Repeat("fresh", 1024)
				hash := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
				must(s.Put(ctx, who.Space, "sha256:"+hash, strings.NewReader(data)))
				_, _, e = s.Publish(ctx, who, "", store.Draft{Title: "new", Files: []store.File{{Path: "new.txt", Digest: "sha256:" + hash}}})
				must(e)
				must(s.Close())
				launch := func(n *node.Node) *exec.Cmd {
					cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBackupProcess$")
					cmd.Env = append(os.Environ(), "LYNK_TEST_COPY_HOME="+n.Home, "LYNK_TEST_PART="+part)
					must(cmd.Start())
					t.Cleanup(func() {
						if cmd.ProcessState == nil {
							cmd.Process.Kill()
							cmd.Wait()
						}
					})
					return cmd
				}
				sender := launch(hub)
				w.Wait("sender", func() bool { return peer.JSON(ctx, "hub", "GET", "/look", nil, nil) == nil })
				receiver := launch(peer)
				path := "vault.bundle"
				if part == "objects" {
					path = filepath.Join("artifacts", "objects", who.Space, "sha256", hash[:2], hash)
				}
				w.Wait("partial file", func() bool {
					files, _ := filepath.Glob(peer.Data("backups", ".part-*", path))
					if len(files) != 1 {
						return false
					}
					info, e := os.Stat(files[0])
					return e == nil && info.Size() > 0
				})
				if victim == "peer" {
					must(receiver.Process.Kill())
					_ = receiver.Wait()
				}
				must(sender.Process.Kill())
				_ = sender.Wait()
				if victim == "hub" {
					must(receiver.Wait())
				}
				if latest(peer) != state.Last {
					t.Fatal("published an interrupted generation")
				}
				must(cleanUp(peer, true))
				w.Start("hub", hook)
				must(takeBackup(ctx, peer, &state, false))
				root := peer.Data("backups", state.Last)
				snap, e := saved(root)
				must(e)
				must(rehearse(ctx, root, t.TempDir(), snap))
				if _, e := os.Stat(filepath.Join(root, "artifacts", "objects", who.Space, "sha256", hash[:2], hash)); e != nil {
					t.Fatal("lost object")
				}
				if snap.Digests["vault"] == "" {
					t.Fatal("lost vault")
				}
			})
		}
	}
}
