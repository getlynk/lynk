// Package site gives web apps an address: it finds out what a folder is, builds and runs it on a machine, and routes to it.
package site

import (
	"time"

	"github.com/getlynk/lynk/internal/settings"
)

// Site is sites/NAME.yaml.
type Site struct {
	SourceMachine string    `yaml:"source_machine,omitempty" json:"source_machine,omitempty"`
	SourceFolder  string    `yaml:"source_folder,omitempty" json:"source_folder,omitempty"`
	Include       []string  `yaml:"include,omitempty" json:"include,omitempty"`
	Name          string    `yaml:"-" json:"name"`
	On            string    `yaml:"on" json:"on"`
	Kind          string    `yaml:"kind" json:"kind"`                 // static, container, stack or proxy
	Port          int       `yaml:"port" json:"port"`                 // https://HOST:PORT; it stays the same for as long as the site exists
	To            string    `yaml:"to,omitempty" json:"to,omitempty"` // proxy: HOST:PORT
	Project       string    `yaml:"project,omitempty" json:"project,omitempty"`
	Dir           string    `yaml:"dir,omitempty" json:"dir,omitempty"` // in the project, or from the home folder
	Compose       string    `yaml:"compose,omitempty" json:"compose,omitempty"`
	Docker        string    `yaml:"dockerfile,omitempty" json:"dockerfile,omitempty"`
	Service       string    `yaml:"service,omitempty" json:"service,omitempty"`
	Inner         int       `yaml:"inner_port,omitempty" json:"inner_port,omitempty"`
	Health        string    `yaml:"health,omitempty" json:"health,omitempty"`
	Public        bool      `yaml:"public,omitempty" json:"public"`
	Host          string    `yaml:"host,omitempty" json:"host,omitempty"`  // public name if not NAME.<domain>
	Password      string    `yaml:"password,omitempty" json:"-"`           // bcrypt
	Until         time.Time `yaml:"until,omitempty" json:"until,omitzero"` // zero: it stays
	Stopped       time.Time `yaml:"stopped,omitempty" json:"stopped,omitzero"`
	Version       int       `yaml:"version" json:"version"` // the live one
	Data          []Folder  `yaml:"data,omitempty" json:"data,omitempty"`
	Wait          string    `yaml:"wait,omitempty" json:"wait,omitempty"`
	WaitFor       []string  `yaml:"wait_for,omitempty" json:"wait_for,omitempty"` // mounts that must be there before it starts
	Backup        *Backup   `yaml:"backup,omitempty" json:"backup,omitempty"`
	By            string    `yaml:"by,omitempty" json:"by,omitempty"`
	Repo          string    `yaml:"repo,omitempty" json:"repo,omitempty"`   // published from this Git repository, OWNER/NAME or an address
	Ref           string    `yaml:"ref,omitempty" json:"ref,omitempty"`     // its branch or tag. None: the default branch
	Salt          string    `yaml:"salt,omitempty" json:"-"`                // makes Key its own; a new one makes a new key
	Tools         []Tool    `yaml:"tools,omitempty" json:"tools,omitempty"` // lookups that agents may use
	Who           bool      `yaml:"who,omitempty" json:"who,omitempty"`     // tell the app whose device is asking. Private sites only

	BindSources map[string]string `yaml:"bind_sources,omitempty" json:"-"` // original Compose host path to current host path after moving
}

// Folder of the host that a container uses.
type Folder struct {
	Host   string `yaml:"host" json:"host"`
	Inside string `yaml:"inside" json:"inside"`
	Read   bool   `yaml:"read_only,omitempty" json:"read_only,omitempty"`
}

// Tool is a lookup that the app offers and the owner allowed, exactly as it was then. What the app says later counts only
// when it is still the same: a changed description could tell an agent something else.
type Tool struct {
	Name  string `yaml:"name" json:"name"`
	About string `yaml:"about" json:"about"`
	Input string `yaml:"input" json:"input"` // JSON Schema
}

type Backup struct {
	Exclude []string `yaml:"exclude,omitempty" json:"exclude,omitempty"`
	Dir     string   `yaml:"dir,omitempty" json:"dir,omitempty"`
	To      string   `yaml:"to" json:"to"`                             // machine
	When    string   `yaml:"when,omitempty" json:"when"`               // five fields
	Before  string   `yaml:"before,omitempty" json:"before,omitempty"` // a command in a service, such as a database dump: SERVICE: COMMAND
	Keep    int      `yaml:"keep,omitempty" json:"keep"`
}

