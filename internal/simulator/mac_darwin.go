package simulator

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/getlynk/lynk/internal/node"
)

// The engine uses parts of Xcode that differ from one version to the next, so each Mac builds its own.
//
//go:embed engine
var sources embed.FS

var local = mac{find: find, engine: engine, pose: pose, create: create, boot: boot, remove: remove, exists: exists, systems: systems}

func find(ctx context.Context, name string) (device, error) {
	out, err := exec.CommandContext(ctx, "xcrun", "simctl", "list", "devices", "booted", "-j").Output()
	var data struct {
		Devices map[string][]struct{ Name, UDID, DeviceTypeIdentifier string }
	}
	if err != nil || json.Unmarshal(out, &data) != nil {
		return device{}, errors.New("Xcode did not list the simulators of this Mac")
	}
	var found []device
	for system, all := range data.Devices {
		if !strings.Contains(system, ".iOS-") {
			continue
		}
		for _, x := range all {
			if x.Name == name || x.UDID == name {
				found = append(found, device{ID: x.UDID, Name: x.Name, Folds: strings.HasSuffix(x.DeviceTypeIdentifier, ".iPhone-Duo")})
			}
		}
	}
	switch len(found) {
	case 0:
		return device{}, node.Fix("server_missing", fmt.Sprintf("no iOS simulator called %s runs here", name), "lynk server list", false)
	case 1:
		return found[0], nil
	}
	var ids []string
	for _, x := range found {
		ids = append(ids, x.ID)
	}
	return device{}, node.Fix("server_missing", fmt.Sprintf("%d simulators are called %s. Give the ID of one: %s", len(found), name, strings.Join(ids, ", ")), "lynk server list", false)
}

var building sync.Mutex

// built is the folder with the programs, made for these sources and this Xcode.
func built(ctx context.Context) (dir, xcode string, err error) {
	building.Lock()
	defer building.Unlock()
	out, err := exec.CommandContext(ctx, "xcode-select", "-p").Output()
	if err != nil {
		return "", "", errors.New("install Xcode 27 to use simulators from the page")
	}
	xcode = strings.TrimSpace(string(out))
	version, err := os.ReadFile(filepath.Join(xcode, "..", "version.plist"))
	if err != nil {
		return "", "", errors.New("choose Xcode 27 with xcode-select to use simulators from the page")
	}
	n, err := node.Open()
	if err != nil {
		return "", "", err
	}
	hash := sha256.New()
	hash.Write(version)
	files, _ := fs.Glob(sources, "engine/*")
	for _, f := range files {
		b, _ := sources.ReadFile(f)
		hash.Write(b)
	}
	root := n.State("simulator")
	dir = filepath.Join(root, fmt.Sprintf("%x", hash.Sum(nil)[:8]))
	if _, err := os.Stat(dir); err == nil {
		return dir, xcode, nil
	}
	if err := os.RemoveAll(root); err != nil { // older ones, and what an interrupted build left
		return "", "", err
	}
	work := dir + ".new"
	if err := os.MkdirAll(work, 0700); err != nil {
		return "", "", err
	}
	if err := os.CopyFS(work, sources); err != nil {
		return "", "", err
	}
	private := "/Library/Developer/PrivateFrameworks"
	swift, _ := filepath.Glob(work + "/engine/*.swift")
	for _, line := range [][]string{
		{"clang", "-target", "arm64-apple-macosx27.0", "-O2", "-c", "engine/Digitizer.c", "-o", "Digitizer.o"},
		append([]string{"swiftc", "-O", "-parse-as-library", "-target", "arm64-apple-macosx27.0", "-import-objc-header", "engine/Digitizer.h",
			"-F", private, "-F", private + "/CoreDevice.framework/Frameworks", "-framework", "CoreDevice", "-framework", "UniversalHID",
			"Digitizer.o", "-o", "show"}, swift...),
		// This one runs inside the simulator.
		{"--sdk", "iphonesimulator", "clang", "-arch", "arm64", "-mios-simulator-version-min=17.0", "-fobjc-arc",
			"-framework", "Foundation", "-framework", "IOKit", "engine/pose.m", "-o", "pose"},
	} {
		cmd := exec.CommandContext(ctx, "xcrun", line...)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.WriteFile(n.State("simulator.log"), out, 0600)
			return "", "", fmt.Errorf("the part that shows simulators needs an Apple silicon Mac with macOS 27 and Xcode 27. What the build said is in %s", n.State("simulator.log"))
		}
	}
	return dir, xcode, os.Rename(work, dir)
}

func engine(ctx context.Context, id string, args ...string) (*exec.Cmd, error) {
	dir, xcode, err := built(ctx)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(filepath.Join(dir, "show"), append([]string{id}, args...)...)
	cmd.Env = append(os.Environ(), "DEVELOPER_DIR="+xcode)
	return cmd, nil
}

func pose(ctx context.Context, x device) (*exec.Cmd, error) {
	dir, _, err := built(ctx)
	cmd := exec.Command("xcrun", "simctl", "spawn", x.ID, filepath.Join(dir, "pose"))
	if x.Folds {
		cmd.Args = append(cmd.Args, "folds")
	}
	return cmd, err
}

type system struct {
	Identifier, Version, Platform string
	IsAvailable                   bool
	SupportedDeviceTypes          []struct{ Name, Identifier string }
}

func simctl(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "xcrun", append([]string{"simctl"}, args...)...)
	out, err := cmd.Output()
	var failed *exec.ExitError
	if errors.As(err, &failed) {
		text, _, _ := strings.Cut(strings.TrimSpace(string(failed.Stderr)), "\n")
		return "", fmt.Errorf("simctl %s: %s", args[0], text)
	}
	return strings.TrimSpace(string(out)), err
}

func available(ctx context.Context) ([]system, error) {
	out, err := simctl(ctx, "list", "runtimes", "-j")
	if err != nil {
		return nil, err
	}
	var data struct{ Runtimes []system }
	err = json.Unmarshal([]byte(out), &data)
	return slices.DeleteFunc(data.Runtimes, func(x system) bool { return !x.IsAvailable || x.Platform != "iOS" }), err
}

func systems(ctx context.Context) (map[string][]string, error) {
	all, err := available(ctx)
	out := map[string][]string{}
	for _, x := range all {
		for _, d := range x.SupportedDeviceTypes {
			out[x.Version] = append(out[x.Version], d.Name)
		}
	}
	return out, err
}

func create(ctx context.Context, name, device, system string) (string, error) {
	all, err := available(ctx)
	if err != nil {
		return "", err
	}
	for _, x := range all {
		for _, d := range x.SupportedDeviceTypes {
			if x.Version == system && d.Name == device {
				return simctl(ctx, "create", name, d.Identifier, x.Identifier)
			}
		}
	}
	return "", fmt.Errorf("there is no %s with iOS %s here any more", device, system)
}

func boot(ctx context.Context, id string) error {
	_, err := simctl(ctx, "bootstatus", id, "-b")
	return err
}

func remove(ctx context.Context, id string) error {
	_, _ = simctl(ctx, "shutdown", id) // fails if it is off
	_, err := simctl(ctx, "delete", id)
	return err
}

func exists(ctx context.Context) (map[string]bool, error) {
	out, err := simctl(ctx, "list", "devices", "-j")
	if err != nil {
		return nil, err
	}
	var data struct {
		Devices map[string][]struct{ UDID string }
	}
	if err := json.Unmarshal([]byte(out), &data); err != nil {
		return nil, err
	}
	all := map[string]bool{}
	for _, devices := range data.Devices {
		for _, x := range devices {
			all[x.UDID] = true
		}
	}
	return all, nil
}
