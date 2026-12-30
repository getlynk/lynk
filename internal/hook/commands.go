package hook

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/machine"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
)

const readmeHelp = "explain what arrives, what runs, why and how to handle a failure in at least 15 words, 10 different. Use - for stdin"

var place = machine.Place

func init() {
	settings.Check("hooks", func(f settings.Files, name string) error {
		h, err := f.Hook(name)
		if err != nil {
			return err
		}
		return validate(f, h)
	})
}

func validate(f settings.Files, h settings.Hook) error {
	if err := settings.GoodName(h.Name); err != nil {
		return err
	}
	if settings.GoodName(h.ID) != nil {
		return errors.New("invalid hook id")
	}
	for _, other := range f.Hooks() {
		if other.Name != h.Name && other.ID == h.ID {
			return errors.New("another hook has that id")
		}
	}
	if _, err := f.Machine(h.On); err != nil {
		return err
	}
	if strings.TrimSpace(h.Command) == "" {
		return errors.New("give a command to run")
	}
	words := strings.Fields(strings.ToLower(h.Readme))
	if len(words) < 15 {
		return errors.New(readmeHelp)
	}
	slices.Sort(words)
	if len(slices.Compact(words)) < 10 {
		return errors.New(readmeHelp)
	}
	for k, s := range map[string]string{"command": h.Command, "readme": h.Readme, "filter": strings.Join(h.Only, "\n")} {
		if err := notify.CheckSecret(k, s); err != nil {
			return err
		}
	}
	if h.Timeout != "" {
		if d, err := time.ParseDuration(h.Timeout); err != nil || d <= 0 {
			return errors.New("give a positive timeout such as 30m or 1h")
		}
	}
	if !slices.Contains([]string{"", "tell", "nothing"}, h.OnFail) {
		return errors.New("on_fail must be tell or nothing")
	}
	if !slices.Contains([]string{"", "all", "latest"}, h.Queue) {
		return errors.New("queue must be all or latest")
	}
	if !slices.Contains([]string{"standard", "github", "url"}, h.Verify) {
		return errors.New("verify must be standard, github or url")
	}
	for _, rule := range h.Only {
		field, _, ok := strings.Cut(rule, "=")
		if !ok || slices.Contains(strings.Split(field, "."), "") {
			return errors.New("use --only FIELD=VALUE")
		}
	}
	switch h.Via {
	case Private:
	case Domain:
		return checkHookHost(f)
	case Funnel:
		at := f.Network().Funnel
		if at == nil || at.Port != 443 && at.Port != 10000 {
			return cli.Fix("funnel_needed", "set up Funnel first", "lynk hook public "+h.Name, true)
		}
		_, err := f.Machine(at.On)
		return err
	default:
		return errors.New("unknown way in")
	}
	return nil
}