// Told is the part "sites" of a look, by name, for the sites on that machine.
type Told map[string]State

type State struct {
	Keys         []KeyNeed   `json:"keys,omitempty"`
	Left         []DataMount `json:"left,omitempty"`
	Mounts       []DataMount `json:"mounts,omitempty"`
	DiskError    bool        `json:"disk_error,omitempty"`
	Progress     *Progress   `json:"progress,omitempty"`
	Before       []string    `json:"before,omitempty"` // what a restore replaced, until it is cleaned
	Undo         bool        `json:"undo,omitempty"`   // a restore was interrupted
	SideFailures int         `json:"side_failures,omitempty"`
	Retry        time.Time   `json:"retry,omitzero"`
	Attempts     int         `json:"attempts,omitempty"`
	Failures     int         `json:"failures,omitempty"`
	BackupFailed bool        `json:"backup_failed,omitempty"`
	NextBackup   time.Time   `json:"next_backup,omitzero"`
	Schedule     string      `json:"schedule,omitempty"`
	State        string      `json:"state"` // building, starting, live, unhealthy, waiting, stopped, failed
	Text         string      `json:"text,omitempty"`
	Steps        []Step      `json:"steps,omitempty"` // of the publish that runs or ran last
	Versions     []Version   `json:"versions"`
	Containers   []Container `json:"containers,omitempty"`
	Env          []string    `json:"env,omitempty"` // names only
	DataSize     int64       `json:"data_size"`
	Checked      time.Time   `json:"checked"`
	Took         int         `json:"took_ms"`
	Answer       int         `json:"answer,omitempty"` // the HTTP status of the last check
	LastBackup   time.Time   `json:"last_backup,omitzero"`
	Cert         time.Time   `json:"cert,omitzero"` // until when
}
type Step struct {
	Name  string    `json:"name"`
	State string    `json:"state"` // waiting, running, done, failed
	Start time.Time `json:"start,omitzero"`
	End   time.Time `json:"end,omitzero"`
	Text  string    `json:"text,omitempty"`
}
type Version struct {
	Repo   string    `json:"repo,omitempty"`
	Ref    string    `json:"ref,omitempty"`
	Dir    string    `json:"dir,omitempty"`
	Copy   string    `json:"copy,omitempty"`
	N      int       `json:"n"`
	At     time.Time `json:"at"`
	By     string    `json:"by"`
	Commit string    `json:"commit,omitempty"`
	Dirty  bool      `json:"dirty,omitempty"`
	Size   int64     `json:"size"`
	Note   string    `json:"note,omitempty"`
}
type Container struct {
	Service string   `json:"service"`
	Image   string   `json:"image"`
	State   string   `json:"state"`
	Health  string   `json:"health,omitempty"`
	Memory  int64    `json:"memory"`
	Ports   []string `json:"ports,omitempty"`
}

// Plan is what publish would do, and why. `lynk site publish --dry-run --json` prints it, and the page shows it before.
type Plan struct {
	Keys     []KeyNeed   `json:"keys,omitempty"`
	Site     Site        `json:"site"`
	Found    []string    `json:"found"` // what was detected in the folder, in plain words
	Machine  string      `json:"machine"`
	Why      string      `json:"why"`
	Address  string      `json:"address"`
	Who      string      `json:"who"`
	Route    []Hop       `json:"route"` // from the address to the program
	Upload   int64       `json:"upload"`
	Files    []Generated `json:"files"` // what LYNK writes: compose file, proxy settings
	Warnings []string    `json:"warnings"`
}
type Hop struct {
	What string `json:"what"` // address, gateway, machine, container
	Name string `json:"name"`
	Text string `json:"text,omitempty"`
}
type Generated struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

func Get(f settings.Files, name string) (s Site, err error) {
	err = f.Read("sites", name, &s)
	s.Name = name
	return
}
func All(f settings.Files) (out []Site) {
	for _, name := range f.Names("sites") {
		if s, err := Get(f, name); err == nil {
			out = append(out, s)
		}
	}
	return out
}
