package settings

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Files is everything, by path. Its methods read it as what it means. A value is never changed; Edit makes a new one.
type Files struct {
	Rev  string            `json:"rev"`
	Data map[string]string `json:"data"`

	strict bool // while a change is checked
}

// Change replaces files. An empty string removes one.
type Change struct {
	Base  string            `json:"base"` // the revision it was made from
	Files map[string]string `json:"files"`
	By    string            `json:"by"` // person, agent or machine
	Why   string            `json:"why"`
}

// Conflict: someone changed the same files since Base.
type Conflict struct {
	Paths []string
	Diff  string
}

func (c *Conflict) Error() string {
	return "someone changed " + strings.Join(c.Paths, ", ") + " in the meantime. Look at it again, then repeat your change\n" + c.Diff
}

var ErrNone = errors.New("there is none of that name")
var name = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// GoodName says whether this can name a machine, cron, site or project.
func GoodName(s string) error {
	if !name.MatchString(s) {
		return fmt.Errorf("%q can't be a name. Use a short one with lower-case letters, digits and dashes", s)
	}
	return nil
}

// Decode reads one file strictly, so that a misspelled field is an error and not ignored.
func Decode(text string, into any) error {
	d := yaml.NewDecoder(strings.NewReader(text))
	d.KnownFields(true)
	return d.Decode(into)
}

// read is Decode for settings that are in use: they may come from a newer LYNK, and what this one doesn't know is no reason to
// stop. A change is checked strictly; see Valid.
func (f Files) read(text string, into any) error {
	if f.strict {
		return Decode(text, into)
	}
	return yaml.Unmarshal([]byte(text), into)
}

// Newer names what a file has that this LYNK does not know: saving it from here would drop that.
func (f Files) Newer(p string) string {
	if _, ok := f.Data[p]; !ok || path.Ext(p) != ".yaml" {
		return ""
	}
	if p != "network.yaml" { // only what is wrong with this one
		f = Files{Data: maps.Clone(f.Data)}
		f.Data["network.yaml"] = Encode(f.Network())
	}
	if err := f.Valid([]string{p}); err != nil {
		if _, field, ok := strings.Cut(err.Error(), "field "); ok && strings.Contains(field, " not found in type") {
			name, _, _ := strings.Cut(field, " ")
			return name
		}
	}
	return ""
}

func Encode(v any) string {
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(v); err != nil {
		panic(err) // only our own types come here
	}
	return b.String()
}

func (f Files) Network() (n Network) {
	_ = f.read(f.Data["network.yaml"], &n)
	return n
}

// Names of what is in a folder, such as "crons".
func (f Files) Names(folder string) []string {
	var out []string
	for p := range maps.Keys(f.Data) {
		if path.Dir(p) == folder && path.Ext(p) == ".yaml" {
			out = append(out, strings.TrimSuffix(path.Base(p), ".yaml"))
		}
	}
	slices.Sort(out)
	return out
}

// Read one file of a folder into its type.
func (f Files) Read(folder, name string, into any) error {
	text, ok := f.Data[folder+"/"+name+".yaml"]
	if !ok {
		return fmt.Errorf("%s/%s: %w", folder, name, ErrNone)
	}
	if err := f.read(text, into); err != nil {
		return fmt.Errorf("%s/%s.yaml: %w", folder, name, err)
	}
	return nil
}

func (f Files) Machine(name string) (m Machine, err error) {
	err = f.Read("machines", name, &m)
	m.Name = name
	return m, err
}

func (f Files) Machines() []Machine {
	var out []Machine
	for _, n := range f.Names("machines") {
		if m, err := f.Machine(n); err == nil {
			out = append(out, m)
		}
	}
	return out
}

func (f Files) Cron(name string) (c Cron, err error) {
	err = f.Read("crons", name, &c)
	c.Name, c.Readme = name, f.Data["crons/"+name+".md"]
	return c, err
}

func (f Files) Crons() []Cron {
	var out []Cron
	for _, n := range f.Names("crons") {
		if c, err := f.Cron(n); err == nil {
			out = append(out, c)
		}
	}
	return out
}

func (f Files) Runner(name string) (r Runner, err error) {
	err = f.Read("runners", name, &r)
	r.Name = name
	return r, err
}

func (f Files) Runners() []Runner {
	var out []Runner
	for _, n := range f.Names("runners") {
		if r, err := f.Runner(n); err == nil {
			out = append(out, r)
		}
	}
	return out
}

func (f Files) Hook(name string) (h Hook, err error) {
	err = f.Read("hooks", name, &h)
	h.Name, h.Readme = name, f.Data["hooks/"+name+".md"]
	return h, err
}

func (f Files) Hooks() []Hook {
	var out []Hook
	for _, n := range f.Names("hooks") {
		if h, err := f.Hook(n); err == nil {
			out = append(out, h)
		}
	}
	return out
}