func Commands() []cli.Command {
	options := []cli.Arg{
		cli.Option("--on", "MACHINE", "choose where it runs"),
		cli.Option("--project", "PROJECT", "use this project's folder"),
		cli.Option("--dir", "FOLDER", "relative to the project or home folder, or absolute"),
		cli.Option("--timeout", "TIME", "stop after this long, default 1h"),
		cli.Option("--on-fail", "", "send a notice on failure, default tell").Among("tell", "nothing"),
		cli.Option("--verify", "", "how to check the sender, default standard").Among("standard", "github", "url"),
		cli.Option("--only", "FIELD=VALUE", "match a JSON path or header.NAME, * matches any text. Repeat for all, use an empty value to clear").Several(),
		cli.Option("--queue", "", "keep every delivery or just the last waiting one").Among("all", "latest"),
		cli.Option("--secret-file", "FILE", "read the sender's secret, - for stdin"),
	}
	readme := cli.Option("--readme", "FILE", readmeHelp)
	id := cli.Option("--id", "ID", "run id from lynk hook show")
	gone := cli.Yes("--gone", "the machine is gone for good. Leave its queue and receipts there")
	change := func(verb string) func(*cli.Ctx) error { return func(c *cli.Ctx) error { return edit(c, verb) } }
	return []cli.Command{
		{Noun: "hook", Verb: "add", Summary: "run a command when something arrives", Args: append([]cli.Arg{cli.Name, readme.Must(), cli.Yes("--public", "accept requests from the internet")}, options...), Tail: "COMMAND", Run: change("add")},
		{Noun: "hook", Verb: "set", Summary: "change a hook or replace its secret", Args: append([]cli.Arg{cli.Name, readme, cli.Option("--command", "COMMAND", "replace the shell command"), cli.Yes("--new-secret", "make a new secret and keep the old one for 24 hours")}, options...), Run: change("set")},
		{Noun: "hook", Verb: "public", Summary: "give a hook a public address", Args: []cli.Arg{cli.Name}, Run: change("public")},
		{Noun: "hook", Verb: "private", Summary: "accept requests from the tailnet only", Args: []cli.Arg{cli.Name}, Run: change("private")},
		{Noun: "hook", Verb: "list", Summary: "show hooks, addresses and queues", Run: show},
		{Noun: "hook", Verb: "show", Summary: "show the hook and recent runs, or a delivery with --id", Args: []cli.Arg{cli.Name, id}, Run: show},
		{Noun: "hook", Verb: "fix", Summary: "send an agent to the last failure", Args: []cli.Arg{cli.Name}, Run: fix},
		{Noun: "hook", Verb: "logs", Summary: "show output from the latest run or --id ID", Args: []cli.Arg{cli.Name, id}, Run: func(c *cli.Ctx) error { return manual(c, true) }},
		{Noun: "hook", Verb: "run", Summary: "queue a delivery without checking proof or filters and follow its output", Args: []cli.Arg{cli.Name, id, cli.Option("--data", "FILE", "body, - for stdin"), cli.Option("--header", "K:V", "header to pass to the command").Several()}, Run: func(c *cli.Ctx) error { return manual(c, false) }},
		{Noun: "hook", Verb: "stop", Summary: "take nothing more and run nothing more. What waits stays", Args: []cli.Arg{cli.Name}, Run: change("stop")},
		{Noun: "hook", Verb: "start", Summary: "take deliveries again and run what waits", Args: []cli.Arg{cli.Name}, Run: change("start")},
		{Noun: "hook", Verb: "move", Summary: "finish the queue and move the hook and its receipts", Args: []cli.Arg{cli.Name, cli.Word("machine", "MACHINE", ""), gone}, Run: change("move")},
		{Noun: "hook", Verb: "rm", Summary: "remove the hook, its readme and secret. What waits is not run", Args: []cli.Arg{cli.Name, gone}, Run: change("rm")},
		{Noun: "admin", Verb: "hook-run", Hidden: true, Args: []cli.Arg{cli.Name, cli.Yes("--drain", "finish the queue of a stopped hook")}, Run: run},
	}
}

func input(c *cli.Ctx, option string, limit int64) ([]byte, error) {
	var in io.Reader = c.In
	if name := c.Text(option); name != "-" {
		file, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		in = file
	}
	b, err := io.ReadAll(io.LimitReader(in, limit+1))
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s takes up to %d bytes", option, limit)
	}
	return b, err
}

func definition(c *cli.Ctx, verb string, old settings.Hook) (settings.Hook, error) {
	h := old
	if verb == "add" {
		h.ID, h.Verify, h.Queue, h.OnFail = randomID(), "standard", "all", "tell"
		h.Command = cron.Line(c.Rest)
		if !c.Has("--project") && !c.Has("--dir") {
			if p, ok := project.Of(c, c.Node, c.Dir); ok {
				h.Project = p.Name
				if dir, err := project.Folder(c.Node, p.Name); err == nil {
					if rel, err := filepath.Rel(dir, c.Dir); err == nil && filepath.IsLocal(rel) {
						h.Dir = rel
					}
				}
			} else if rel, ok := c.Node.FromHome(c.Dir); ok {
				h.Dir = rel
			} else {
				h.Dir = c.Dir
			}
		}
	}
	for flag, p := range map[string]*string{"--on": &h.On, "--dir": &h.Dir, "--project": &h.Project, "--command": &h.Command, "--timeout": &h.Timeout, "--on-fail": &h.OnFail, "--queue": &h.Queue, "--verify": &h.Verify} {
		if c.Has(flag) {
			*p = c.Text(flag)
		}
	}
	if c.Has("--only") {
		h.Only = c.All("--only")
		if slices.Equal(h.Only, []string{""}) {
			h.Only = nil
		}
	}
	if c.Has("--readme") {
		if c.Text("--readme") == "-" && c.Text("--secret-file") == "-" {
			return h, errors.New("only one file can come from stdin")
		}
		b, err := input(c, "--readme", 1<<20)
		if err != nil {
			return h, err
		}
		h.Readme = string(b)
	}
	switch verb {
	case "move":
		h.On = c.Text("machine")
	case "stop":
		h.Paused = true
	case "start":
		h.Paused = false
	case "private":
		h.Via = Private
	}
	if verb == "add" || h.On != old.On {
		choice, err := place(c, c.Node, machine.Need{Group: "crons", Only: h.On})
		if err != nil {
			return h, err
		}
		c.Set("placement", choice)
		if h.On == "" {
			c.Say("%s", choice.Why)
		}
		h.On = choice.Machine
	}
	return h, nil
}

