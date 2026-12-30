// Package settings has what a person or agent decided about this network. It lives in a Git repository on the hub, and
// every machine keeps a copy. See docs/design.md.
package settings

// Network is network.yaml.
type Network struct {
	Term        uint64            `yaml:"term,omitempty" json:"term,omitempty"`
	Name        string            `yaml:"name" json:"name"`
	Hub         string            `yaml:"hub" json:"hub"`                             // the machine with the page, the artifacts and these files
	Backup      string            `yaml:"backup,omitempty" json:"backup,omitempty"`   // machine with the second copy
	Owner       string            `yaml:"owner,omitempty" json:"owner,omitempty"`     // Tailscale login
	Zone        string            `yaml:"zone,omitempty" json:"zone,omitempty"`       // time zone for people, such as America/New_York
	Domain      string            `yaml:"domain,omitempty" json:"domain,omitempty"`   // public sites are NAME.<domain>
	Gateway     string            `yaml:"gateway,omitempty" json:"gateway,omitempty"` // the machine that takes public traffic
	Route       string            `yaml:"route,omitempty" json:"route,omitempty"`     // port or tunnel
	Email       string            `yaml:"email,omitempty" json:"email,omitempty"`     // for the certificate authority
	Notify      Notify            `yaml:"notify,omitempty" json:"notify"`
	Agents      Agents            `yaml:"agents,omitempty" json:"agents"`
	Telemetry   *bool             `yaml:"telemetry,omitempty" json:"telemetry,omitempty"`
	TelemetryID string            `yaml:"telemetry_id,omitempty" json:"telemetry_id,omitempty"`
	Extensions  map[string]string `yaml:"extensions,omitempty" json:"extensions,omitempty"` // name: Git address
	Funnel      *Funnel           `yaml:"funnel,omitempty" json:"funnel,omitempty"`         // where hooks come in that are public without a domain
}

// Funnel is the public port of one machine at Tailscale. It stays the same as long as a hook uses it: senders know the address.
type Funnel struct {
	On   string `yaml:"on" json:"on"`
	Port int    `yaml:"port" json:"port"` // 443 or 10000
}

// Notify says how a message reaches a person. Every channel that is set gets it.
type Notify struct {
	T3      *bool  `yaml:"t3,omitempty" json:"t3,omitempty"`     // a short thread; on unless switched off
	Ntfy    string `yaml:"ntfy,omitempty" json:"ntfy,omitempty"` // topic address
	Webhook string `yaml:"webhook,omitempty" json:"webhook,omitempty"`
}

// Agents says who looks into failures, as PROVIDER/MODEL.
type Agents struct {
	Off      bool   `yaml:"off,omitempty" json:"off,omitempty"`
	Diagnose string `yaml:"diagnose,omitempty" json:"diagnose,omitempty"`
	Repair   string `yaml:"repair,omitempty" json:"repair,omitempty"`
	Notice   string `yaml:"notice,omitempty" json:"notice,omitempty"`
	WorkADay int    `yaml:"work_a_day,omitempty" json:"work_a_day,omitempty"` // how many agents lynk work may start in 24 hours, default 20
}

// Disk configures disk thresholds, warm-cache age and quiet windows for a machine.
type Disk struct {
	Auto     string   `yaml:"auto,omitempty" json:"auto,omitempty"`           // safe or off
	FloorGB  int      `yaml:"floor_gb,omitempty" json:"floor_gb,omitempty"`   // full below this (decimal GB)
	WarnGB   int      `yaml:"warn_gb,omitempty" json:"warn_gb,omitempty"`     // tight below this (decimal GB)
	WarmDays int      `yaml:"warm_days,omitempty" json:"warm_days,omitempty"` // 1-90
	Freeze   []string `yaml:"freeze,omitempty" json:"freeze,omitempty"`       // HH:MM-HH:MM TZ windows
	Mounts   []string `yaml:"mounts,omitempty" json:"mounts,omitempty"`       // extra mounts to watch
}

// Machine is machines/NAME.yaml.
type Machine struct {
	Name      string            `yaml:"-" json:"name"`
	Address   string            `yaml:"address" json:"address"` // in the tailnet
	TailID    string            `yaml:"tail_id,omitempty" json:"tail_id,omitempty"`
	Host      string            `yaml:"host" json:"host"`               // its full tailnet name
	T3        string            `yaml:"t3,omitempty" json:"t3"`         // environment id
	Person    string            `yaml:"person,omitempty" json:"person"` // whose it is
	AlwaysOn  bool              `yaml:"always_on" json:"always_on"`
	About     string            `yaml:"about,omitempty" json:"about"` // a note that agents get
	Groups    map[string]string `yaml:"groups,omitempty" json:"groups"`
	Watch     map[string]Watch  `yaml:"watch,omitempty" json:"watch,omitempty"`
	Checks    map[string]int    `yaml:"checks,omitempty" json:"checks,omitempty"` // a mark must be younger than so many hours
	Labels    map[string]string `yaml:"labels,omitempty" json:"labels,omitempty"` // name of a process group: pattern
	Disk      *Disk             `yaml:"disk,omitempty" json:"disk,omitempty"`
	AllImages bool              `yaml:"all_images,omitempty" json:"all_images,omitempty"`
	Keep      []string          `yaml:"keep,omitempty" json:"keep,omitempty"`     // what cleaning up leaves alone, such as images
	Docker    string            `yaml:"docker,omitempty" json:"docker,omitempty"` // DOCKER_HOST for sites, if not the user's own
}

