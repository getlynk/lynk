package simulator

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/getlynk/lynk/internal/node"
)

// The server part of scrcpy, unchanged: https://github.com/Genymobile/scrcpy/releases/tag/v5.2 (scrcpy-server-v5.2),
// SHA-256 24c077cb675b72adfa759e9d46a561585201a999fba172e196de85c71aae7e56. It only talks to a client of its version.
//
//go:embed scrcpy-server
var scrcpyServer []byte

const (
	scrcpyVersion = "5.2"
	scrcpyAt      = "/data/local/tmp/lynk-scrcpy-" + scrcpyVersion + ".jar"
)

// androids are Google's emulators without a window. Each has a folder of LYNK's own, never one of Android Studio, and
// runs in a unit of its own, so it stays when LYNK is updated.
var androids = mac{find: findAndroid, create: createAndroid, boot: bootAndroid, remove: removeAndroid, exists: existingAndroids,
	systems: androidSystems, still: stillAndroid, stream: streamAndroid, adb: adbCommand}

const own = "lynk-android-" // at the start of the ID, which is also the name of the folder and the unit

var (
	changing sync.Mutex               // starts and removes one after the other
	booting  = make(chan struct{}, 1) // the next one sees how much memory this one took
)

// Models have the screens of real ones. The first is the usual one.
var models = []struct {
	name                   string
	width, height, density int
}{{"Pixel 10", 1080, 2424, 420}, {"Pixel Tablet", 2560, 1600, 320}}

// made is what LYNK keeps about one, next to its disk.
type made struct {
	Name string `json:"name"`
	Port int    `json:"port"` // adb and the emulator know it by that
}

func (m made) serial() string { return "emulator-" + strconv.Itoa(m.Port) }

func androidHome(path ...string) (string, error) {
	n, err := node.Open()
	if err != nil {
		return "", err
	}
	return n.State(append([]string{"android"}, path...)...), nil
}

func readAndroid(id string) (m made, err error) {
	at, err := androidHome(id+".avd", "lynk.json")
	if err != nil {
		return m, err
	}
	b, err := os.ReadFile(at)
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(b, &m)
}

func allAndroids() (map[string]made, error) {
	home, err := androidHome()
	if err != nil {
		return nil, err
	}
	folders, err := filepath.Glob(filepath.Join(home, own+"*.avd"))
	all := map[string]made{}
	for _, f := range folders {
		id := strings.TrimSuffix(filepath.Base(f), ".avd")
		all[id], _ = readAndroid(id) // half made or half deleted: it is there, without a name
	}
	return all, err
}

func existingAndroids(context.Context) (map[string]bool, error) {
	all, err := allAndroids()
	there := map[string]bool{}
	for id := range all {
		there[id] = true
	}
	return there, err
}

func sdk() string {
	home, _ := os.UserHomeDir()
	for _, dir := range []string{os.Getenv("ANDROID_HOME"), os.Getenv("ANDROID_SDK_ROOT"), filepath.Join(home, "Android/Sdk")} {
		if dir != "" {
			_, err := os.Stat(filepath.Join(dir, "emulator/emulator"))
			if _, e := os.Stat(filepath.Join(dir, "platform-tools/adb")); err == nil && e == nil {
				return dir
			}
		}
	}
	return ""
}

var image = regexp.MustCompile(`/android-(\d+)((?:\.\d+)?)/([^/]+)/x86_64/system\.img$`)

// images finds the installed systems and their folders. Android 17.2 is API level 37.2: 20 apart since Android 13.
func images() map[string]string {
	dir, all, best := sdk(), map[string]string{}, map[string]int{}
	if dir == "" {
		return all
	}
	files, _ := filepath.Glob(filepath.Join(dir, "system-images/android-*/*/x86_64/system.img"))
	kinds := []string{"google_apis", "google_apis_playstore", "default"} // the first has Google Play services and lets adb be root
	for _, f := range files {
		m := image.FindStringSubmatch(f)
		if m == nil {
			continue
		}
		level, _ := strconv.Atoi(m[1])
		if i := slices.Index(kinds, m[3]); level >= 33 && i >= 0 {
			v := fmt.Sprintf("%s %d%s", droid, level-20, strings.TrimSuffix(m[2], ".0"))
			if old, ok := best[v]; !ok || i < old {
				rel, _ := filepath.Rel(dir, filepath.Dir(f))
				all[v], best[v] = rel, i
			}
		}
	}
	return all
}

func androidSystems(context.Context) (map[string][]string, error) {
	if unix.Access("/dev/kvm", unix.R_OK|unix.W_OK) != nil {
		return nil, nil
	}
	var names []string
	for _, m := range models {
		names = append(names, m.name)
	}
	all := map[string][]string{}
	for v := range images() {
		all[v] = names
	}
	return all, nil
}

