package simulator

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/settings"
	"github.com/getlynk/lynk/internal/site"
)

// On Linux the simulators are those of x86Sim, if somebody installed it with a version of iOS. It limits by itself how
// many run and shows them in a page of its own.
var local = mac{x86sim: true, find: find, create: create, boot: boot, remove: remove, exists: exists, systems: systems, still: still, full: full, link: link}

const hub = "7380" // the port of its page
const serve = "x86sim serve --require-token"

func program() (string, error) {
	home, _ := os.UserHomeDir()
	for _, p := range []string{"x86sim", filepath.Join(home, ".local/bin/x86sim")} {
		if p, err := exec.LookPath(p); err == nil {
			return p, nil
		}
	}
	return "", node.Fix("server_missing", "iOS simulators run on a Mac, or on Linux with x86Sim. Choose a machine with --on", "lynk machine list", false)
}

func x86sim(ctx context.Context, args ...string) ([]byte, error) {
	p, err := program()
	if err != nil {
		return nil, err
	}
	out, err := exec.CommandContext(ctx, p, args...).Output()
	var failed *exec.ExitError
	if errors.As(err, &failed) {
		lines := strings.Split(strings.TrimSpace(string(failed.Stderr)), "\n")
		return out, fmt.Errorf("x86sim %s: %s", args[0], cmp.Or(lines[len(lines)-1], err.Error()))
	}
	return out, err
}

type phone struct{ ID, Name, Model, OS, State, Kind string }

func phones(ctx context.Context) ([]phone, error) {
	out, err := x86sim(ctx, "device", "list", "--json")
	if err != nil {
		return nil, err
	}
	var data struct{ Phones []phone }
	return data.Phones, json.Unmarshal(out, &data)
}

func find(ctx context.Context, name string) (device, error) {
	all, err := phones(ctx)
	if err != nil {
		return device{}, err
	}
	for _, x := range all {
		if (x.Name == name || x.ID == name) && x.State == "running" {
			return device{ID: x.ID, Name: x.Name}, nil
		}
	}
	return device{}, node.Fix("server_missing", fmt.Sprintf("no iOS simulator called %s runs here", name), "lynk simulator list", false)
}

func exists(ctx context.Context) (map[string]bool, error) {
	if _, err := program(); err != nil {
		return nil, nil
	}
	all, err := phones(ctx)
	there := map[string]bool{}
	for _, x := range all {
		there[x.ID] = true
	}
	return there, err
}

func systems(ctx context.Context) (map[string][]string, error) {
	if _, err := program(); err != nil {
		return nil, nil
	}
	list, err := x86sim(ctx, "runtime", "list", "--json")
	if err != nil {
		return nil, err
	}
	var data struct {
		Runtimes []struct {
			Version, Platform string
			Downloaded        bool
		}
	}
	if err := json.Unmarshal(list, &data); err != nil {
		return nil, err
	}
	out, err := x86sim(ctx, "device", "models")
	if err != nil {
		return nil, err
	}
	var models []string
	for line := range strings.Lines(string(out)) {
		// "iPhone 17 Pro    iPhone18,1   1206x2622 @3x". Apple's firmware for real devices is something else.
		if name := strings.TrimSpace(column.Split(line, 2)[0]); (strings.HasPrefix(name, "iPhone") || strings.HasPrefix(name, "iPad")) && !strings.Contains(line, "(retail)") {
			models = append(models, name)
		}
	}
	all := map[string][]string{}
	for _, r := range data.Runtimes {
		if r.Platform == "ios" && r.Downloaded {
			all[r.Version] = models
		}
	}
	return all, nil
}

var column = regexp.MustCompile(` {2,}| (iPhone|iPad)\d+,\d`) // a long name has only one space behind it

