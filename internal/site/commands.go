package site

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/cron"
	"github.com/getlynk/lynk/internal/hook"
	"github.com/getlynk/lynk/internal/node"
	"github.com/getlynk/lynk/internal/notify"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
	"golang.org/x/crypto/bcrypt"
)

func Commands() []cli.Command {
	var all []cli.Command
	add := func(verb, summary string, args ...cli.Arg) {
		cmd := cli.Command{Noun: "site", Verb: verb, Summary: summary, Args: args, Run: func(c *cli.Ctx) error {
			err := onward(c, verb, run(c, verb))
			if (verb == "move" || verb == "rm") && !c.Has("--gone") && errors.Is(err, node.ErrAway) {
				return c.Gone("site", err)
			}
			return err
		}}
		if verb == "publish" {
			cmd.Tail = "COMMAND"
			cmd.OptionalTail = true
		}
		all = append(all, cmd)
	}
	name, opt, yes, num := cli.Name, cli.Option, cli.Yes, cli.Count
	wait := opt("--wait", "DURATION", "longest startup wait, such as 45m")
	days := num("--days", "stop after 1 to 90 days")
	pass := yes("--password", "make a password and show it once")
	host := opt("--host", "HOST", "own public name")
	to := opt("--to", "MACHINE", "where to store backups")
	backupDir := opt("--backup-dir", "DIR", "existing backup folder on the other machine")
	keep := num("--copies", "number of backups to keep")
	exclude := opt("--exclude", "DIR", "omit a data folder from backups").Several()
	drop := opt("--drop-data", "NAME", "leave this folder on disk without its old mount").Several()
	skip := yes("--no-backup", "skip the backup before this upgrade")
	options := []cli.Arg{drop, skip, exclude, opt("--service", "NAME", "web service"), num("--port", "port inside the container"), opt("--health", "PATH", "path to check"), opt("--data", "HOST:INSIDE[:ro]", "host folder").Several(), opt("--wait-for", "MOUNT", "required disk").Several(), to, backupDir, keep, opt("--before", "SERVICE:COMMAND", "run before a backup"), opt("--when", "SCHEDULE", "five cron fields"), pass, yes("--no-password", "remove the password"), host}
	add("publish", "give a folder, repository or port an HTTPS address", append([]cli.Arg{name, wait, cli.Word("source", "FOLDER|PORT|OWNER/REPO[#REF]", "use ./owner/repo for a local folder").Maybe(), yes("--trust", "allow code from this repository"), opt("--dir", "PATH", "folder inside the repository, or working folder for -- COMMAND"), opt("--on", "MACHINE", "where to run"), yes("--dry-run", "show the plan"), yes("--keep", "keep until removed"), days, yes("--public", "let anyone visit"), opt("--include", "FILE", "send an ignored file").Several(), opt("--compose", "FILE", "Compose file"), opt("--dockerfile", "FILE", "Dockerfile"), opt("--note", "TEXT", "version note")}, options...)...)
	add("list", "show sites and their addresses")
	add("show", "explain a site", name)
	add("tools", "review the lookups this app offers", name, opt("--allow", "TOOL", "allow the current description and input").Several(), opt("--deny", "TOOL", "remove a lookup").Several(), opt("--expect", "HASH", "allow only the declaration shown by tools --json"))
	add("call", "run a read-only lookup", name, cli.Word("tool", "TOOL", "allowed lookup"), opt("--data", "FILE|-", "JSON object, default {}"))
	add("fix", "send an agent to the last failure", name)
	add("logs", "show recent logs", name, cli.Word("service", "SERVICE", "").Maybe(), num("--lines", "lines to show").Or("80"))
	add("env", "list, set or remove keys", name, cli.Word("file", "FILE|-", "").Maybe().Several(), yes("--ask", "enter missing values without echo"), opt("--on", "MACHINE", "before the first publish"), opt("--rm", "KEY", "remove a key").Several())
	add("public", "make a site public", name, pass, host)
	add("private", "limit a site to the tailnet", name)
	add("keep", "keep a site or change its lifetime", name, days)
	add("set", "change site settings", append([]cli.Arg{name, wait, opt("--who", "on|off", "tell a private app whose device is visiting").Among("on", "off")}, options...)...)
	add("rollback", "run an earlier version", name, cli.Word("version", "VERSION", "").Maybe(), drop, skip)
	add("clean", "remove saved restore and move copies", name, opt("--on", "MACHINE", "clean old move copies here"))
	add("move", "take a site and its data to another machine", name, cli.Word("machine", "MACHINE", ""), yes("--gone", "recover from backup without the old host"), opt("--copy", "COPY", "backup ID"), yes("--skip-damaged", "leave out damaged files"), opt("--data", "HOST:INSIDE[:ro]", "destination folder").Several(), opt("--wait-for", "MOUNT", "required destination disk").Several())
	add("stop", "stop a site", name)
	add("start", "start a site", name, wait, drop)
	add("backup", "copy site data to another machine", name, to, backupDir, keep, exclude, yes("--skip-damaged", "omit unreadable files and name them"), opt("--rm", "COPY", "delete a saved backup"))
	add("restore", "restore site data", name, backupDir, opt("--from", "MACHINE", "backup machine"), opt("--copy", "COPY", "backup time"), yes("--undo", "undo an interrupted restore"), opt("--on", "MACHINE", "machine with an interrupted restore"), yes("--skip-damaged", "restore intact records and list damaged files"))
	add("rm", "remove a site and keep its data by default", name, yes("--data", "also remove managed data"), yes("--gone", "forget a site on a lost machine"))
	add("domain", "check public routing or set it up", cli.Word("base", "BASE", "").Maybe(), opt("--route", "ROUTE", "public entry").Among("port", "tunnel"), opt("--gateway", "MACHINE", "public entry machine"), opt("--token-file", "FILE", "Cloudflare tunnel token"))
	return append(all,
		cli.Command{Noun: "admin", Verb: "gateway", Hidden: true, Summary: "serve sites, hooks and the page", Run: runGateway},
		cli.Command{Noun: "admin", Verb: "hook-funnel", Hidden: true, Summary: "keep the foreground Funnel session", Run: hook.FunnelChild},
	)
}
func active(s Site) bool {
	return s.Stopped.IsZero() && (s.Until.IsZero() || s.Until.After(time.Now()))
}
func sitePort(p int) bool {
	return p >= 1024 && p <= 65535 && !slices.Contains([]int{3773, 8443, 8444, 8445, 8940, 8941, 8942, tunnelPort, hook.PrivatePort, hook.FunnelPort, AppPort, 2019}, p)
}
func freePort(f settings.Files, on string) int {
	used := map[int]bool{}
	for _, s := range All(f) {
		if s.On == on {
			used[s.Port] = true
		}
	}
	for p := 8500; p < 65536; p++ {
		if sitePort(p) && !used[p] {
			return p
		}
	}
	return 0
}

var domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

func domainOK(v string) bool {
	return len(v) <= 253 && domainPattern.MatchString(v) && !strings.HasSuffix(v, ".ts.net")
}
func resolvedPath(p string) string {
	p = filepath.Clean(p)
	if real, e := filepath.EvalSymlinks(p); e == nil {
		return real
	}
	if !filepath.IsAbs(p) || p == "/" {
		return p
	}
	return filepath.Join(resolvedPath(filepath.Dir(p)), filepath.Base(p))
}

// inside asks the system instead of comparing names: on a Mac Photos and photos are one folder.
func inside(outer, inner string) bool {
	there := func(p string) (string, string) { // what exists, and the rest
		p = resolvedPath(p)
		base := p
		for base != "/" && !exists(base) {
			base = filepath.Dir(base)
		}
		return base, strings.TrimPrefix(p[len(base):], "/")
	}
	same := func(a, b string) bool {
		x, e := os.Stat(a)
		y, err := os.Stat(b)
		return a == b || e == nil && err == nil && os.SameFile(x, y)
	}
	out, outRest := there(outer)
	in, inRest := there(inner)
	if outRest != "" {
		if runtime.GOOS == "darwin" {
			outRest, inRest = strings.ToLower(outRest), strings.ToLower(inRest)
		}
		return same(out, in) && strings.HasPrefix(inRest+"/", outRest+"/")
	}
	for ; ; in = filepath.Dir(in) {
		if same(out, in) {
			return true
		}
		if in == filepath.Dir(in) {
			return false
		}
	}
}