func (f Files) Task(name string) (t Task, err error) {
	err = f.Read("tasks", name, &t)
	t.Name, t.Prompt = name, f.Data["tasks/"+name+".md"]
	return
}

func (f Files) Tasks() []Task {
	var out []Task
	for _, n := range f.Names("tasks") {
		if t, err := f.Task(n); err == nil {
			out = append(out, t)
		}
	}
	return out
}

func (f Files) PostHog(name string) (p PostHog, err error) {
	err = f.Read("posthog", name, &p)
	p.Name = name
	return p, err
}

// RunsJobs says whether GitHub jobs may come to a machine: code that nobody here has looked at.
func (f Files) RunsJobs(m Machine) bool {
	for _, r := range f.Runners() {
		set := m.Groups["runners"]
		if (len(r.On) == 0 || slices.Contains(r.On, m.Name)) && (set == "allow" || set == "prefer" || set != "deny" && m.AlwaysOn) {
			return true
		}
	}
	return false
}

// checks are what modules say about the files of their folder, before anything is saved.
var checks = map[string]func(Files, string) error{}

// Check registers the check for a folder. It gets all files and the name of the one that changed.
func Check(folder string, f func(all Files, name string) error) { checks[folder] = f }

// Valid checks files that are about to be saved.
func (f Files) Valid(changed []string) error {
	f.strict = true
	var n Network
	if err := Decode(f.Data["network.yaml"], &n); err != nil {
		return fmt.Errorf("network.yaml: %w", err)
	}
	if _, err := f.Machine(n.Hub); err != nil {
		return fmt.Errorf("the hub %q is not among the machines", n.Hub)
	}
	for _, p := range changed {
		if p != path.Clean(p) || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") || strings.HasPrefix(p, ".git") {
			return fmt.Errorf("%q is no place for settings", p)
		}
		folder, base := path.Split(p)
		folder = strings.TrimSuffix(folder, "/")
		ext := path.Ext(base)
		if _, there := f.Data[p]; !there || ext != ".yaml" && ext != ".md" {
			continue
		}
		own := strings.TrimSuffix(base, ext)
		if check := checks[folder]; check != nil {
			if err := GoodName(own); err != nil {
				return err
			}
			if err := check(f, own); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
		}
	}
	return nil
}

func init() {
	Check("machines", func(f Files, name string) error {
		m, err := f.Machine(name)
		if err != nil {
			return err
		}
		if d := m.Disk; d != nil {
			if d.Auto != "" && d.Auto != "safe" && d.Auto != "off" {
				return errors.New("disk auto must be safe or off")
			}
			if d.FloorGB < 0 || d.WarnGB < 0 || d.FloorGB > 1_000_000 || d.WarnGB > 1_000_000 {
				return errors.New("disk floor_gb and warn_gb must be between 0 and 1000000")
			}
			if d.WarnGB > 0 && d.WarnGB <= d.FloorGB {
				return errors.New("disk warn_gb must exceed floor_gb")
			}
			if d.WarmDays < 0 || d.WarmDays > 90 {
				return errors.New("disk warm_days must be between 0 and 90")
			}
			for _, spec := range d.Freeze {
				if _, _, _, err := ParseFreeze(spec); err != nil {
					return err
				}
			}
			for _, p := range d.Mounts {
				if !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/" {
					return errors.New("disk mounts must be clean absolute paths below /")
				}
			}
		}
		for g, v := range m.Groups {
			if !slices.Contains(Groups, g) {
				return fmt.Errorf("there is no group %q. There are: %s", g, strings.Join(Groups, ", "))
			}
			if !slices.Contains([]string{"auto", "allow", "prefer", "deny"}, v) {
				return fmt.Errorf("%s can be auto, allow, prefer or deny, not %q", g, v)
			}
		}
		return nil
	})
}

// ParseFreeze reads HH:MM-HH:MM TZ. An earlier end means the next day.
func ParseFreeze(spec string) (startMin, endMin int, loc *time.Location, err error) {
	fields := strings.Fields(spec)
	invalid := errors.New("disk freeze needs HH:MM-HH:MM TZ with different start and end times")
	if len(fields) != 2 || len(fields[0]) != 11 || fields[0][5] != '-' {
		return 0, 0, nil, invalid
	}
	start, e1 := time.Parse("15:04", fields[0][:5])
	end, e2 := time.Parse("15:04", fields[0][6:])
	if e1 != nil || e2 != nil || start.Equal(end) {
		return 0, 0, nil, invalid
	}
	loc = time.Local
	if fields[1] != "local" {
		loc, err = time.LoadLocation(fields[1])
		if err != nil {
			return 0, 0, nil, fmt.Errorf("disk freeze: %w", err)
		}
	}
	return start.Hour()*60 + start.Minute(), end.Hour()*60 + end.Minute(), loc, nil
}