func full(ctx context.Context) bool {
	var data struct {
		Limits struct {
			Max int `json:"max_devices"`
		}
		Usage struct{ Devices int }
	}
	out, err := x86sim(ctx, "limits", "--json")
	return err == nil && json.Unmarshal(out, &data) == nil && data.Limits.Max > 0 && data.Usage.Devices >= data.Limits.Max
}

// create copies a phone that was set up once, because the first start of a new one takes minutes.
func create(ctx context.Context, name, model, system string) (string, error) {
	all, err := phones(ctx)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(all, func(x phone) bool { return x.Name == name }) {
		return "", node.Fix("already_exists", "x86Sim has a phone called "+name+" that LYNK did not make. Take another name", "lynk simulator list", false)
	}
	id := "device-a64-" + name
	base := "lynk-" + strings.Trim(odd.ReplaceAllString(strings.ToLower(model+"-"+system), "-"), "-")
	out, err := x86sim(ctx, "saved", "list", "--json")
	if err != nil {
		return "", err
	}
	var data struct{ Saved []struct{ Name string } }
	if err := json.Unmarshal(out, &data); err != nil {
		return "", err
	}
	if slices.ContainsFunc(data.Saved, func(x struct{ Name string }) bool { return x.Name == base }) {
		_, err = x86sim(ctx, "saved", "restore", base, name)
	} else {
		for _, step := range [][]string{{"device", "create", "--model", model, "--os", system, name}, {"start", name}, {"--phone", name, "wait", "home", "400"}, {"stop", name}, {"saved", "save", name, base}} {
			if _, err = x86sim(ctx, step...); err != nil {
				break
			}
		}
	}
	if err != nil {
		return "", errors.Join(err, remove(ctx, id))
	}
	return id, nil
}

var odd = regexp.MustCompile(`[^a-z0-9]+`)

func boot(ctx context.Context, id string) error {
	name := strings.TrimPrefix(id, "device-a64-")
	if _, err := find(ctx, id); err != nil {
		if _, err := x86sim(ctx, "start", name); err != nil {
			return err
		}
	}
	_, err := x86sim(ctx, "--phone", name, "wait", "home", "240")
	return err
}

func remove(ctx context.Context, id string) error {
	_, err := x86sim(ctx, "device", "delete", strings.TrimPrefix(id, "device-a64-"), "--stop")
	if err != nil { // it also says so when only an empty folder stays
		if there, e := exists(ctx); e == nil && !there[id] {
			return nil
		}
	}
	return err
}

func still(ctx context.Context, x device) ([]byte, error) {
	dir, err := os.MkdirTemp("", "lynk-still-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	at := filepath.Join(dir, "still.png")
	if _, err := x86sim(ctx, "--phone", x.Name, "screenshot", at, "--scale", "2"); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(at)
	if err != nil {
		return nil, err
	}
	picture, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err = jpeg.Encode(&out, picture, &jpeg.Options{Quality: 80})
	return out.Bytes(), err
}

// link lets a browser use one phone for some hours, in x86Sim's page. That page has no HTTPS of its own, and without it
// a browser shows no video, so it needs a site.
func link(ctx context.Context, f settings.Files, on string, x device) (string, error) {
	for _, s := range site.All(f) {
		if s.On == on && s.Kind == "proxy" && strings.HasSuffix(s.To, ":"+hub) && s.Stopped.IsZero() {
			out, err := x86sim(ctx, "serve", "link", "--phone", x.Name, "--control", "--ttl", "12h")
			if err != nil {
				return "", err
			}
			if query := regexp.MustCompile(`/(\?t=\S+)`).FindSubmatch(out); query != nil {
				return site.Address(f, s) + "/" + string(query[1]), nil
			}
			return "", errors.New("x86Sim gave no link. Is its page on? Look at lynk site logs " + s.Name)
		}
	}
	return "", node.Fix("site_missing", "the page of x86Sim on "+on+" has no address yet", "lynk site publish simulators "+hub+" --on "+on+" --keep -- "+serve, true)
}
