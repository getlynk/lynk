// The program lynk puts the modules together.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/getlynk/lynk/internal/artifact"
	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/disk"
	"github.com/getlynk/lynk/internal/hook"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/page"
	"github.com/getlynk/lynk/internal/posthog"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/runner"
	"github.com/getlynk/lynk/internal/simulator"
	"github.com/getlynk/lynk/internal/site"
	"github.com/getlynk/lynk/internal/status"
	"github.com/getlynk/lynk/internal/task"
	"github.com/getlynk/lynk/internal/telemetry"
	"github.com/getlynk/lynk/internal/work"
)

func commands() cli.Commands {
	return slices.Concat(project.Commands(), simulator.Commands(), site.Commands(), artifact.Commands(), cron.Commands(), hook.Commands(), work.Commands(), task.Commands(), posthog.Commands(), runner.Commands(), machine.Commands(), disk.Commands(),
		notify.Commands(), page.Commands(), telemetry.Commands(), []cli.Command{status.Command, {
			Noun: "admin", Verb: "serve", Summary: "what runs in the background on every machine", Hidden: true, Run: serve,
		}})
}

func serve(c *cli.Ctx) error {
	d := node.NewDaemon(c.Node)
	machine.Start(d)
	disk.Start(d)
	notify.Start(d)
	project.Start(d)
	simulator.Start(d)
	cron.Start(d)
	hook.Start(d)
	runner.Start(d)
	site.Start(d)
	artifacts := artifact.Start(d)
	work.Start(d, artifacts.Hub())
	task.Start(d, artifacts.Hub())
	page.Start(d, artifacts)
	telemetry.Start(d)
	if err := d.Serve(c); err != nil {
		return err
	}
	return cli.Exit(0) // being asked to stop is no failure
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "task" && os.Args[2] == "guard" {
		os.Exit(task.Guard(os.Stdin))
	}
	if path, e := os.Executable(); e == nil {
		if restored, err := machine.RecoverUpdate(path); err != nil {
			fmt.Fprintln(os.Stderr, "Could not restore an interrupted update:", err)
			os.Exit(1)
		} else if restored {
			_ = syscall.Exec(path, os.Args, os.Environ())
			os.Exit(1)
		}
	}
	// These need each other the other way round.
	machine.ProjectFolder = project.Folder
	disk.SavedEnv, disk.Idle = project.SavedEnv, project.Idle
	artifact.Looking = status.Look(commands())
	machine.Handover, page.JoinHandler = artifact.Handover, machine.JoinHandler
	for _, k := range []string{"HOME", "LYNK_HOME"} { // for what starts from here too
		if v := os.Getenv(k); v != "" {
			os.Setenv(k, node.Real(v))
		}
	}
	private()
	os.Setenv("PATH", path(os.Getenv("PATH"), os.Getenv("HOME")))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := commands().Main(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// private closes LYNK's own folders to other accounts. No umask: what LYNK starts, such as git, crons
// and builds, makes ordinary files.
func private() {
	home := os.Getenv("LYNK_HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	n := &node.Node{Home: home}
	if _, e := os.Stat(n.Config()); home == "" || e != nil {
		return // not set up
	}
	for _, dir := range []string{n.Config(), n.Data(), n.State()} {
		_ = os.MkdirAll(dir, 0700)
		if st, e := os.Stat(dir); e == nil && st.Mode()&0077 != 0 {
			_ = os.Chmod(dir, 0700)
		}
	}
}

// path adds where people install programs: services and setup scripts start with a bare PATH.
func path(now, home string) string {
	have := filepath.SplitList(now)
	for _, p := range []string{filepath.Join(home, ".local/bin"), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		if !slices.Contains(have, p) {
			have = append(have, p)
		}
	}
	return strings.Join(have, string(os.PathListSeparator))
}