// prepareSecret returns the sealed record's contents and whether LYNK made
// the value. A supplied secret never has to be printed.
func prepareSecret(c *cli.Ctx, old, h settings.Hook) (Secret, bool, error) {
	var s Secret
	file := c.Has("--secret-file")
	if file && (h.Verify == "url" || c.Has("--new-secret")) {
		return s, false, errors.New("use --secret-file only with standard or github, without --new-secret")
	}
	if old.ID != "" && !file && !c.Has("--new-secret") {
		if old.Verify != h.Verify {
			return s, false, errors.New("to change verification, also use --new-secret or --secret-file")
		}
		return s, false, nil
	}
	if file {
		b, err := input(c, "--secret-file", 64<<10)
		if err != nil {
			return s, false, errors.New("cannot read --secret-file")
		}
		s.Current = strings.TrimRight(string(b), "\r\n")
		if s.Current == "" || !utf8.ValidString(s.Current) || strings.ContainsAny(s.Current, "\r\n\x00") {
			return s, false, errors.New("give one line with the secret")
		}
		if h.Verify == "standard" {
			raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s.Current, "whsec_"))
			if err != nil || len(raw) < 24 {
				return s, false, errors.New("use a base64 secret of at least 24 bytes for standard webhooks")
			}
			s.Current = "whsec_" + base64.StdEncoding.EncodeToString(raw)
		}
	} else {
		var b [32]byte
		rand.Read(b[:])
		if h.Verify == "standard" {
			s.Current = "whsec_" + base64.StdEncoding.EncodeToString(b[:])
		} else {
			s.Current = base64.RawURLEncoding.EncodeToString(b[:])
		}
	}
	if old.ID != "" && old.Verify == h.Verify {
		data, err := project.Secret(c, c.Node, "hook/"+h.ID)
		if err != nil && !errors.Is(err, project.ErrNoSecret) {
			return Secret{}, false, err
		}
		var prior Secret
		if err == nil {
			if json.Unmarshal(data, &prior) != nil {
				return Secret{}, false, errors.New("cannot read the previous secret")
			}
			now := time.Now()
			s.Old = append([]Old{{prior.Current, now.Add(24 * time.Hour)}}, slices.DeleteFunc(prior.Old, func(o Old) bool { return !now.Before(o.Until) })...)
		}
	}
	return s, !file, nil
}

