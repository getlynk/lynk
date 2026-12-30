package project

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/testnet"
)

func TestRecoverVault(t *testing.T) {
	parallelNet(t)
	ctx := t.Context()
	w := testnet.New(t, "hub", "peer")
	identity, e := age.GenerateX25519Identity()
	must(t, e)
	for _, n := range w.Node {
		id := n.Identity
		id.Vault = identity.String()
		must(t, n.Become(id))
	}
	hub := w.Start("hub", registerVault)
	peer := w.Start("peer", registerVault)
	_, e = hub.Save(ctx, "test", "projects", func(settings.Files) (map[string]string, error) {
		return map[string]string{"projects/one.yaml": settings.Encode(Project{Repo: "you/one"}), "projects/two.yaml": settings.Encode(Project{Repo: "you/two"})}, nil
	})
	must(t, e)
	w.Wait("the projects on peer", func() bool { return len(peer.Settings().Names("projects")) == 2 })
	save := func(n *node.Node, dir, project string, version uint64) {
		b, e := seal(n, book{Project: project, Repo: canonical("you/" + project), Version: version, Items: map[string]entry{}})
		must(t, e)
		must(t, commitVault(ctx, dir, project, b, "test"))
	}
	save(hub.Node, hub.Data("vault"), "one", 2)
	save(hub.Node, hub.Data("vault"), "two", 4)
	save(peer.Node, peer.Data("vault"), "one", 5)
	save(peer.Node, peer.Data("vault"), "two", 3)
	for _, kind := range []string{"--bare", "--no-bare"} { // as restored, and with a working folder
		restored := filepath.Join(t.TempDir(), "vault")
		gitOK(t, hub.Home, "clone", "--quiet", kind, hub.Data("vault"), restored)
		must(t, MergeVault(ctx, peer.Node, restored))
		for name, want := range map[string]uint64{"one": 5, "two": 4} {
			s, e := localVault(restored, name)
			must(t, e)
			if b, e := openBook(hub.Node, name, s.Data); e != nil || b.Version != want {
				t.Fatal("wrong recovered version", name, e)
			}
		}
	}
	// The newest copy wins also between machines that are up, whoever has it.
	for name, want := range map[string]uint64{"one": 5, "two": 4} {
		for _, n := range []*node.Node{peer.Node, hub.Node} {
			if b, _, _, e := fetchBook(ctx, n, name); e != nil || b.Version != want {
				t.Fatal("reconciliation", n.Name, name, e)
			}
		}
	}

	w.Stop("peer")
	restored := filepath.Join(t.TempDir(), "vault")
	gitOK(t, hub.Home, "clone", "--quiet", "--bare", hub.Data("vault"), restored)
	must(t, os.WriteFile(peer.Data("vault", "refs", "heads", "main"), nil, 0600))
	must(t, MergeVault(ctx, peer.Node, restored))
	gitOK(t, restored, "fsck", "--strict")
}