// separate refuses a folder that another site changes. A site that only reads may share it.
func separate(f settings.Files, on, name string, paths ...string) error {
	for _, other := range All(f) {
		if other.Name == name || other.On != on {
			continue
		}
		for _, folder := range other.Data {
			for _, path := range paths {
				if !folder.Read && (inside(folder.Host, path) || inside(path, folder.Host)) {
					return fmt.Errorf("%s overlaps data for %s at %s", path, other.Name, folder.Host)
				}
			}
		}
	}
	return nil
}
func validate(f settings.Files, s Site) error {
	if s.Who && s.Public {
		return fmt.Errorf("only private sites can identify visitors. Run lynk site set %s --who off before making it public", s.Name)
	}
	if err := checkTools(s.Name, s.Tools); err != nil {
		return err
	}
	if err := settings.GoodName(s.Name); err != nil {
		return err
	}
	if _, err := f.Machine(s.On); err != nil {
		return err
	}
	if s.Repo != "" {
		if err := validateRepo(s); err != nil {
			return err
		}
	}
	if !sitePort(s.Port) {
		return errors.New("use an unreserved site port")
	}
	if s.Kind == "proxy" {
		h, p, e := net.SplitHostPort(s.To)
		port, _ := strconv.Atoi(p)
		if e != nil || h != "127.0.0.1" || !sitePort(port) || s.To != local(port) || port == s.Port {
			return errors.New("choose a local app port outside the control ports")
		}
	} else if containerized(s) {
		if s.Inner < 1 || s.Inner > 65535 || !serviceName.MatchString(s.Service) {
			return errors.New("choose a service and a port between 1 and 65535")
		}
	} else if s.Kind != "static" {
		return errors.New("unknown site kind")
	}
	if s.Wait != "" && s.startupWait() <= 0 {
		return errors.New("use a positive duration for --wait, such as 45m")
	}
	if s.Health != "" && !strings.HasPrefix(s.Health, "/") {
		return errors.New("health path must start with /")
	}
	for _, v := range s.Data {
		if !validFolder(v) {
			return errors.New("use absolute paths for data")
		}
		if !v.Read {
			if e := separate(f, s.On, s.Name, v.Host); e != nil {
				return e
			}
		}
	}
	for _, m := range s.WaitFor {
		if !filepath.IsAbs(m) {
			return errors.New("use an absolute mount path")
		}
	}
	if b := s.Backup; b != nil {
		if b.Dir != "" && (!filepath.IsAbs(b.Dir) || filepath.Clean(b.Dir) != b.Dir || b.Dir == "/") {
			return errors.New("choose an absolute backup folder")
		}
		if b.Keep < 0 || b.To == s.On {
			return errors.New("choose another backup machine and a positive copy count")
		}
		if _, err := f.Machine(b.To); err != nil {
			return err
		}
		if b.When != "" {
			if _, err := cron.Next(b.When, f.Network().Zone, time.Now(), 1); err != nil {
				return err
			}
		}
	}
	if s.Public {
		for _, task := range f.Tasks() {
			if task.Kind == "agent" && slices.Contains(task.Sites, s.Name) {
				return fmt.Errorf("task %s gives this site an agent. Remove the site from that task first", task.Name)
			}
		}
		if domainHooks(f) && strings.EqualFold(publicName(f, s), hook.Host(f)) {
			return fmt.Errorf("%s belongs to public hooks. Choose another address", hook.Host(f))
		}
		g := f.Network()
		if _, err := f.Machine(g.Gateway); err != nil || !domainOK(publicName(f, s)) || !slices.Contains([]string{"port", "tunnel"}, g.Route) {
			return cli.Fix("domain_needed", "set up public addresses first. Choose a port or tunnel", "lynk site domain BASE --route tunnel --gateway MACHINE", true)
		}
	}
	for _, v := range All(f) {
		if s.Kind == "proxy" && s.To == local(v.Port) {
			return errors.New("a site cannot proxy a LYNK listener")
		}
		if v.Name == s.Name {
			continue
		}
		if v.On == s.On && v.Port == s.Port {
			return errors.New("that port belongs to " + v.Name)
		}
		if s.Public && v.Public && publicName(f, s) == publicName(f, v) {
			return errors.New("that address belongs to " + v.Name)
		}
	}
	return nil
}
func init() {
	settings.Check("", func(f settings.Files, name string) error {
		if name == "network" {
			return checkDomain(f)
		}
		return nil
	})
	settings.Check("sites", func(f settings.Files, name string) error {
		s, e := Get(f, name)
		if e != nil {
			return e
		}
		return validate(f, s)
	})
}