func edit(c *cli.Ctx, verb string) error {
	name := c.Text("name")
	if err := settings.GoodName(name); err != nil {
		return err
	}
	f, err := c.Node.Newest(c)
	if err != nil {
		return err
	}
	old, err := f.Hook(name)
	if verb == "add" {
		if !errors.Is(err, settings.ErrNone) {
			return cli.Fix("already_exists", "that hook already exists", "lynk hook set "+name, false)
		}
		old = settings.Hook{Name: name}
	} else if err != nil {
		return err
	}
	h, err := definition(c, verb, old)
	if err != nil {
		return err
	}
	network := f.Network()
	public := verb == "public" || c.Has("--public")
	if public {
		h.Via = Domain
		if network.Domain == "" {
			h.Via = Funnel
			at, err := prepareFunnel(c, c.Node, f)
			if err != nil {
				return err
			}
			network.Funnel = &at
		}
	}
	if old.Via == Funnel && (h.Via != Funnel || verb == "rm") && !slices.ContainsFunc(f.Hooks(), func(v settings.Hook) bool { return v.ID != old.ID && v.Via == Funnel }) {
		network.Funnel = nil
	}
	path := "hooks/" + name
	changes := map[string]string{path + ".yaml": "", path + ".md": ""}
	proposed := f
	if h.Via == Funnel || old.Via == Funnel {
		changes["network.yaml"] = settings.Encode(network)
		proposed.Data = maps.Clone(f.Data)
		proposed.Data["network.yaml"] = changes["network.yaml"]
	}
	if verb != "rm" {
		if err := validate(proposed, h); err != nil {
			return err
		}
		if public || verb == "add" || old.On != h.On {
			if err := checkListeners(c, c.Node, proposed, h); err != nil {
				return err
			}
		}
		if verb == "add" || verb == "start" || old.On != h.On || old.Dir != h.Dir || old.Project != h.Project || old.Command != h.Command {
			if err := c.Node.JSON(c, h.On, "POST", "/hook/check", h, nil); err != nil {
				return err
			}
		}
		changes[path+".yaml"], changes[path+".md"] = settings.Encode(h), h.Readme
	}
	secret, made, err := prepareSecret(c, old, h)
	if err != nil {
		return err
	}
	if verb == "start" {
		if err := c.Node.JSON(c, h.On, "POST", "/hook/resume/"+name+"?id="+h.ID, nil, nil); err != nil {
			return err
		}
	}
	unrun := 0
	transfer := verb == "rm" || verb != "add" && old.On != h.On
	if c.Has("--gone") && !transfer {
		return errors.New("use --gone only when leaving a machine")
	}
	paused := false
	if transfer {
		f, paused, unrun, err = drain(c, f, old, h, verb == "rm")
		if err != nil {
			return undo(c, f, old, paused, err)
		}
	}
	// Save the proof before publishing its address. Even the first request
	// must have a secret to check against.
	if secret.Current != "" {
		raw, _ := json.Marshal(secret)
		if err := project.SaveSecret(c, c.Node, "hook/"+h.ID, raw); err != nil {
			return undo(c, f, old, paused, err)
		}
	}
	saved, err := c.Node.SaveFrom(c, settings.Change{Base: f.Rev, By: c.By, Why: verb + " hook " + name, Files: changes})
	if err != nil {
		if secret.Current != "" {
			// A lost acknowledgement can mean that the settings did commit.
			// Never drop a key belonging to a hook that may have gone live.
			c.Note("Check lynk hook show %s before retrying. If the secret changed, use lynk hook set %s --new-secret.", name, name)
		}
		return undo(c, f, old, paused, err)
	}
	if c.Has("--gone") {
		c.Note("Waiting deliveries and seen ids stay on %s. It may still run them until it hears of the change.", old.On)
	}
	if verb == "rm" {
		if err := project.DropSecret(c, c.Node, "hook/"+old.ID); err != nil {
			return fmt.Errorf("removed the hook and readme but could not remove its secret: %w", err)
		}
		c.Say("Removed %s, its readme and secret. History stays on %s.", name, old.On)
		if unrun > 0 {
			c.Set("unrun", unrun)
			c.Say("%d waiting deliveries were not run.", unrun)
		}
		return nil
	}
	c.Set("hook", h)
	c.Set("address", Address(saved, h, ""))
	c.Say("%s on %s", name, h.On)
	if h.Paused {
		c.Say("Stopped.")
	}
	if made && !c.JSON && h.Verify == "url" {
		c.Say("%s", Address(saved, h, secret.Current))
	} else {
		c.Say("%s", Address(saved, h, ""))
		if made && !c.JSON {
			c.Say("Secret (shown once)  %s", secret.Current)
		} else if made {
			c.Next("lynk hook set "+name+" --new-secret", "JSON leaves out the secret. Run without --json to replace it.", true)
		}
	}
	if public && h.Via == Funnel && network.Funnel.Port == 10000 {
		c.Note("Funnel uses port 10000. Some senders only accept port 443.")
	}
	for _, m := range slices.Compact([]string{h.On, c.Node.Name}) {
		if err := awaitCopy(c, m, h); err != nil {
			c.Note("Saved %s. %s has not confirmed the change yet.", name, m)
			c.Attention()
		}
	}
	return nil
}