func TestReturningVault(t *testing.T) {
	if !Isolated(t) {
		return
	}
	ctx := t.Context()
	w := testnet.New(t, "hub", "peer")
	key, e := age.GenerateX25519Identity()
	must(t, e)
	for _, n := range w.Node {
		id := n.Identity
		id.Vault = key.String()
		must(t, n.Become(id))
	}
	hub := w.Start("hub", registerVault)
	peer := w.Start("peer", registerVault)
	src := repo(t)
	p := Project{Name: "shop", Repo: src}
	_, e = hub.Save(ctx, "test", "project", func(settings.Files) (map[string]string, error) {
		return map[string]string{"projects/shop.yaml": settings.Encode(p)}, nil
	})
	must(t, e)
	w.Wait("settings", func() bool { return len(peer.Settings().Names("projects")) == 1 })
	root := p.dir(peer.Node)
	must(t, os.MkdirAll(filepath.Dir(root), 0700))
	gitOK(t, peer.Home, "clone", src, root)
	t.Setenv("LYNK_HOME", peer.Home)
	t.Chdir(root)
	const prefix = ".env\x00"
	save := func(n *node.Node, version uint64, keys map[string]string) []byte {
		b := book{Project: p.Name, Repo: canonical(src), Version: version, Items: map[string]entry{}}
		for k, v := range keys {
			b.Items[prefix+k] = entry{Raw: []byte(v)}
		}
		data, e := seal(n, b)
		must(t, e)
		must(t, commitVault(ctx, n.Data("vault"), p.Name, data, "test"))
		return data
	}
	for _, version := range []uint64{6, 8} {
		base := save(hub.Node, 5, map[string]string{"BOTH": "initial", "ONE": "initial", "TWO": "initial", "GONE": "initial"})
		must(t, commitVault(ctx, peer.Data("vault"), p.Name, base, "common"))
		save(hub.Node, 6, map[string]string{"BOTH": "synthetic-hub", "ONE": "updated", "TWO": "initial", "NEW": "hub"})
		save(peer.Node, version, map[string]string{"BOTH": "synthetic-peer", "ONE": "initial", "TWO": "updated", "GONE": "initial", "EXTRA": "peer"})
		for _, n := range []*node.Node{peer.Node, hub.Node, peer.Node} {
			v, _, _, e := fetchBook(ctx, n, p.Name)
			must(t, e)
			if len(v.Items) != 5 || string(v.Items[prefix+"BOTH"].Raw) != "synthetic-hub" || string(v.Items[prefix+"ONE"].Raw) != "updated" || string(v.Items[prefix+"TWO"].Raw) != "updated" || len(v.Conflicts) != 1 || len(v.Conflicts[prefix+"BOTH"]) != 1 {
				t.Fatal("incorrect three-way merge")
			}
		}
		var out bytes.Buffer
		call := func(args ...string) int {
			out.Reset()
			return cli.Commands(Commands()).Main(ctx, append([]string{"env"}, args...), nil, &out, &out)
		}
		if call("list") != 3 || !strings.Contains(out.String(), "resolve BOTH") || strings.Contains(out.String(), "synthetic") {
			t.Fatal("missing or unsafe conflict instructions")
		}
		if call("resolve", "BOTH", "--copy", "1") != 0 {
			t.Fatal("resolve failed")
		}
		v, _, _, e := fetchBook(ctx, hub.Node, p.Name)
		must(t, e)
		if len(v.Conflicts) != 0 || string(v.Items[prefix+"BOTH"].Raw) != "synthetic-peer" {
			t.Fatal("choice did not reach hub")
		}
	}
}

func TestDamagedVault(t *testing.T) {
	t.Parallel()
	p := Project{Name: "demo", Repo: repo(t)}
	n, _ := checkoutFixture(t, p)
	key, e := age.GenerateX25519Identity()
	must(t, e)
	n.Vault = key.String()
	backup := filepath.Join(t.TempDir(), "vault")
	b, e := seal(n, book{Project: p.Name, Repo: canonical(p.Repo), Items: map[string]entry{}})
	must(t, e)
	must(t, commitVault(t.Context(), backup, p.Name, b, "backup"))
	must(t, commitVault(t.Context(), n.Data("vault"), p.Name, []byte("damaged"), "local"))
	var log bytes.Buffer
	must(t, MergeVault(&cli.Ctx{Context: t.Context(), Node: n, Log: &log}, n, backup))
	paths, _ := filepath.Glob(n.Data("vault") + ".damaged-*")
	if len(paths) != 1 || !strings.Contains(log.String(), paths[0]) {
		t.Fatal("missing recovery notice")
	}
	old, e := localVault(paths[0], p.Name)
	must(t, e)
	restored, e := localVault(backup, p.Name)
	must(t, e)
	if string(old.Data) != "damaged" || !bytes.Equal(restored.Data, b) {
		t.Fatal("lost a copy")
	}
}

