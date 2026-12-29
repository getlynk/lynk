// Package runner lets the machines of the network do GitHub Actions jobs.
//
// The hub listens at GitHub for every runners/NAME.yaml. When a job waits it picks the machine with the most room, and that
// machine starts one runner for this one job: a fresh container, or a fresh folder on a Mac. Nothing stands by in between.
package runner

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/settings"
)

// Told is the part "runners" of a look.
type Told struct {
	Runs   []Run            `json:"runs"`             // on this machine
	States map[string]State `json:"states,omitempty"` // from the hub, for each runner
}

// Run is one runner that does one job.
type Run struct {
	ID      string    `json:"id"` // GitHub knows it by this name too
	Runner  string    `json:"runner"`
	Machine string    `json:"machine"`
	Since   time.Time `json:"since"`
	State   string    `json:"state"` // preparing, running or failed
	Problem string    `json:"problem,omitempty"`
	native  bool      // no container
	def     string    // what it was started from
}

// State is what the hub knows of a runner.
type State struct {
	Listening bool   `json:"listening"`
	Waiting   int    `json:"waiting"` // jobs without a machine
	Why       string `json:"why,omitempty"`
	Problem   string `json:"problem,omitempty"`
	Jobs      []Job  `json:"jobs"` // newest first, at most 30
}

type Job struct {
	Run      string    `json:"run"`
	Machine  string    `json:"machine,omitempty"`
	Repo     string    `json:"repo"`
	Name     string    `json:"name"`
	Workflow string    `json:"workflow"`
	Link     string    `json:"link"`
	Queued   time.Time `json:"queued,omitzero"`
	Start    time.Time `json:"start,omitzero"`
	End      time.Time `json:"end,omitzero"`
	Result   string    `json:"result,omitempty"` // succeeded, failed, canceled …
}

var (
	repoName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*(/[A-Za-z0-9._-]+)?$`)
	labelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	idName    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

func init() {
	settings.Check("runners", func(f settings.Files, name string) error {
		r, err := f.Runner(name)
		if err != nil {
			return err
		}
		return validate(r, f)
	})
}

func validate(r settings.Runner, f settings.Files) error {
	if err := settings.GoodName(r.Name); err != nil {
		return err
	}
	if !repoName.MatchString(r.Repo) {
		return errors.New("give the repository as OWNER/NAME, or only the name of an organisation")
	}
	if !labelName.MatchString(r.Label) {
		return errors.New("a label has letters, digits, dots, dashes and underscores, such as lynk")
	}
	for _, m := range r.On {
		if _, err := f.Machine(m); err != nil {
			return err
		}
	}
	if !slices.Contains([]string{"", "linux", "mac"}, r.System) {
		return errors.New("system can be linux or mac")
	}
	if !slices.Contains([]string{"", "amd64", "arm64"}, r.Arch) {
		return errors.New("arch can be amd64 or arm64")
	}
	if r.Most < 1 || r.Most > 100 {
		return errors.New("choose between 1 and 100 jobs at once")
	}
	if r.Cores < 0 || r.Memory < 0 {
		return errors.New("cores and memory can't be negative")
	}
	if r.System == "mac" && r.Public {
		return errors.New("a job on a Mac runs as you, with your files and keys. That is for private repositories only")
	}
	for _, other := range f.Runners() {
		if other.Name != r.Name && strings.EqualFold(other.Repo, r.Repo) && strings.EqualFold(other.Label, r.Label) {
			return fmt.Errorf("%s already takes the jobs of %s with the label %s", other.Name, r.Repo, r.Label)
		}
	}
	return nil
}

func gigabytes(n int) int64 { return int64(n) << 30 }