func awaitCopy(c *cli.Ctx, m string, h settings.Hook) error {
	ctx, cancel := context.WithTimeout(c, 5*time.Second)
	defer cancel()
	for {
		var ok bool
		if err := c.Node.JSON(ctx, m, "POST", "/hook/ready", h, &ok); err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func drain(c *cli.Ctx, f settings.Files, old, h settings.Hook, remove bool) (settings.Files, bool, int, error) {
	err := c.Node.JSON(c, old.On, "GET", "/look", nil, nil)
	if c.Has("--gone") {
		if errors.Is(err, node.ErrAway) {
			return f, false, 0, nil
		}
		if err == nil {
			err = c.Gone("hook", nil)
		}
		return f, false, 0, err
	}
	if errors.Is(err, node.ErrAway) && (remove || c.Has("machine")) {
		return f, false, 0, c.Gone("hook", err)
	}
	if err != nil {
		return f, false, 0, err
	}
	paused := !old.Paused
	if paused {
		hold := old
		hold.Paused = true
		f, err = c.Node.SaveFrom(c, settings.Change{Base: f.Rev, By: c.By, Why: "Pause " + old.Name + " before transfer", Files: map[string]string{"hooks/" + old.Name + ".yaml": settings.Encode(hold)}})
		if err != nil {
			return f, false, 0, err
		}
		if err := awaitCopy(c, old.On, hold); err != nil {
			return f, paused, 0, fmt.Errorf("the old machine has not confirmed the pause: %w", err)
		}
	}
	waiting := "" // the person stopped it, so LYNK doesn't run what waits
	if remove {
		waiting = "drop"
	} else if paused {
		waiting = "run"
	}
	for {
		var got *receipts
		err = c.Node.JSON(c, old.On, "POST", "/hook/drain/"+old.Name+"?id="+old.ID+"&waiting="+waiting, nil, &got)
		if err != nil {
			return f, paused, 0, err
		}
		if got != nil {
			if !remove {
				err = c.Node.JSON(c, h.On, "POST", "/hook/receipts/"+old.ID, got, nil)
			}
			return f, paused, got.Dropped, err
		}
		select {
		case <-c.Done():
			return f, paused, 0, c.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func undo(c *cli.Ctx, f settings.Files, old settings.Hook, paused bool, cause error) error {
	if paused {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c), 6*time.Second)
		defer cancel()
		_, err := c.Node.SaveFrom(ctx, settings.Change{Base: f.Rev, By: c.By, Why: "Undo pause of " + old.Name, Files: map[string]string{"hooks/" + old.Name + ".yaml": settings.Encode(old)}})
		if err != nil {
			return &cli.Problem{Code: "hook_paused", Text: cause.Error() + ". Check whether " + old.Name + " is still paused", Err: cause, Next: []cli.Next{{Command: "lynk hook show " + old.Name}}}
		}
	}
	return cause
}

func show(c *cli.Ctx) error {
	f := c.Node.Settings()
	hooks := f.Hooks()
	if c.Has("name") {
		h, err := f.Hook(c.Text("name"))
		if err != nil {
			return err
		}
		if c.Has("--id") {
			d, err := getDelivery(c, h)
			if err != nil {
				return err
			}
			c.Set("delivery", d)
			for _, k := range slices.Sorted(maps.Keys(d.Header)) {
				c.Say("%s: %s", k, d.Header[k])
			}
			c.Say("")
			_, err = c.Out.Write(d.Body)
			return err
		}
		hooks = []settings.Hook{h}
	}
	looks, err := c.Node.Looks(c)
	if err != nil {
		return err
	}
	states := Told{}
	addresses := map[string]string{}
	for _, h := range hooks {
		look, ok := looks[h.On]
		var told Told
		look.Part("hooks", &told)
		s := told[h.Name]
		if s.Hook != "" && s.Hook != h.ID {
			s = State{}
		}
		states[h.Name] = s
		status := fmt.Sprintf("%d waiting", s.Waiting)
		if s.Running != nil {
			status += "  running " + s.Running.ID
		} else if len(s.Last) > 0 {
			status += fmt.Sprintf("  last exit %d", s.Last[0].Exit)
		}
		if h.Paused {
			status += "  stopped"
		}
		if !ok || look.Away {
			status += "  (machine away)"
		}
		if s.Problem != "" {
			status += "  " + s.Problem
		}
		addresses[h.Name] = Address(f, h, "")
		c.Say("%s  %s  %s  %s", h.Name, h.On, addresses[h.Name], status)
		if !c.Has("name") {
			continue
		}
		c.Set("hook", h)
		c.Set("address", addresses[h.Name])
		c.Set("state", s)
		c.Set("away", !ok || look.Away)
		c.Say("%s\n%s", settings.Encode(h), h.Readme)
		for _, r := range s.Last {
			c.Say("%s  %s  exit %d  %s  %s", r.ID, r.Start.Format(time.RFC3339), r.Exit, r.Duration.Round(time.Millisecond), r.Why)
		}
		received := map[string]Turned{}
		problems := map[string]string{}
		for _, m := range slices.Sorted(maps.Keys(looks)) {
			var part Received
			looks[m].Part("received", &part)
			if turned, ok := part[h.ID]; ok {
				received[m] = turned
				c.Say("%s  %d refused  %d left out", m, turned.Refused, turned.Left)
				if !turned.LastRefused.IsZero() {
					c.Say("  Last refusal %s  %s", turned.LastRefused.Format(time.RFC3339), turned.WhyRefused)
				}
				if !turned.LastLeft.IsZero() {
					c.Say("  Last left out %s  %s", turned.LastLeft.Format(time.RFC3339), turned.WhyLeft)
				}
				if !turned.LastPing.IsZero() {
					c.Say("  Last ping %s", turned.LastPing.Format(time.RFC3339))
				}
			}
			if problem := gatewayStatus(looks[m], h); problem != "" {
				problems[m] = problem
				c.Say("%s  %s", m, problem)
			}
		}
		c.Set("received", received)
		c.Set("gateway", problems)
	}
	c.Set("hooks", hooks)
	c.Set("states", states)
	c.Set("addresses", addresses)
	return nil
}

type readRequest struct {
	Hook, ID, Follow string
	Payload          bool
}

type frame struct {
	Output  []byte `json:"output,omitempty"`
	Run     *Run   `json:"run,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// Look up a log only through its database row. A delivery id comes from
// outside and is never used in a path.
func (q *queue) read(w http.ResponseWriter, req *http.Request) {
	var ask readRequest
	if json.NewDecoder(req.Body).Decode(&ask) != nil || settings.GoodName(ask.Hook) != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	query := "SELECT " + runColumns + " FROM runs WHERE hook=?"
	args := []any{ask.Hook}
	switch {
	case ask.Follow != "":
		query += " AND delivery=?"
		args = append(args, ask.Follow)
	case ask.ID != "":
		query += " AND id=?"
		args = append(args, ask.ID)
	default:
		query += " AND tries>0"
	}
	query += " ORDER BY seq DESC LIMIT 1"
	enc := json.NewEncoder(w)
	var offset int64
	var attempt int
	for {
		r, err := scanRun(q.QueryRow(query, args...))
		if errors.Is(err, sql.ErrNoRows) {
			if ask.Follow != "" {
				_ = enc.Encode(frame{Problem: "delivery replaced or no longer kept"})
			} else {
				node.Reject(w, cli.Fix("run_missing", "no such run. Choose an ID", "lynk hook show "+ask.Hook, false), 404)
			}
			return
		}
		if err != nil {
			if ask.Payload {
				http.Error(w, "cannot read the queue", 500)
			} else {
				_ = enc.Encode(frame{Problem: "cannot read the queue"})
			}
			return
		}
		if ask.Payload {
			d, err := payload(q, ask.Hook, r)
			if err != nil {
				http.Error(w, "cannot read this delivery", 500)
				return
			}
			node.Reply(w, d)
			return
		}
		if attempt != r.Try {
			offset = 0
			attempt = r.Try
		}
		file, err := os.Open(q.log(r.ID))
		if err == nil {
			b, readErr := io.ReadAll(io.NewSectionReader(file, offset, 5<<20))
			file.Close()
			if readErr != nil {
				_ = enc.Encode(frame{Problem: "could not read the log"})
				return
			}
			if len(b) > 0 {
				if enc.Encode(frame{Output: b}) != nil {
					return
				}
				_ = http.NewResponseController(w).Flush()
				offset += int64(len(b))
			}
		} else if !os.IsNotExist(err) {
			_ = enc.Encode(frame{Problem: "could not open the log"})
			return
		}
		if ask.Follow == "" || !r.End.IsZero() {
			_ = enc.Encode(frame{Run: &r})
			return
		}
		if err := q.stopped(ask.Hook); err != nil {
			_ = enc.Encode(frame{Problem: err.Error()})
			return
		}
		select {
		case <-req.Context().Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func getDelivery(c *cli.Ctx, h settings.Hook) (Delivery, error) {
	var d Delivery
	err := c.Node.JSON(c, h.On, "POST", "/hook/read", readRequest{Hook: h.ID, ID: c.Text("--id"), Payload: true}, &d)
	return d, err
}

func fix(c *cli.Ctx) error {
	h, err := c.Node.Settings().Hook(c.Text("name"))
	if err != nil {
		return err
	}
	if h.On != c.Node.Name {
		return c.Remote(h.On, "hook", "fix", h.Name)
	}
	q, err := openQueue(c.Node)
	if err != nil {
		return err
	}
	defer q.Close()
	s, err := q.state(h.ID)
	if err != nil {
		return err
	}
	if len(s.Last) == 0 {
		return errors.New("no runs yet")
	}
	r := s.Last[0]
	if r.Exit == 0 {
		return errors.New("the last run worked")
	}
	dir, _ := cron.Folder(c.Node, h.Project, h.Dir)
	return notify.FixCommand(c, notify.Trouble{Key: "hook/" + h.Name, Run: r.ID, Title: "Hook " + h.Name + " failed", Project: dir, Readme: h.Readme, Show: "lynk hook logs " + h.Name + " --id " + r.ID})
}

func manual(c *cli.Ctx, logs bool) error {
	h, err := c.Node.Settings().Hook(c.Text("name"))
	if err != nil {
		return err
	}
	ask := readRequest{Hook: h.ID, ID: c.Text("--id")}
	if !logs {
		if h.Paused {
			return cli.Fix("hook_paused", "the hook is stopped", "lynk hook start "+h.Name, true)
		}
		d := Delivery{Hook: h.ID, ID: randomID(), At: time.Now(), Via: "run"}
		if c.Has("--id") {
			if c.Has("--header") || c.Has("--data") {
				return cli.Wrong{Text: "use --id on its own to repeat a delivery"}
			}
			prior, err := getDelivery(c, h)
			if err != nil {
				return err
			}
			d.Body, d.Header, d.Again = prior.Body, prior.Header, prior.ID
		} else {
			if c.Has("--data") {
				d.Body, err = input(c, "--data", bodyLimit)
				if err != nil {
					return err
				}
			}
			header := http.Header{}
			for _, line := range c.All("--header") {
				k, v, ok := strings.Cut(line, ":")
				if !ok || k == "" || strings.ContainsAny(line, "\r\n\x00") {
					return cli.Wrong{Text: "use --header KEY:VALUE"}
				}
				header.Add(strings.TrimSpace(k), strings.TrimSpace(v))
			}
			d.Header = approvedHeader(header, h.Verify)
		}
		if err := Deliver(c, c.Node, h, d); err != nil {
			return err
		}
		ask.Follow = d.ID
	}
	raw, _ := json.Marshal(ask)
	res, err := c.Node.Peer(c, h.On, "POST", "/hook/read", nil, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	dec := json.NewDecoder(res.Body)
	for {
		var part frame
		if err := dec.Decode(&part); err != nil {
			return err
		}
		if part.Problem != "" {
			return errors.New(part.Problem)
		}
		if len(part.Output) > 0 {
			if _, err := c.Out.Write(part.Output); err != nil {
				return err
			}
		}
		if r := part.Run; r != nil {
			c.Set("run", r)
			if !logs && r.Exit != 0 {
				if r.Why != "" {
					c.Note("%s", r.Why)
				}
				return cli.Exit(r.Exit)
			}
			return nil
		}
	}
}
