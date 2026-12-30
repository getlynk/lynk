package project_test

import (
	"errors"
	"os/exec"
	"testing"

	"filippo.io/age"
	"github.com/getlynk/lynk/internal/artifact"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/testnet"
)

// A removal must survive the real backup comparison and bundle restore.
func TestSecretBackup(t *testing.T) {
	if !project.Isolated(t) {
		return
	}
	ctx := t.Context()
	w := testnet.New(t, "hub", "backup")
	t.Setenv("LYNK_HOME", w.Node["hub"].Home)
	key, e := age.GenerateX25519Identity()
	if e != nil {
		t.Fatal(e)
	}
	for _, n := range w.Node {
		id := n.Identity
		id.Vault = key.String()
		if e := n.Become(id); e != nil {
			t.Fatal(e)
		}
	}
	start := func(d *node.Daemon) { project.Start(d); artifact.Start(d) }
	hub := w.Start("hub", start)
	peer := w.Start("backup", start)
	backup := func() *node.Node {
		t.Helper()
		var state struct{ Last, Problem string }
		if e := hub.JSON(ctx, "backup", "POST", "/backup", struct{}{}, &state); e != nil {
			t.Fatal(e)
		}
		if state.Last == "" || state.Problem != "" {
			t.Fatal("backup failed", state.Problem)
		}
		restored := &node.Node{Home: t.TempDir(), Identity: peer.Identity}
		path := peer.Data("backups", state.Last, "vault.bundle")
		if e := exec.CommandContext(ctx, "git", "clone", "--bare", path, restored.Data("vault")).Run(); e != nil {
			t.Fatal(e)
		}
		return restored
	}
	const name = "posthog/shop"
	value := node.NewKey()
	if e := project.SaveSecret(ctx, hub.Node, name, []byte(value)); e != nil {
		t.Fatal(e)
	}
	if got, e := project.LocalSecret(backup(), name); e != nil || string(got) != value {
		t.Fatal("backup lost a secret")
	}
	if e := project.DropSecret(ctx, hub.Node, name); e != nil {
		t.Fatal(e)
	}
	if _, e := project.LocalSecret(backup(), name); !errors.Is(e, project.ErrNoSecret) {
		t.Fatal("backup lost a removal")
	}
}