// Watch is a group of services that LYNK looks after without having made them.
type Watch struct {
	Services  []string `yaml:"services" json:"services"`                       // patterns of systemd units or launchd labels
	Project   string   `yaml:"project,omitempty" json:"project,omitempty"`     // where an agent can repair them
	Report    string   `yaml:"report,omitempty" json:"report,omitempty"`       // a command in that project that says what else is wrong
	Protected bool     `yaml:"protected,omitempty" json:"protected,omitempty"` // `lynk server` leaves them alone
}

// Cron is crons/NAME.yaml.
type Cron struct {
	Name    string `yaml:"-" json:"name"`
	On      string `yaml:"on" json:"on"`
	When    string `yaml:"when" json:"when"` // five fields, as in crontab
	Zone    string `yaml:"zone,omitempty" json:"zone"`
	Project string `yaml:"project,omitempty" json:"project,omitempty"`
	Dir     string `yaml:"dir,omitempty" json:"dir"` // in the project, or from the home folder
	Command string `yaml:"command" json:"command"`
	Timeout string `yaml:"timeout,omitempty" json:"timeout"`
	OnFail  string `yaml:"on_fail,omitempty" json:"on_fail"`         // tell, fix or nothing
	Missed  string `yaml:"missed,omitempty" json:"missed,omitempty"` // run (once, when the machine is back) or skip
	Paused  bool   `yaml:"paused,omitempty" json:"paused"`
	Readme  string `yaml:"-" json:"readme"` // crons/NAME.md
}

// Runner is runners/NAME.yaml: GitHub jobs that run on machines of the network. runners/NAME.Dockerfile is its own image, if it has one.
type Runner struct {
	Name     string   `yaml:"-" json:"name"`
	Repo     string   `yaml:"repo" json:"repo"`                         // owner/name, or an organisation
	Label    string   `yaml:"label" json:"label"`                       // what a workflow writes after runs-on
	On       []string `yaml:"on,omitempty" json:"on,omitempty"`         // only these machines. None: any that has room
	System   string   `yaml:"system,omitempty" json:"system,omitempty"` // linux, in a container, or mac, right on a Mac
	Arch     string   `yaml:"arch,omitempty" json:"arch,omitempty"`     // amd64 or arm64. None: either
	Most     int      `yaml:"most" json:"most"`                         // jobs at once, in the whole network
	Cores    int      `yaml:"cores,omitempty" json:"cores,omitempty"`   // for one job
	Memory   int      `yaml:"memory,omitempty" json:"memory,omitempty"` // for one job, in GB
	NoDocker bool     `yaml:"no_docker,omitempty" json:"no_docker"`     // jobs get no Docker of their own
	Public   bool     `yaml:"public,omitempty" json:"public"`           // the person allowed a public repository
	Paused   bool     `yaml:"paused,omitempty" json:"paused"`
}

// Hook is hooks/NAME.yaml: a command that runs when something arrives. Its secret is in the vault, see project.Secret.
type Hook struct {
	Name    string   `yaml:"-" json:"name"`
	ID      string   `yaml:"id" json:"id"` // never changes. A new hook with an old name has nothing of the old one
	On      string   `yaml:"on" json:"on"`
	Project string   `yaml:"project,omitempty" json:"project,omitempty"`
	Dir     string   `yaml:"dir,omitempty" json:"dir"` // in the project, or from the home folder
	Command string   `yaml:"command" json:"command"`
	Timeout string   `yaml:"timeout,omitempty" json:"timeout"`
	OnFail  string   `yaml:"on_fail,omitempty" json:"on_fail"`     // tell or nothing
	Verify  string   `yaml:"verify" json:"verify"`                 // standard, github or url
	Only    []string `yaml:"only,omitempty" json:"only,omitempty"` // FIELD=VALUE, all must match
	Queue   string   `yaml:"queue,omitempty" json:"queue"`         // all or latest
	Via     string   `yaml:"via,omitempty" json:"via,omitempty"`   // domain or funnel. Empty: only the tailnet
	Paused  bool     `yaml:"paused,omitempty" json:"paused"`
	Readme  string   `yaml:"-" json:"readme"` // hooks/NAME.md
}

// Task is tasks/NAME.yaml: something an app, a cron or a script may ask an agent for, by name. The owner writes the
// instructions once, in tasks/NAME.md. Who asks sends only the details, and gets a checked answer back.
type Task struct {
	Name    string   `yaml:"-" json:"name"`
	Kind    string   `yaml:"kind" json:"kind"`                           // text: locked, it can only write an answer. agent: a full agent in a project
	Project string   `yaml:"project,omitempty" json:"project,omitempty"` // agent only
	Model   string   `yaml:"model,omitempty" json:"model,omitempty"`     // PROVIDER/MODEL
	Shape   string   `yaml:"shape,omitempty" json:"shape,omitempty"`     // JSON Schema of the answer. None: {"text": "..."}
	Timeout string   `yaml:"timeout,omitempty" json:"timeout,omitempty"` // after it the answer is no longer waited for
	Sites   []string `yaml:"sites,omitempty" json:"sites,omitempty"`     // sites that may ask by themselves
	ADay    int      `yaml:"a_day,omitempty" json:"a_day,omitempty"`     // answers in 24 hours, default 50
	Paused  bool     `yaml:"paused,omitempty" json:"paused"`
	Prompt  string   `yaml:"-" json:"prompt"` // tasks/NAME.md
}

// PostHog is posthog/NAME.yaml: a project at PostHog. Its key is in the vault.
type PostHog struct {
	Name    string `yaml:"-" json:"name"`
	Project int    `yaml:"project" json:"project"` // its number there
	Host    string `yaml:"host" json:"host"`       // https://us.posthog.com, https://eu.posthog.com or one's own
}

// Groups of machines, in the order people see them.
var Groups = []string{"sites", "crons", "databases", "runners", "heavy", "ios", "android", "backup"}
