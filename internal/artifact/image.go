package artifact

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/getlynk/lynk/internal/docker"
	"github.com/getlynk/lynk/internal/node"
)

//go:embed convert/Dockerfile
var recipe []byte

//go:embed convert/fonts.conf
var fonts []byte

const imageName = "ghcr.io/getlynk/lynk-convert:"

type image struct {
	d       *node.Daemon
	ready   atomic.Bool
	catchUp func(context.Context)
}

func (i *image) report(state, why string) {
	i.d.Tell("converter", fields{"state": state, "why": why, "image": imageName + node.Version})
}
func (i *image) prepare(ctx context.Context) (failure error) {
	if err := docker.Ready(ctx, i.d.Node); err != nil {
		i.ready.Store(false)
		i.report("no Docker", "Start Docker on the hub.")
		return err
	}
	defer func() {
		if failure != nil {
			i.ready.Store(false)
			i.report("missing", "The document image could not be installed. Check Docker on the hub.")
		}
	}()
	tag := imageName + node.Version
	_, err := docker.Output(ctx, i.d.Node, "image", "inspect", tag)
	if err != nil || node.Version == "dev" && !i.ready.Load() {
		i.report("building", "Preparing the document image.")
		if node.Version != "dev" {
			_, err = docker.Output(ctx, i.d.Node, "pull", tag)
		}
		if node.Version == "dev" || err != nil {
			if runtime.GOOS != "linux" {
				return errors.New("Docker could not pull the Linux document image")
			}
			dir, err := os.MkdirTemp("", "lynk-convert-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(dir)
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			program, err := os.ReadFile(exe)
			if err != nil {
				return err
			}
			for name, data := range map[string][]byte{"lynk": program, "Dockerfile": recipe, "fonts.conf": fonts} {
				p := filepath.Join(dir, name)
				// The image keeps these rights, and another user runs it. Chmod, because the service's umask hides them.
				if err := errors.Join(os.WriteFile(p, data, 0600), os.Chmod(p, 0755)); err != nil {
					return err
				}
			}
			if _, err := docker.Output(ctx, i.d.Node, "build", "-t", tag, dir); err != nil {
				return err
			}
		}
	}
	if !i.ready.Swap(true) && i.catchUp != nil {
		i.catchUp(ctx)
	}
	i.report("ready", "")
	return nil
}
func (i *image) command(ctx context.Context, ext string) *exec.Cmd {
	return docker.Command(ctx, i.d.Node, "run", "--rm", "-i", "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--memory", "1500m", "--memory-swap", "1500m", "--cpus", "3", "--pids-limit", "256", "--tmpfs", "/tmp:size=600m,mode=1777", imageName+node.Version, ext)
}
func (i *image) start(catchUp func(context.Context)) {
	i.catchUp = catchUp
	i.report("missing", "Checking the document image.")
	i.d.Every("document image", 15*time.Minute, i.prepare)
}
