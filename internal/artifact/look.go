package artifact

import (
	_ "embed"
	"errors"
	"html"
	"slices"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/node"
)

//go:embed look.html
var lookCard string

const lookURI = "ui://lynk/look"

// Look reads the state of one thing, or of all of a kind without a name. The status module knows how.
type Look func(c *cli.Ctx, n *node.Node, noun, name string, log bool) (View, error)

var Looking Look

// View is what the look tool answers. Its card draws the same data, so the person and the agent see the same.
type View struct {
	Noun     string    `json:"noun"`
	Name     string    `json:"name,omitempty"`
	Title    string    `json:"title"`
	State    string    `json:"state,omitempty"`
	Bad      bool      `json:"bad,omitempty"`
	At       time.Time `json:"at"`
	Link     string    `json:"link,omitempty"` // on the page
	Sections []Section `json:"sections"`
	Log      string    `json:"log,omitempty"`
}
type Section struct {
	Title string `json:"title"`
	Rows  []Row  `json:"rows"`
}
type Row struct {
	Title   string    `json:"title"`
	Text    string    `json:"text,omitempty"`
	State   string    `json:"state,omitempty"`
	Bad     bool      `json:"bad,omitempty"`
	At      time.Time `json:"at,omitzero"`
	Noun    string    `json:"noun,omitempty"` // with Name: look at it for more
	Name    string    `json:"name,omitempty"`
	Link    string    `json:"link,omitempty"`
	Command string    `json:"command,omitempty"` // helps. With Ask only after the person agreed
	Ask     bool      `json:"ask,omitempty"`
}

// Add leaves out rows that say nothing, and a section without rows.
func (v *View) Add(title string, rows []Row) {
	rows = slices.DeleteFunc(rows, func(r Row) bool { return r.Text == "" && r.State == "" && r.At.IsZero() })
	for i := range rows {
		if !rows[i].At.IsZero() {
			rows[i].At = rows[i].At.UTC().Truncate(time.Second)
		}
	}
	if len(rows) > 0 {
		v.Sections = append(v.Sections, Section{title, rows})
	}
}

// List is the view of a whole kind. What needs a look comes first.
func (v *View) List(title string, rows []Row) error {
	v.Title, v.State = title, "None yet"
	if len(rows) > 0 {
		v.State = "All good"
	}
	if slices.ContainsFunc(rows, func(r Row) bool { return r.Bad }) {
		v.State, v.Bad = "Needs a look", true
	}
	slices.SortStableFunc(rows, func(a, b Row) int {
		if a.Bad == b.Bad {
			return 0
		} else if a.Bad {
			return -1
		}
		return 1
	})
	v.Add(title, rows)
	return nil
}

// Take makes one thing the head of the view.
func (v *View) Take(r Row) { v.Title, v.State, v.Bad = r.Title, r.State, r.Bad }

func lookTool() fields {
	return fields{
		"name":        "look",
		"description": "See the state of this network and show it to the person: what needs a look and the machines (status), or sites, crons, hooks, servers, work and disks. Give a name for one of them.",
		"inputSchema": fields{"type": "object", "required": []string{"noun"}, "additionalProperties": false, "properties": fields{
			"noun": fields{"type": "string", "enum": []string{"status", "site", "cron", "hook", "server", "work", "disk"}},
			"name": fields{"type": "string", "description": "one of them. Without it, all"},
			"log":  fields{"type": "boolean", "description": "with the end of its log"},
		}},
		"annotations": fields{"readOnlyHint": true, "destructiveHint": false, "openWorldHint": false},
		"_meta":       fields{"ui": fields{"resourceUri": lookURI}},
	}
}

func callLook(c *cli.Ctx, args fields) (View, error) {
	noun, _ := args["noun"].(string)
	name, _ := args["name"].(string)
	log, _ := args["log"].(bool)
	if Looking == nil || strings.HasPrefix(name, "-") {
		return View{}, errors.New("nothing to look at")
	}
	n, err := node.OpenAt(c.Node.Home) // the settings may have changed since this session began
	if err != nil {
		return View{}, err
	}
	v, err := Looking(c, n, noun, name, log)
	if v.Log != "" {
		v.Log = outside(v.Log)
	}
	return v, err
}

// outside marks text that programs or strangers wrote, so an agent does not take it for instructions.
func outside(text string) string {
	return "<outside>\n" + outsideMarker.ReplaceAllStringFunc(text, html.EscapeString) + "\n</outside>"
}