// filled leaves out empty values: one alone clears a list.
func filled(list []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(v string) bool { return v == "" })
}

func change(c *cli.Ctx, verb string, s *Site) (string, error) {
	if c.Has("--days") {
		d := c.Int("--days")
		if d < 1 || d > 90 || c.Has("--keep") {
			return "", errors.New("use --keep or --days 1 to 90")
		}
		s.Until = time.Now().AddDate(0, 0, d)
	} else if verb == "keep" || c.Has("--keep") {
		s.Until = time.Time{}
	} else if verb == "publish" && s.On == "" {
		s.Until = time.Now().AddDate(0, 0, 7)
	}
	if verb == "publish" || verb == "start" || verb == "rollback" {
		s.Stopped = time.Time{}
		if !active(*s) {
			s.Until = time.Now().AddDate(0, 0, 7)
		}
	}
	if verb == "stop" {
		s.Stopped = time.Now()
	}
	if verb == "public" || c.Has("--public") {
		s.Public = true
	}
	if verb == "private" {
		s.Public = false
	}
	if c.Has("--who") {
		s.Who = c.Text("--who") == "on"
		if s.Who {
			if s.Public {
				return "", fmt.Errorf("run lynk site private %s before turning on --who", s.Name)
			}
			*s = WithSalt(*s)
		}
	}
	for k, v := range map[string]*string{"--wait": &s.Wait, "--host": &s.Host, "--health": &s.Health, "--compose": &s.Compose, "--dockerfile": &s.Docker, "--service": &s.Service} {
		if c.Has(k) {
			*v = c.Text(k)
		}
	}
	if c.Has("--port") {
		s.Inner = c.Int("--port")
	}
	if c.Has("--wait-for") {
		s.WaitFor = filled(c.All("--wait-for"))
	}
	if c.Has("--data") && verb != "rm" {
		s.Data = nil
		for _, v := range filled(c.All("--data")) {
			parts := strings.Split(v, ":")
			if len(parts) != 2 && (len(parts) != 3 || parts[2] != "ro") {
				return "", errors.New("use --data HOST:INSIDE[:ro]")
			}
			s.Data = append(s.Data, Folder{parts[0], parts[1], len(parts) == 3})
		}
	}
	if verb != "restore" && (c.Has("--exclude") || c.Has("--backup-dir") || c.Has("--to") || c.Has("--before") || c.Has("--when") || c.Has("--copies")) {
		if s.Backup == nil {
			s.Backup = &Backup{Keep: 7}
		}
		for k, v := range map[string]*string{"--backup-dir": &s.Backup.Dir, "--to": &s.Backup.To, "--before": &s.Backup.Before, "--when": &s.Backup.When} {
			if c.Has(k) {
				*v = c.Text(k)
			}
		}
		if c.Has("--exclude") {
			s.Backup.Exclude = filled(c.All("--exclude"))
		}
		if c.Has("--copies") {
			if c.Int("--copies") < 1 {
				return "", errors.New("keep at least one copy")
			}
			s.Backup.Keep = c.Int("--copies")
		}
	}
	if c.Has("--no-password") {
		s.Password = ""
	}
	if c.Has("--password") {
		pw := rand.Text()
		b, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		s.Password = string(b)
		return pw, err
	}
	return "", nil
}

type request struct {
	Knows                                                        int // settings of a site that the caller can keep: 1 has repo, salt, tools and who
	DropData                                                     []string
	NoBackup                                                     bool
	Skip                                                         bool
	Delete                                                       string
	Remove                                                       []string
	Dry                                                          bool
	Space                                                        map[string]int64
	Dir, Action, Name, By, Base, Spec, Dest, From, Copy, Service string
	Version                                                      Version
	Server                                                       *devServer `json:",omitempty"`
	Data                                                         bool
	Lines                                                        int
}
type response struct {
	Tools    []Tool    `json:",omitempty"`
	Base     *snapshot `json:",omitempty"`
	Copies   []savedCopy
	Plan     *Plan
	Files    map[string]string
	Site     Site
	State    State
	Text     string
	Unit     string   `json:",omitempty"`
	Warnings []string `json:",omitempty"`
}

