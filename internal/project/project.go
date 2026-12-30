// Package project is about repositories: the same on every machine, with their keys, databases and dev servers.
package project

import (
	"time"

	"github.com/getlynk/lynk/internal/settings"
)

// Project is projects/NAME.yaml.
type Project struct {
	Live     bool           `yaml:"live,omitempty" json:"live,omitempty"`
	Pull     *bool          `yaml:"pull,omitempty" json:"pull,omitempty"`
	Services []Service      `yaml:"services,omitempty" json:"services,omitempty"`
	Ports    map[int]string `yaml:"ports,omitempty" json:"ports,omitempty"`
	Name     string         `yaml:"-" json:"name"`
	Repo     string         `yaml:"repo" json:"repo"`                       // Git address, or OWNER/NAME on GitHub
	Dir      string         `yaml:"dir,omitempty" json:"dir"`               // from the home folder; default code/NAME
	Setup    []string       `yaml:"setup,omitempty" json:"setup,omitempty"` // instead of what is detected from lock files
	Apps     map[string]App `yaml:"apps,omitempty" json:"apps,omitempty"`
	Database *Database      `yaml:"database,omitempty" json:"database,omitempty"`
	Env      []string       `yaml:"env,omitempty" json:"env,omitempty"` // files that are shared; default .env and .env.local, wherever they are
	Only     []string       `yaml:"only,omitempty" json:"only,omitempty"`
	Off      []string       `yaml:"not_on,omitempty" json:"not_on,omitempty"`
}

type Service struct {
	Name  string `yaml:"name" json:"name"`
	Port  int    `yaml:"port,omitempty" json:"port,omitempty"`
	Env   string `yaml:"env,omitempty" json:"env,omitempty"`
	Check string `yaml:"check,omitempty" json:"check,omitempty"`
	Start string `yaml:"start,omitempty" json:"start,omitempty"`
}

// App can run in a simulator.
type App struct {
	Dir    string `yaml:"dir,omitempty" json:"dir,omitempty"`
	ID     string `yaml:"id" json:"id"`
	Scheme string `yaml:"scheme,omitempty" json:"scheme,omitempty"`
	Build  string `yaml:"build,omitempty" json:"build,omitempty"`
}

// Database that worktrees get copies of.
type Database struct {
	Dump        string            `yaml:"dump,omitempty" json:"dump,omitempty"`
	Clean       string            `yaml:"clean,omitempty" json:"clean,omitempty"`
	File        string            `yaml:"file,omitempty" json:"file,omitempty"`
	Key         string            `yaml:"key" json:"key"` // name of the env key with the local address
	AllowRemote []string          `yaml:"allow_remote,omitempty" json:"allow_remote,omitempty"`
	Source      string            `yaml:"source,omitempty" json:"source,omitempty"` // name of the env key with production's address, only read from
	Image       string            `yaml:"image,omitempty" json:"image,omitempty"`   // default the matching postgres
	Also        map[string]string `yaml:"also,omitempty" json:"also,omitempty"`     // other keys that follow the database
	Migrate     string            `yaml:"migrate,omitempty" json:"migrate,omitempty"`
	Compose     string            `yaml:"compose,omitempty" json:"compose,omitempty"` // what runs next to it, such as a sync service
	Without     []string          `yaml:"without,omitempty" json:"without,omitempty"` // tables whose rows stay out
}

func Get(f settings.Files, name string) (p Project, err error) {
	err = f.Read("projects", name, &p)
	p.Name = name
	return
}

// Parts of a look: "projects", "servers", "env" and "databases".
type (
	Projects map[string]Checkout
	Servers  struct {
		Running []Server `json:"running"`
		Stopped []Server `json:"stopped"`
	}
	Env       map[string]EnvState // by project
	Databases map[string][]Copy   // by project
)

type Checkout struct {
	Dir       string    `json:"dir"`
	Branch    string    `json:"branch"`
	Behind    int       `json:"behind"`
	Ahead     int       `json:"ahead"`   // commits that are not pushed, all branches
	Changed   int       `json:"changed"` // files
	Worktrees int       `json:"worktrees"`
	Problem   string    `json:"problem,omitempty"`
	Fetched   time.Time `json:"fetched"`
}

type Server struct {
	Name    string    `json:"name"`
	Kind    string    `json:"kind"` // dev, service, container, simulator
	Project string    `json:"project,omitempty"`
	Dir     string    `json:"dir,omitempty"`
	Command string    `json:"command"` // without values that look like keys
	Ports   []int     `json:"ports"`
	Memory  int64     `json:"memory"`
	Since   time.Time `json:"since"`
	Can     []string  `json:"can"` // stop, start, move, logs, open, rm
	Note    string    `json:"note,omitempty"`
}

type EnvState struct {
	Shared  int      `json:"shared"`
	Missing []string `json:"missing"` // names
	Differs []string `json:"differs"`
	Waiting []string `json:"waiting"` // comes when nothing runs in the project
}

type Copy struct {
	Dir  string `json:"dir,omitempty"` // worktree relative to this machine's home
	Main bool   `json:"main,omitempty"`

	Name  string    `json:"name"`
	For   string    `json:"for,omitempty"` // worktree
	Size  int64     `json:"size"`
	Until time.Time `json:"until,omitzero"`
	From  time.Time `json:"from"` // age of the data
}
