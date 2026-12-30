package settings

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
)

func TestSaveConflictAndUndo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, err := Create(ctx, t.TempDir()+"/s", Network{Name: "home", Hub: "north"}, Machine{Name: "north", Address: "100.64.0.1", AlwaysOn: true})
	if err != nil {
		t.Fatal(err)
	}
	a, err := r.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cron := Encode(Cron{On: "north", When: "0 9 * * *", Command: "true"})
	b, err := r.Save(ctx, Change{Base: a.Rev, By: "sam", Files: map[string]string{"crons/tidy.yaml": cron, "crons/tidy.md": "# Tidy\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := b.Cron("tidy"); err != nil || c.Readme != "# Tidy\n" || c.On != "north" {
		t.Fatalf("%+v %v", c, err)
	}
	// From an old revision: another file is fine, the same one is not.
	if _, err := r.Save(ctx, Change{Base: a.Rev, Files: map[string]string{"agents/AGENTS.md": "Be kind.\n"}}); err != nil {
		t.Fatal(err)
	}
	var conflict *Conflict
	if _, err := r.Save(ctx, Change{Base: a.Rev, Files: map[string]string{"crons/tidy.yaml": cron + "paused: true\n"}}); !errors.As(err, &conflict) {
		t.Fatalf("expected a conflict, got %v", err)
	}
	now, _ := r.Load(ctx)
	for _, bad := range []map[string]string{
		{"machines/north.yaml": ""},
		{"machines/north.yaml": "adress: typo\n"},
		{"machines/south.yaml": Encode(Machine{Groups: map[string]string{"sites": "maybe"}})},
		{"machines/south.yaml": Encode(Machine{Disk: &Disk{FloorGB: 5, WarnGB: 5}})},
		{"machines/south.yaml": Encode(Machine{Disk: &Disk{Mounts: []string{"/"}}})},
		{"machines/south.yaml": Encode(Machine{Disk: &Disk{Freeze: []string{"24:00-01:00 UTC"}}})},
		{"../out.yaml": "x: 1\n"},
	} {
		if _, err := r.Save(ctx, Change{Base: now.Rev, Files: bad}); err == nil {
			t.Fatalf("%v was accepted", bad)
		}
	}
	if after, _ := r.Load(ctx); after.Rev != now.Rev || len(after.Data) != len(now.Data) {
		t.Fatal("a refused change left something behind")
	}
	if h, err := r.History(ctx, "crons/tidy.yaml"); err != nil || len(h) != 1 || h[0].By != "sam" {
		t.Fatalf("%v %v", h, err)
	}
}

func TestRepoIsNeverHalf(t *testing.T) {
	ctx := t.Context()
	// The person's own Git ignores things and wants signatures. That must not matter.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_DIR", home+"/elsewhere")
	if err := errors.Join(os.MkdirAll(home+"/git", 0o700), os.WriteFile(home+"/git/ignore", []byte("bin/\n"), 0o600),
		os.WriteFile(home+"/.gitconfig", []byte("[commit]\ngpgsign = true\n[core]\nautocrlf = true\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	r, err := Create(ctx, t.TempDir()+"/s", Network{Name: "home", Hub: "north"}, Machine{Name: "north"})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := r.Load(ctx)
	if _, err := Create(ctx, r.Dir, Network{Name: "home", Hub: "north"}, Machine{Name: "north"}); err == nil {
		t.Fatal("a second network in the same place")
	}
	text := "#!/bin/sh\necho 1 \n\n"
	if f, err := r.Save(ctx, Change{Base: first.Rev, By: "sam", Files: map[string]string{"bin/hello": text}}); err != nil || f.Data["bin/hello"] != text {
		t.Fatal(f.Data, err)
	}
	// Many at once, also from other processes with a Repo of their own, and readers in between.
	var all sync.WaitGroup
	for i := range 12 {
		all.Go(func() {
			p := fmt.Sprintf("agents/a%d.md", i)
			if _, err := (&Repo{Dir: r.Dir}).Save(ctx, Change{Base: first.Rev, Files: map[string]string{p: "x\n"}}); err != nil {
				t.Error(err)
			}
			if f, err := r.Load(ctx); err != nil || f.Data[p] != "x\n" || f.Valid([]string{"network.yaml"}) != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	now, err := r.Load(ctx)
	if err != nil || len(now.Data) != 2+1+12 {
		t.Fatal(len(now.Data), err)
	}
	if was, err := r.At(ctx, now.Rev, "bin/hello"); err != nil || was != text {
		t.Fatalf("%q %v", was, err)
	}
	if f, err := r.Save(ctx, Change{Base: now.Rev, Files: map[string]string{"bin/hello": ""}}); err != nil || f.Data["bin/hello"] != "" || len(f.Data) != 14 {
		t.Fatal(err)
	}
}

func TestNewerSettings(t *testing.T) {
	t.Parallel()
	f := Files{Data: map[string]string{
		"network.yaml":        "name: home\nhub: north\nmood: good\n",
		"machines/north.yaml": "address: 100.64.0.1\nhost: north\nalways_on: true\n",
		"crons/tidy.yaml":     "on: north\nwhen: 0 9 * * *\ncommand: \"true\"\nweather: sunny\n",
	}}
	if f.Network().Hub != "north" || len(f.Crons()) != 1 || f.Crons()[0].On != "north" {
		t.Fatal("settings of a newer version stopped this one")
	}
	if f.Newer("network.yaml") != "mood" || f.Newer("machines/north.yaml") != "" {
		t.Fatal(f.Newer("network.yaml"), f.Newer("machines/north.yaml"))
	}
	if f.Valid([]string{"network.yaml"}) == nil {
		t.Fatal("a misspelled field was saved")
	}
}

func TestParseFreeze(t *testing.T) {
	start, end, zone, err := ParseFreeze("23:15-01:30  UTC ")
	if err != nil || start != 1395 || end != 90 || zone.String() != "UTC" {
		t.Fatal(start, end, zone, err)
	}
	for _, spec := range []string{"1:00-02:00 UTC", "01:00-01:00 local", "01:60-02:00 UTC", "01:00-02:00"} {
		if _, _, _, err := ParseFreeze(spec); err == nil {
			t.Errorf("accepted %q", spec)
		}
	}
}