func adb(ctx context.Context, serial string, in io.Reader, args ...string) ([]byte, error) {
	ctx, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	cmd := exec.CommandContext(ctx, filepath.Join(sdk(), "platform-tools/adb"), append([]string{"-s", serial}, args...)...)
	cmd.Stdin = in
	cmd.WaitDelay = time.Second // a server that it starts keeps the output open
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrWaitDelay) { // that server. The command itself went well
		err = nil
	}
	var failed *exec.ExitError
	if errors.As(err, &failed) {
		err = fmt.Errorf("adb %s: %s", args[0], cmp.Or(strings.TrimSpace(string(failed.Stderr)), err.Error()))
	}
	return out, err
}

func adbCommand(id string) string {
	m, err := readAndroid(id)
	if err != nil {
		return ""
	}
	return filepath.Join(sdk(), "platform-tools/adb") + " -s " + m.serial()
}

func systemctl(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}

func on(ctx context.Context, id string) bool {
	state, _ := systemctl(ctx, "is-active", id)
	return state == "active"
}

func findAndroid(ctx context.Context, name string) (device, error) {
	all, err := allAndroids()
	if err != nil {
		return device{}, err
	}
	for id, m := range all {
		if (m.Name == name || id == name) && on(ctx, id) {
			return device{ID: id, Name: m.Name, Android: true}, nil
		}
	}
	return device{}, node.Fix("server_missing", fmt.Sprintf("no simulator called %s runs here", name), "lynk simulator list", false)
}

// free finds a port that no Android of LYNK has, also one that is off, and nobody else uses. Every adb looks at these
// 16. The usual first one is the last to go.
func free(all map[string]made) (int, error) {
	for port := 5584; port >= 5554; port -= 2 {
		if slices.ContainsFunc(slices.Collect(maps.Values(all)), func(m made) bool { return m.Port == port }) {
			continue
		}
		if a, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			b, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port+1))
			a.Close()
			if err == nil {
				b.Close()
				return port, nil
			}
		}
	}
	return 0, errors.New("16 Android emulators run here already, more than adb finds")
}

func createAndroid(_ context.Context, name, model, system string) (string, error) {
	changing.Lock()
	defer changing.Unlock()
	from := images()[system]
	i := slices.IndexFunc(models, func(m struct {
		name                   string
		width, height, density int
	}) bool {
		return m.name == model
	})
	if from == "" || i < 0 {
		return "", fmt.Errorf("there is no %s with %s here any more", model, system)
	}
	all, err := allAndroids()
	if err != nil {
		return "", err
	}
	port, err := free(all)
	if err != nil {
		return "", err
	}
	id := own + name + "-" + strings.ToLower(rand.Text()[:4])
	home, err := androidHome()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, id+".avd")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	turned := "portrait"
	if models[i].width > models[i].height {
		turned = "landscape"
	}
	config := fmt.Sprintf(`avd.ini.encoding=UTF-8
AvdId=%s
abi.type=x86_64
hw.cpu.arch=x86_64
hw.cpu.ncore=4
hw.ramSize=4096
hw.lcd.width=%d
hw.lcd.height=%d
hw.lcd.density=%d
hw.initialOrientation=%s
hw.keyboard=yes
hw.mainKeys=no
hw.gpu.enabled=yes
hw.audioInput=no
hw.audioOutput=no
hw.camera.back=none
hw.camera.front=none
image.sysdir.1=%s/
disk.dataPartition.size=8G
`, id, models[i].width, models[i].height, models[i].density, turned, from)
	err = errors.Join(
		node.WriteJSON(filepath.Join(dir, "lynk.json"), made{Name: name, Port: port}),
		os.WriteFile(filepath.Join(dir, "config.ini"), []byte(config), 0600),
		os.WriteFile(filepath.Join(home, id+".ini"), []byte("avd.ini.encoding=UTF-8\npath="+dir+"\n"), 0600))
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}
	return id, nil
}

// available is the memory that programs can still get.
func available() int64 {
	b, _ := os.ReadFile("/proc/meminfo")
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "MemAvailable:" {
			n, _ := strconv.ParseInt(f[1], 10, 64)
			return n << 10
		}
	}
	return 0
}