func TestVaultSecrets(t *testing.T) {
	parallelNet(t)
	ctx := t.Context()
	w := testnet.New(t, "hub", "peer")
	key, e := age.GenerateX25519Identity()
	must(t, e)
	for _, n := range w.Node {
		id := n.Identity
		id.Vault = key.String()
		must(t, n.Become(id))
	}
	hub := w.Start("hub", registerVault)
	peer := w.Start("peer", registerVault)
	const name = "hook/shop"
	for _, bad := range []string{"shop", "hook/", "/shop", "hook/../shop", "../shop", "hook/Shop", "hook/a/b"} {
		if SaveSecret(ctx, hub.Node, bad, []byte("fixture")) == nil {
			t.Fatal("accepted invalid secret name")
		}
	}
	// The project and directory have the same name.
	must(t, publishBook(ctx, hub.Node, book{Project: "secrets", Items: map[string]entry{}}, ""))
	first, next := []byte(node.NewKey()), []byte(node.NewKey())
	must(t, SaveSecret(ctx, peer.Node, name, first))
	old, e := localVault(hub.Data("vault"), secretDir+name)
	must(t, e)
	if bytes.Contains(old.Data, first) {
		t.Fatal("plain value in vault")
	}
	if _, e := openSecret(hub.Node, "hook/other", old.Data); e == nil {
		t.Fatal("opened a renamed secret")
	}
	if v, e := LocalSecret(hub.Node, name); e != nil || !bytes.Equal(v, first) {
		t.Fatal("missing secret on hub")
	}
	must(t, hub.PauseWrites(ctx))
	if SaveSecret(ctx, peer.Node, name, next) == nil {
		t.Fatal("wrote while moving")
	}
	must(t, hub.ResumeWrites())
	w.Stop("peer")
	must(t, SaveSecret(ctx, hub.Node, name, next))
	must(t, SaveSecret(ctx, hub.Node, "posthog/shop", first))
	peer = w.Start("peer", registerVault)
	w.Wait("secret catch-up", func() bool {
		v, _ := LocalSecret(peer.Node, name)
		other, _ := LocalSecret(peer.Node, "posthog/shop")
		return bytes.Equal(v, next) && bytes.Equal(other, first)
	})
	must(t, hub.JSON(ctx, "peer", "PUT", "/vault-copy/"+secretDir+name, old, nil))
	if v, e := LocalSecret(peer.Node, name); e != nil || !bytes.Equal(v, next) {
		t.Fatal("a late copy rolled a secret back")
	}
	newer, e := seal(hub.Node, secret{Name: name, Version: 3, Value: first})
	must(t, e)
	if e := hub.JSON(ctx, "hub", "PUT", "/vault/"+secretDir+name, snapshot{old.Rev, newer}, nil); e == nil {
		t.Fatal("hub accepted a stale revision")
	}
	dir := hub.Data("vault")
	backup := filepath.Join(t.TempDir(), "backup")
	gitOK(t, hub.Home, "clone", "--bare", dir, backup)
	must(t, DropSecret(ctx, hub.Node, name))
	if _, e := LocalSecret(peer.Node, name); !errors.Is(e, ErrNoSecret) {
		t.Fatal("removal did not reach peer")
	}
	w.Stop("hub")
	if v, e := Secret(ctx, peer.Node, "posthog/shop"); e != nil || !bytes.Equal(v, first) {
		t.Fatal("could not read offline")
	}
	// The backup has an older hook and a newer PostHog key.
	data, e := seal(peer.Node, secret{Name: "posthog/shop", Version: 2, Value: next})
	must(t, e)
	must(t, commitVault(ctx, backup, secretDir+"posthog/shop", data, "test"))
	must(t, MergeVault(ctx, peer.Node, backup))
	removed, _, e := readSecret(peer.Node, backup, name)
	must(t, e)
	value, _, e := readSecret(peer.Node, backup, "posthog/shop")
	must(t, e)
	if !removed.Removed || !bytes.Equal(value.Value, next) {
		t.Fatal("recovery lost a newer revision")
	}
	b, e := localVault(backup, "secrets")
	must(t, e)
	if v, e := openBook(peer.Node, "secrets", b.Data); e != nil || len(v.Items) != 0 || v.Version != 1 {
		t.Fatal("secret interfered with a project")
	}
}

// Start sets LYNK_PROGRAM if it differs. Set it before parallel tests resume.
func parallelNet(t *testing.T) {
	t.Helper()
	if err := os.Setenv("LYNK_PROGRAM", testnet.Program(t)); err != nil {
		t.Fatal(err)
	}
	t.Parallel()
}