func siteShow(name string) string { return "lynk site show " + name + " and lynk site logs " + name }

func run(c *cli.Ctx, verb string) error {
	if verb == "env" {
		for _, arg := range append(append(slices.Clone(c.All("file")), c.All("--rm")...), c.Text("name"), c.Text("--on")) {
			if key, _, ok := strings.Cut(arg, "="); ok && envKey.MatchString(key) {
				return errors.New("the value is now in your shell history. Use --ask or pipe NAME=value lines to lynk site env NAME -")
			}
		}
		if len(c.All("file")) > 1 || c.Has("--ask") && (c.Has("file") || c.Has("--rm")) {
			return errors.New("use --ask alone or give one FILE or -")
		}
	}
	if verb == "domain" {
		return domain(c)
	}
	if verb == "call" {
		return callCommand(c)
	}
	f, err := c.Node.Newest(c)
	reading := verb == "list" || verb == "show"
	if err != nil {
		if !reading && verb != "logs" && verb != "fix" && !c.Has("--undo") {
			return err
		}
		f = c.Node.Settings()
		c.Note("Hub away. Showing saved settings.")
	}
	name := c.Text("name")
	if verb != "list" {
		if err = settings.GoodName(name); err != nil {
			return err
		}
	}
	s, err := Get(f, name)
	if verb == "fix" {
		if err != nil {
			return err
		}
		if s.On != c.Node.Name {
			return c.Remote(s.On, "site", "fix", name)
		}
		looks, err := c.Node.Looks(c)
		if err != nil {
			return err
		}
		var sites Told
		looks[s.On].Part("sites", &sites)
		st := sites[name]
		overdue := !st.NextBackup.IsZero() && st.NextBackup.Before(time.Now().Add(-time.Minute)) && st.NextBackup.After(st.LastBackup)
		expiring := !st.Cert.IsZero() && st.Cert.Before(time.Now().Add(10*24*time.Hour))
		if !slices.Contains([]string{"failed", "unhealthy", "waiting"}, st.State) && !st.DiskError && !st.Undo && !st.BackupFailed && !overdue && !expiring {
			return errors.New("nothing is failing")
		}
		kind := "health"
		if st.State == "failed" {
			kind = "publish"
		}
		var dir string
		if s.Project != "" {
			dir, _ = project.Folder(c.Node, s.Project)
		}
		return notify.FixCommand(c, notify.Trouble{Project: dir, Key: "site/" + name + "/" + kind, Title: "Site " + name + " needs attention", Show: siteShow(name)})
	}
	if verb == "clean" || (verb == "restore" && c.Has("--undo") && (err != nil || c.Has("--on"))) {
		on := c.Text("--on")
		if on == "" {
			on = s.On
		}
		if on == "" {
			on = c.Node.Name
		}
		action := "clean"
		if verb == "restore" {
			action = "undo"
		}
		ans, e := send(c, c.Node, on, request{Action: action, Name: name, Base: f.Data["sites/"+name+".yaml"], Spec: settings.Encode(s)}, nil)
		if e == nil {
			c.Say("%s", ans.Text)
		}
		return e
	}
	if reading {
		var progress *Progress
		if verb == "show" {
			var count int
			count, progress = showCopies(c, f, name)
			if count > 0 && err != nil {
				return nil
			}
		}
		looks, _ := c.Node.Looks(c)
		var rows []object
		for _, v := range All(f) {
			if verb == "show" && v.Name != name {
				continue
			}
			var told Told
			l, ok := looks[v.On]
			l.Part("sites", &told)
			st := told[v.Name]
			away := !ok || l.Away
			if verb == "show" {
				files, copies := fetchDetails(c, v, f.Data["sites/"+name+".yaml"], &st)
				c.Say("%s  %s  %s  %s", v.Name, Address(f, v), v.On, siteLabel(st, away))
				showPlan(c, describe(f, v))
				printDetails(c, v, st, files, copies)
				if progress != nil {
					st.Progress = progress
				}
				showKeys(c, st.Keys)
				c.Set("left", st.Left)
				for _, m := range st.Left {
					c.Say("Left on disk  %s  %s  previously at %s", m.Name, m.Host, m.Inside)
				}
				for _, v := range st.Versions {
					if v.Copy != "" {
						c.Say("Backup before version %d  %s", v.N, v.Copy)
					}
				}
				c.Set("state", st)
				c.Set("site", v)
				c.Say("%s\n%s", settings.Encode(vForDisplay(v)), settings.Encode(st))
			} else {
				rows = append(rows, object{"site": v, "address": Address(f, v), "state": st, "away": away})
				c.Say("%s  %s  %s  %s", v.Name, Address(f, v), v.On, siteLabel(st, away))
			}
		}
		if verb == "show" {
			return err
		}
		c.Set("sites", rows)
		return nil
	}
	if err != nil && verb == "logs" {
		looks, _ := c.Node.Looks(c)
		for on, look := range looks {
			var told Told
			if look.Part("sites", &told) && len(told[name].Steps) > 0 {
				// The hub hears of the last steps a moment later than the machine itself.
				var now node.Look
				var fresh Told
				quick, stop := context.WithTimeout(c, 5*time.Second)
				err := c.Node.JSON(quick, on, "GET", "/look", nil, &now)
				stop()
				if err == nil && now.Part("sites", &fresh) && len(fresh[name].Steps) > 0 {
					told = fresh
				}
				c.Say("%s", stepLog(told[name]))
				c.Set("steps", told[name].Steps)
				return nil
			}
		}
	}
	if err != nil && verb != "publish" && verb != "env" {
		return err
	}
	if verb == "tools" {
		return toolsCommand(c, f, s)
	}
	q := request{Skip: c.Has("--skip-damaged"), Delete: c.Text("--rm"), Dir: c.Text("--backup-dir"), Action: verb, Name: name, By: c.By, Base: f.Data["sites/"+name+".yaml"], Dest: c.Text("machine"), From: c.Text("--from"), Copy: c.Text("--copy"), Service: c.Text("service"), Lines: c.Int("--lines"), Data: c.Has("--data")}
	if verb == "publish" {
		if err = publishSource(c, &s); err != nil {
			return err
		}
	}
	q.DropData = c.All("--drop-data")
	q.NoBackup = c.Has("--no-backup")
	pw, err := change(c, verb, &s)
	if err != nil {
		return err
	}
	if verb != "publish" && verb != "env" && verb != "move" && verb != "clean" && q.Delete == "" {
		if err = expandFolders(c, &s); err != nil {
			return err
		}
	}
	if verb == "backup" && q.Delete != "" {
		if s.Backup == nil {
			return errors.New("choose a backup machine with --to")
		}
		var ok bool
		if e := c.Node.JSON(c, s.Backup.To, "DELETE", "/site/copy/"+name+"?dir="+url.QueryEscape(s.Backup.Dir)+"&copy="+url.QueryEscape(q.Delete), nil, &ok); e != nil {
			return e
		}
		c.Say("Deleted backup %s", q.Delete)
		return nil
	}
	if verb == "move" {
		if !c.Has("--gone") && q.Copy != "" {
			return cli.Fix("backup_missing", "--copy needs --gone. Use a backup only if the old machine is lost", "lynk site move "+name+" "+q.Dest+" --gone --copy COPY", true)
		}
		s.WaitFor = filled(c.All("--wait-for"))
		if _, e := c.Node.Find(q.Dest); e != nil {
			return e
		}
	}
	if c.Has("--gone") {
		return gone(c, f, s, q)
	}
	if c.Has("--undo") {
		q.Action = "undo"
	} else if verb == "restore" {
		if q.From == "" && s.Backup != nil {
			q.From = s.Backup.To
		}
		if q.Dir == "" && s.Backup != nil {
			q.Dir = s.Backup.Dir
		}
		list, e := listCopies(c, c.Node, s.Name, q.From, q.Dir)
		if e != nil {
			return e
		}
		found := false
		for _, v := range list {
			if v.Damaged {
				c.Note("Skipping damaged backup %s", v.ID)
				continue
			}
			if q.Copy == "" || q.Copy == v.ID {
				q.Copy = v.ID
				found = true
				c.Note("Replacing %s data on %s from %s on %s. Previous files will be kept.", s.Name, s.On, v.Time.Format(time.RFC3339), v.Machine)
				break
			}
		}
		if !found {
			return cli.Fix("backup_missing", "no matching backup", "lynk site show "+name, false)
		}
	}
	var input io.Reader
	var published Plan
	switch verb {
	case "publish":
		if !c.Has("source") || s.Repo != "" {
			return publishRemote(c, f, s, q, pw)
		}
		p, src, srv, err := plan(c, f, s, "")
		if err != nil {
			return err
		}
		showPlan(c, p)
		if c.Has("--dry-run") {
			return nil
		}
		published = p
		s = p.Site
		q.Version = src.v
		q.Server = srv
		body := src.stream()
		defer body.Close()
		input = body
	case "env":
		if s.On == "" {
			s.On = c.Text("--on")
			if s.On == "" {
				s.On = c.Node.Name
			}
		}
		if c.Has("--ask") {
			q.Spec = settings.Encode(s)
			input, err = askKeys(c, s.On, q)
			if err != nil {
				return err
			}
			if input != nil {
				q.Action = "write-env"
			}
		}
		if c.Has("--rm") {
			q.Remove = c.All("--rm")
			q.Action = "write-env"
		}
		if file := c.Text("file"); file != "" {
			q.Action = "write-env"
			input = c.In
			if file != "-" {
				in, err := os.Open(file)
				if err != nil {
					return err
				}
				defer in.Close()
				input = in
			}
		}
	case "rollback":
		if c.Has("version") {
			q.Version.N, err = strconv.Atoi(c.Text("version"))
			if err != nil || q.Version.N < 1 {
				return errors.New("choose a version number")
			}
		}
	case "move":
		old := s.On
		s.On = q.Dest
		err = expandFolders(c, &s)
		s.On = old
		if err != nil {
			return err
		}
		if q.Dest == s.On {
			return errors.New("the site is already there")
		}
		if _, err = c.Node.Find(q.Dest); err != nil {
			return err
		}
	}
	if _, err = f.Machine(s.On); err != nil {
		return err
	}
	q.Spec = settings.Encode(s)
	ans, err := follow(c, s.On, q, input)
	if err != nil {
		return err
	}
	if verb == "publish" {
		if q.Server != nil && ans.Unit != q.Server.Unit {
			return cli.Fix("update_needed", "LYNK on "+s.On+" is too old to manage a dev server command", "lynk admin update --all", true)
		}
		warnings := len(published.Warnings)
		for _, w := range ans.Warnings {
			if !slices.Contains(published.Warnings, w) {
				published.Warnings = append(published.Warnings, w)
			}
		}
		published.finish(ans)
		for _, w := range published.Warnings[warnings:] {
			c.Say("%s", w)
		}
		c.Set("plan", published)
		c.Set("keys", published.Keys)
	}
	if ans.Text != "" {
		c.Say("%s", ans.Text)
	}
	if ans.Site.On != "" {
		c.Set("site", ans.Site)
		c.Set("state", ans.State)
		c.Set("address", Address(f, ans.Site))
		c.Say("%s  %s", Address(f, ans.Site), ans.State.State)
		if verb == "move" {
			c.Say("Private address  %s", origin(f, ans.Site.On, ans.Site.Port))
		}
	}
	if pw != "" {
		c.Say("User site  Password %s", pw)
	}
	return nil
}
func vForDisplay(s Site) Site { s.Password, s.Salt = "", ""; return s }
func siteLabel(st State, away bool) string {
	label := st.State
	if away {
		label += " (away)"
	}
	if st.Text != "" && slices.Contains([]string{"unhealthy", "failed", "waiting"}, st.State) {
		label += "  " + st.Text
	}
	return strings.TrimSpace(label)
}
func send(ctx context.Context, n *node.Node, to string, q request, body io.Reader) (ans response, err error) {
	q.Knows = 1
	b, err := json.Marshal(q)
	if err != nil {
		return ans, err
	}
	res, err := n.Peer(ctx, to, "POST", "/site/do", http.Header{"X-Lynk-Site-Request": []string{string(b)}}, body)
	if err != nil {
		return ans, err
	}
	defer res.Body.Close()
	err = json.NewDecoder(res.Body).Decode(&ans)
	return
}