func startAndroid(ctx context.Context, id string) (made, error) {
	changing.Lock()
	defer changing.Unlock()
	m, err := readAndroid(id)
	if err != nil || on(ctx, id) {
		return m, err
	}
	// One that was off starts without the queue. Others get a little slack: the queue saw a moment ago that there is enough.
	if k := (Ask{System: droid}).kind(); available() < k.takes+k.spare-1<<30 {
		return m, errors.New("too little free memory to start Android. Try again when another simulator is gone")
	}
	home, err := androidHome()
	if err != nil {
		return m, err
	}
	dir := sdk()
	if dir == "" {
		return m, errors.New("the Android SDK is gone")
	}
	_, _ = adb(ctx, m.serial(), nil, "start-server")
	_, _ = systemctl(ctx, "reset-failed", id)
	// Other services of this person get the processor first. It draws without the graphics card, which works everywhere
	// and leaves that one to x86Sim.
	out, err := exec.CommandContext(ctx, "systemd-run", "--user", "--quiet", "--collect", "--unit", id,
		"-p", "MemoryMax=7G", "-p", "CPUWeight=20", "-p", "Nice=5", "-p", "TimeoutStopSec=10",
		"-E", "ANDROID_AVD_HOME="+home, "-E", "ANDROID_HOME="+dir, "--",
		filepath.Join(dir, "emulator/emulator"), "-avd", id, "-port", strconv.Itoa(m.Port),
		"-no-window", "-no-audio", "-no-boot-anim", "-no-snapshot", "-no-metrics", "-gpu", "swiftshader").CombinedOutput()
	if err != nil {
		err = fmt.Errorf("systemd did not start Android: %s", cmp.Or(strings.TrimSpace(string(out)), err.Error()))
	}
	return m, err
}

func bootAndroid(ctx context.Context, id string) error {
	ctx, stop := context.WithTimeout(ctx, 4*time.Minute)
	defer stop()
	if !on(ctx, id) {
		select {
		case booting <- struct{}{}:
			defer func() { <-booting }()
		case <-ctx.Done():
			return errors.New("another Android starts, and that takes too long")
		}
	}
	m, err := startAndroid(ctx, id)
	if err != nil {
		return err
	}
	for {
		// The name too: the port alone could be somebody else's emulator.
		out, _ := adb(ctx, m.serial(), nil, "shell", "getprop sys.boot_completed; getprop ro.boot.qemu.avd_name")
		if f := strings.Fields(string(out)); len(f) == 2 && f[0] == "1" && f[1] == id {
			break
		}
		if ctx.Err() == nil && !on(ctx, id) {
			log, _ := exec.CommandContext(context.WithoutCancel(ctx), "journalctl", "--user", "-u", id, "-o", "cat", "--no-pager", "-n", "200").Output()
			why := "it stopped"
			for line := range strings.Lines(string(log)) {
				if _, text, ok := strings.Cut(line, "ERROR"); ok {
					why = strings.Trim(text, " |\n")
				}
			}
			return errors.New("Android did not start: " + why)
		}
		select {
		case <-ctx.Done():
			return errors.New("Android did not start in time")
		case <-time.After(500 * time.Millisecond):
		}
	}
	if _, err := adb(ctx, m.serial(), nil, "shell", "test -s "+scrcpyAt); err == nil { // somebody may use it now
		return nil
	}
	_, err = adb(ctx, m.serial(), bytes.NewReader(scrcpyServer), "shell", "cat > "+scrcpyAt+".$$ && svc power stayon true && mv "+scrcpyAt+".$$ "+scrcpyAt)
	return err
}

func removeAndroid(ctx context.Context, id string) error {
	changing.Lock()
	defer changing.Unlock()
	if !strings.HasPrefix(id, own) || strings.ContainsAny(id, "/\\") {
		return errors.New(id + " is no Android of LYNK")
	}
	// Its folder goes only when it surely stopped, even if whoever asked is gone.
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	_, err := systemctl(ctx, "stop", id)
	if state, _ := systemctl(ctx, "is-active", id); state != "inactive" && state != "failed" && state != "unknown" {
		return fmt.Errorf("%s does not stop: %w", id, cmp.Or(err, errors.New("it is "+cmp.Or(state, "in an unknown state"))))
	}
	home, err := androidHome()
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(home, id+".ini")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.RemoveAll(filepath.Join(home, id+".avd"))
}

func stillAndroid(ctx context.Context, x device) ([]byte, error) {
	m, err := readAndroid(x.ID)
	if err != nil {
		return nil, err
	}
	b, err := adb(ctx, m.serial(), nil, "exec-out", "screencap", "-p")
	if err != nil {
		return nil, err
	}
	return asJPEG(b)
}

func asJPEG(b []byte) ([]byte, error) {
	picture, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err = jpeg.Encode(&out, picture, &jpeg.Options{Quality: 80})
	return out.Bytes(), err
}

func streamAndroid(ctx context.Context, id string) (*stream, error) {
	m, err := readAndroid(id)
	if err != nil {
		return nil, err
	}
	return newAndroid(func(ctx context.Context, q quality) (*talk, error) { return dialAndroid(ctx, m.serial(), q) }), nil
}

// dialAndroid starts scrcpy's server and connects to it, first for the pictures and then for the touches.
func dialAndroid(ctx context.Context, serial string, q quality) (*talk, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var random [4]byte
	_, _ = rand.Read(random[:])
	id := fmt.Sprintf("%08x", be.Uint32(random[:])>>1)
	out, err := adb(ctx, serial, nil, "forward", "tcp:0", "localabstract:scrcpy_"+id)
	if err != nil {
		return nil, err
	}
	port := strings.TrimSpace(string(out))
	// It stays turned as the page asks: else its sensor, which nobody moves, turns it back. A new one forgets that while it
	// sets itself up, so it is said here.
	server := exec.Command(filepath.Join(sdk(), "platform-tools/adb"), "-s", serial, "shell",
		`[ "$(cmd window user-rotation)" != free ] || cmd window user-rotation lock >&2;`,
		"CLASSPATH="+scrcpyAt, "app_process", "/", "com.genymobile.scrcpy.Server", scrcpyVersion, "scid="+id, "log_level=error",
		"tunnel_forward=true", "audio=false", "cleanup=false", "clipboard_autosync=false", "send_device_meta=false",
		fmt.Sprintf("max_size=%d", q.size), fmt.Sprintf("video_bit_rate=%d", q.bitrate))
	var conns []net.Conn
	var once sync.Once
	end := func() {
		once.Do(func() {
			for _, c := range conns {
				c.Close()
			}
			_ = server.Process.Kill()
			_ = server.Wait()
			_, _ = adb(context.Background(), serial, nil, "forward", "--remove", "tcp:"+port)
		})
	}
	if err := server.Start(); err != nil {
		_, _ = adb(context.Background(), serial, nil, "forward", "--remove", "tcp:"+port)
		return nil, err
	}
	for len(conns) == 0 {
		c, err := net.Dial("tcp", "127.0.0.1:"+port)
		if err == nil {
			// adb takes the connection even when nobody listens in Android yet. scrcpy says so with a byte.
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err = io.ReadFull(c, make([]byte, 1)); err == nil {
				_ = c.SetReadDeadline(time.Time{})
				conns = append(conns, c)
				break
			}
			c.Close()
		}
		select {
		case <-ctx.Done():
			end()
			return nil, errors.New("Android shows no picture")
		case <-time.After(50 * time.Millisecond):
		}
	}
	control, err := net.Dial("tcp", "127.0.0.1:"+port)
	if err != nil {
		end()
		return nil, err
	}
	conns = append(conns, control)
	go func() { _, _ = io.Copy(io.Discard, control) }()
	return &talk{conns[0], writer(func(p []byte) (int, error) {
		_ = control.SetWriteDeadline(time.Now().Add(2 * time.Second))
		n, err := control.Write(p)
		if err != nil { // half a touch may be on its way, so nothing can follow it
			end()
		}
		return n, err
	}), end}, nil
}

type writer func([]byte) (int, error)

func (w writer) Write(p []byte) (int, error) { return w(p) }

// both has the simulators of x86Sim and the Androids of a machine. The ID says which it is, or the system.
func both(ios, android mac) mac {
	of := func(id string) mac {
		if strings.HasPrefix(id, own) {
			return android
		}
		return ios
	}
	all := ios
	all.stream, all.adb = android.stream, func(id string) string {
		if m := of(id); m.adb != nil {
			return m.adb(id)
		}
		return ""
	}
	all.find = func(ctx context.Context, name string) (device, error) {
		x, err := android.find(ctx, name)
		if err != nil {
			if y, e := ios.find(ctx, name); e == nil {
				return y, nil
			}
		}
		return x, err
	}
	all.create = func(ctx context.Context, name, model, system string) (string, error) {
		if isAndroid(system) {
			return android.create(ctx, name, model, system)
		}
		return ios.create(ctx, name, model, system)
	}
	all.boot = func(ctx context.Context, id string) error { return of(id).boot(ctx, id) }
	all.remove = func(ctx context.Context, id string) error { return of(id).remove(ctx, id) }
	all.still = func(ctx context.Context, x device) ([]byte, error) { return of(x.ID).still(ctx, x) }
	all.exists = func(ctx context.Context) (map[string]bool, error) {
		all, err := android.exists(ctx)
		if err != nil {
			return nil, err
		}
		a, err := ios.exists(ctx) // without x86Sim an error, and still the Androids
		maps.Copy(all, a)
		return all, err
	}
	all.systems = func(ctx context.Context) (map[string][]string, error) {
		a, err := ios.systems(ctx)
		b, e := android.systems(ctx)
		together := map[string][]string{}
		maps.Copy(together, a)
		maps.Copy(together, b)
		if len(together) > 0 { // one that has a problem does not take the other away
			return together, nil
		}
		return nil, errors.Join(err, e)
	}
	return all
}
