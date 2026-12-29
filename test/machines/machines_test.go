package machines

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	install = "curl -fsSL https://github.com/getlynk/lynk/releases/latest/download/install | sh"
	hubName = "attic.tail0test.ts.net"
)

func TestMachines(t *testing.T) {
	if os.Getenv("LYNK_MACHINES") == "" {
		t.Skip("set LYNK_MACHINES=1 to start two machines in Docker")
	}
	w := newWorld(t)
	one, two := w.machine("attic", "debian"), w.machine("cellar", "fedora")
	for _, part := range []struct {
		name string
		walk func(one, two *machine)
	}{
		{"first", first}, {"second", second}, {"use", use}, {"hooks", hooks}, {"reboot", reboot}, {"update", update}, {"trouble", trouble}, {"hub", hub}, {"third", third}, {"away", away}, {"moved", moved}, {"lost", lost}, {"leave", leave},
	} {
		start := time.Now()
		if !t.Run(part.name, func(t *testing.T) { // what fails in a part ends that part
			before := w.t
			w.t = t
			defer func() { w.t = before }()
			part.walk(one, two)
		}) {
			t.FailNow() // the next part would start from something half done
		}
		t.Logf("%s took %s", part.name, time.Since(start).Round(time.Second))
	}
}

// answer goes through the checklist like a person: Enter for every step, and GitHub later. It gives the last page of text
// and how many questions there were.
func (t *terminal) answer(special map[string]func()) (string, int) {
	t.m.t.Helper()
	questions := 0
	for {
		text := t.expect(`\[Y/n\] $|leave it for later\. $|password for sam: $|\$ $`, 5*time.Minute)
		if strings.HasSuffix(text, "$ ") {
			return text, questions
		}
		if strings.HasSuffix(text, "password for sam: ") {
			t.send("sam\n")
			continue
		}
		questions++
		names := regexp.MustCompile(`(?m)^(\S.*?) — `).FindAllStringSubmatch(text, -1)
		name := ""
		if len(names) > 0 {
			name = names[len(names)-1][1]
		}
		if f := special[name]; f != nil {
			f()
		} else {
			t.send("\n")
		}
	}
}

// enableHTTPS is the switch on Tailscale's admin page, in a browser somewhere.
func (w *world) enableHTTPS() {
	w.docker("exec", prefix+"attic", "curl", "-fsS", "https://login.tailscale.com/admin/dns/https")
}

// converter puts a small image where LYNK looks for its document converter, which is no part of this walk.
func (m *machine) converter() {
	m.root("docker pull -q busybox && for v in 0 1 2 3 4; do docker tag busybox ghcr.io/getlynk/lynk-convert:v0.1.$v; done; pkill docker-buildx || true") // it had begun to build the real one
}

func first(one, _ *machine) {
	t := one.t
	start := time.Now()
	term := one.terminal()
	term.send(install + "\n")
	term.expect(`always on\?.*\[Y/n\] $`, time.Minute)
	term.send("yes it is\n")
	term.expect(`Type y or n(?s:.*)\[Y/n\] $`, 5*time.Second)
	term.send("\n")
	term.expect(`may an agent look into it\?.*\[Y/n\] $`, 5*time.Second)
	term.send("\n")
	term.expect(`tailscale — (?s:.*)Run it now\? \[Y/n\] $`, 5*time.Second)
	term.send("\x03")
	term.expect(`Stopped\. Go on with: /home/sam/\.local/bin/lynk machine setup(?s:.*)\$ $`, 3*time.Second)

	// In a new window, which is then closed in the middle.
	term.close()
	term = one.terminal()
	term.send("lynk machine setup\n")
	term.expect(`tailscale — (?s:.*)Run it now\? \[Y/n\] $`, 5*time.Second)
	term.send("\n")
	term.expect(`sign-in — (?s:.*)Run it now\? \[Y/n\] $`, time.Minute)
	term.close()
	one.stop()
	one.start()

	term = one.terminal()
	term.send("lynk machine setup\n")
	text, questions := term.answer(map[string]func(){
		"HTTPS":  func() { one.enableHTTPS(); term.send("\n") },
		"GitHub": func() { term.send("n\n") },
	})
	t.Logf("the first machine took %s and %d more questions", time.Since(start).Round(time.Second), questions)
	for _, want := range []string{"done   Docker engine", "done   lynk\n", "done   lynk-gateway", "to do  GitHub", "Only this computer has your settings, keys and artifacts", install + " -s -- join " + hubName, "The page is at https://" + hubName + ":8445"} {
		if !strings.Contains(strings.ReplaceAll(text, "\n-s -- join", "-s -- join"), want) {
			t.Errorf("the end of the setup lacks %q:\n%s", want, text[max(0, len(text)-2500):])
		}
	}
	term.close()
	one.converter()

	// Again without a terminal: nothing is asked, nothing changes.
	id := one.do(0, "sha256sum ~/.config/lynk/node.json")
	if out := one.do(3, "lynk machine setup </dev/null"); strings.Contains(out, "[Y/n]") {
		t.Fatal(out)
	}
	if id != one.do(0, "sha256sum ~/.config/lynk/node.json") {
		t.Fatal("a second setup made a new network")
	}
	one.do(0, `[ -z "$(ls -d ~/.local/bin/.lynk* 2>/dev/null)" ]`) // the installer cleans up

	// What the page says to somebody with one machine.
	one.until("the page", 30*time.Second, func() bool {
		out, _ := one.sh("curl -fsS https://" + hubName + ":8445/api/state")
		return strings.Contains(out, "Only this machine has your settings")
	})
	// One machine is enough to work with, and says what it lacks.
	one.do(0, "echo 'Checks that one machine alone can run a job. It reads and writes nothing. If it fails, look at the output and repair the placement.' > r.md; lynk cron add early --when @daily --readme r.md -- true && lynk cron run early && lynk cron rm early")
	if out := one.do(1, "lynk admin backup"); !strings.Contains(out, "a backup needs a second machine") {
		t.Fatal(out)
	}
}

func second(one, two *machine) {
	t := two.t
	join := func(hub string) *terminal {
		term := two.terminal()
		term.send(install + " -s -- join " + hub + "\n")
		return term
	}
	start := time.Now()
	term := join("attik")
	if text, _ := term.answer(nil); !strings.Contains(text, "there is no attik in this Tailscale network") {
		t.Fatal(text)
	}
	one.docker("pause", one.at())
	term.send("lynk machine join attic\n")
	text, _ := term.answer(nil)
	one.docker("unpause", one.at())
	if !strings.Contains(text, "attic does not answer. Turn it on") {
		t.Fatal(text)
	}
	term.close()

	// The line as the page shows it. The hub falls asleep during the steps.
	term = join(hubName)
	text, questions := term.answer(map[string]func(){
		"GitHub":        func() { term.send("n\n") },
		"Docker engine": func() { one.docker("pause", one.at()); term.send("\n") },
	})
	one.docker("unpause", one.at())
	if !strings.Contains(text, "to do  network identity — attic does not answer") {
		t.Fatal(text)
	}
	term.send("lynk machine setup\n")
	text, more := term.answer(map[string]func(){"GitHub": func() { term.send("n\n") }})
	for _, want := range []string{"done   reach attic", "done   T3 link to attic", "done   network identity", "The page is at https://" + hubName + ":8445"} {
		if !strings.Contains(text, want) {
			t.Errorf("the end of the setup lacks %q:\n%s", want, text[max(0, len(text)-2500):])
		}
	}
	term.close()
	t.Logf("the second machine took %s and %d questions", time.Since(start).Round(time.Second), questions+more)
	two.converter()
	two.do(3, install+" -s -- join "+hubName+" --yes") // twice is once
	for _, m := range []*machine{one, two} {
		m.root("touch /home/sam/.t3/userdata/signed-in") // somebody signed an agent in
	}
	for _, m := range []*machine{one, two} {
		if out := m.do(3, "lynk machine doctor"); strings.Count(out, "to do") != 2 || strings.Count(out, "GitHub") != 2 {
			t.Fatal(out)
		}
	}
	if out := two.do(3, "lynk admin status"); !strings.Contains(out, "To fix") || !strings.Contains(out, "lynk running") || !strings.Contains(out, "Hub attic · here cellar") {
		t.Fatal(out)
	}
}

func use(one, two *machine) {
	t := one.t
	two.do(0, `mkdir -p hello app && echo one > hello/index.html
printf 'FROM busybox\nRUN mkdir /www && echo app > /www/index.html\nEXPOSE 8080\nSTOPSIGNAL KILL\nCMD ["httpd","-f","-p","8080","-h","/www"]\n' > app/Dockerfile
echo 'This job writes the date into a file in the home folder every minute, so that somebody can see that the scheduler is alive. It fails only when the disk is full.' > beat.md`)
	two.do(0, "lynk site publish hello ~/hello --on cellar && [ $(curl -fsS https://cellar.tail0test.ts.net:8500/) = one ]")
	two.do(0, "echo two > hello/index.html && lynk site publish hello ~/hello && [ $(curl -fsS https://cellar.tail0test.ts.net:8500/) = two ]")
	two.do(0, "lynk site publish app ~/app --on cellar && [ $(curl -fsS https://cellar.tail0test.ts.net:8501/) = app ]")
	two.do(0, "lynk site publish up ~/app --on attic && [ $(curl -fsS https://"+hubName+":8500/) = app ]")
	two.do(0, `lynk cron add beat --on cellar --when '* * * * *' --readme beat.md -- 'date +%s >> $HOME/beat; sleep 12; echo done >> $HOME/beat' && lynk cron run beat`)
	one.until("the end of the run", 20*time.Second, func() bool { return strings.Contains(one.do(0, "lynk cron show beat"), "exit 0") })
	if out := one.do(0, "lynk site list"); strings.Count(out, "live") != 3 {
		t.Fatal(out)
	}

	// A project on both, and a key for it that is given on one.
	two.do(0, "lynk project add https://github.com/you/shop")
	for _, m := range []*machine{one, two} {
		m.until("the project on "+m.name, time.Minute, func() bool { _, code := m.sh("test -f ~/code/shop/README.md"); return code == 0 })
	}
	two.do(0, "cd ~/code/shop && echo DEMO_KEY=from-cellar > .env && lynk env share DEMO_KEY")
	one.do(0, "cd ~/code/shop && lynk project ready && grep -q '^DEMO_KEY=.*from-cellar' .env")
}

// deliver sends what a service on the internet would send, signed, and gives the answer.
func (m *machine) deliver(address, id, body string) string {
	m.t.Helper()
	raw, err := os.ReadFile(filepath.Join(m.dir, "hook-secret"))
	if err != nil {
		m.t.Fatal(err)
	}
	key, _ := base64.StdEncoding.DecodeString(string(raw))
	stamp := fmt.Sprint(time.Now().Unix())
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + stamp + "." + body))
	out, _ := m.sh(fmt.Sprintf(`curl -sS -m 10 -o /dev/null -w '%%{http_code}' -H 'webhook-id: %s' -H 'webhook-timestamp: %s' -H 'webhook-signature: v1,%s' --data-binary '%s' %s`,
		id, stamp, base64.StdEncoding.EncodeToString(mac.Sum(nil)), body, address))
	return out
}

const hookURL = "https://cellar.tail0test.ts.net:8446/"
const arrive = hookURL + "arrive"

// arrives checks that a delivery still gets through, and that its command runs once.
func arrives(from, to *machine, address string) {
	from.t.Helper()
	id := fmt.Sprint("event-", time.Now().UnixNano())
	from.until("a delivery to "+address, 90*time.Second, func() bool { return from.deliver(address, id, `{"kind":"crash","id":"`+id+`"}`) == "202" })
	to.until("its command", 30*time.Second, func() bool { return strings.TrimSpace(to.do(0, "grep -c "+id+" ~/arrived; true")) == "1" })
	if got := from.deliver(address, id, `{"kind":"crash","id":"`+id+`"}`); got != "202" {
		from.t.Fatal("a repeat got", got)
	}
}

// hooks takes deliveries by every way in, and lets one start an agent whose work a second one looks at.
func hooks(one, two *machine) {
	t := one.t
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	secret := base64.StdEncoding.EncodeToString(key)
	one.write("hook-secret", []byte(secret))
	two.do(0, `rm -f ~/arrived; echo 'When a crash arrives, this writes the body into a file in the home folder, so that somebody can see that it came. It fails only when the disk is full.' > arrive.md`)
	if out, code := two.shInput(`lynk hook add arrive --on cellar --verify standard --only kind=crash --secret-file - --readme arrive.md -- 'cat >> $HOME/arrived; echo >> $HOME/arrived'`, secret); code != 0 {
		t.Fatalf("add arrive: exit %d: %s", code, out)
	}
	arrives(one, two, arrive)
	for _, kind := range []string{"other", "crash"} {
		if got := one.deliver(arrive, "id-"+kind, `{"kind":"`+kind+`"}`); got != "202" {
			t.Fatal(kind, got)
		}
	}
	if out := one.do(0, "curl -sS -o /dev/null -w '%{http_code}' -d '{\"kind\":\"crash\"}' "+arrive); out != "404" {
		t.Fatal("without a signature:", out)
	}
	one.until("what was refused and left out", 20*time.Second, func() bool {
		return regexp.MustCompile(`[1-9]\d* refused  1 left out`).MatchString(one.do(0, "lynk hook show arrive"))
	})
	if out := two.do(0, "cat ~/arrived"); strings.Contains(out, "other") || strings.Count(out, "crash") != 2 {
		t.Fatal(out)
	}

	// Funnel: not before somebody said yes, never a port that is used, and closed again afterwards.
	const public = "https://" + hubName
	status := func(address string) string {
		out, _ := two.sh("curl -sS -m 3 -o /dev/null -w '%{http_code}' " + address + " 2>/dev/null")
		return out
	}
	if out := two.do(3, "lynk hook public arrive"); !strings.Contains(out, "https://login.tailscale.com/f/funnel") {
		t.Fatal(out)
	}
	if out := two.do(0, "lynk hook show arrive"); !strings.Contains(out, arrive) || strings.Contains(out, "via: funnel") {
		t.Fatal(out)
	}
	two.do(0, "curl -fsS https://login.tailscale.com/f/funnel")
	one.root(`echo '{"TCP":{"443":{"HTTPS":true}}}' > /run/tailscale/serve.json`)
	two.until("the permission", 20*time.Second, func() bool {
		out, code := two.sh("lynk hook public arrive")
		return code == 0 && strings.Contains(out, public+":10000/arrive")
	})
	arrives(two, two, public+":10000/arrive")
	if got := status(public + "/arrive"); got != "000" {
		t.Fatal("443 was opened:", got)
	}
	two.do(0, "lynk hook private arrive")
	two.until("the end of Funnel", 20*time.Second, func() bool { return status(public+":10000/arrive") == "000" })
	one.root("rm /run/tailscale/serve.json")
	two.do(0, "lynk hook public arrive")
	arrives(two, two, public+"/arrive")
	arrives(one, two, arrive)
	for _, path := range []string{"/", "/arrive", "/other", "/api"} { // a wrong name and a wrong proof look the same
		if out := two.do(0, "curl -sS -o /dev/null -w '%{http_code}' -d x "+public+path); out != "404" {
			t.Fatal(path, out)
		}
	}
	one.do(0, "pkill -9 -f '[a]dmin gateway'")
	arrives(two, two, public+"/arrive")
	two.do(0, "lynk hook private arrive")
	two.until("the end of Funnel", 20*time.Second, func() bool { return status(public+"/arrive") == "000" })

	// Hold the first command while three more wait. Only the runner gets SIGTERM.
	two.do(0, `rm -f ~/release ~/queue
lynk hook set arrive --command 'echo "start $LYNK_HOOK_ID" >> ~/queue
while [ ! -f ~/release ]; do sleep 0.1; done
echo "end $LYNK_HOOK_ID" >> ~/queue'`)
	var want string
	for _, id := range []string{"a", "b", "c", "d"} {
		if got := one.deliver(arrive, id, `{"kind":"crash"}`); got != "202" {
			t.Fatal(id, got)
		}
		want += "start " + id + "\nend " + id + "\n"
	}
	two.until("one running and three waiting", 20*time.Second, func() bool {
		return strings.Contains(two.do(0, "lynk hook list"), "3 waiting  running") && two.do(0, "cat ~/queue 2>/dev/null; true") == "start a\n"
	})
	start := time.Now()
	two.do(0, "pkill -TERM -f '[a]dmin hook-run arrive$' && touch ~/release")
	two.until("all four commands after SIGTERM", 70*time.Second, func() bool {
		return strings.Contains(two.do(0, "lynk hook list"), "0 waiting  last exit 0") && strings.Contains(two.do(0, "cat ~/queue"), "end d")
	})
	if got := two.do(0, "cat ~/queue"); got != want {
		t.Fatal(got)
	}
	t.Logf("all four deliveries finished %s after SIGTERM", time.Since(start).Round(time.Millisecond))
	turns(one, two, secret)

	// A crash starts an agent, once. When it is done, another one starts from its commit.
	two.do(0, `echo 'Fix it.' > fix.md; echo 'Look at it.' > look.md
echo 'When an agent is done, this starts another one that looks at what it left. It needs T3 Code. When it fails, start the review by hand from the same work.' > review.md
lynk hook add review --json --on cellar --readme review.md -- 'key=$(sed "s/.*\"key\":\"\([^\"]*\)\".*/\1/"); lynk work add review/$key --project shop --from $key --isolated --prompt $HOME/look.md' &&
lynk hook set arrive --command 'lynk work add fix-1 --project shop --isolated --then review --prompt $HOME/fix.md'`)
	for _, id := range []string{"crash-1", "crash-2"} {
		if got := one.deliver(arrive, id, `{"kind":"crash"}`); got != "202" {
			t.Fatal(id, got)
		}
	}
	task := func(key string) (w struct{ Commit, Base, Status, Machine, Folder string }) {
		out, _ := one.sh("lynk work show " + key + " --json 2>/dev/null")
		_ = json.Unmarshal([]byte(out), &w)
		return w
	}
	// Show asks the worker directly. The hub updates the list once a minute.
	one.until("both agents to finish on the hub", 3*time.Minute, func() bool {
		return strings.Count(one.do(0, "lynk work list"), "completed") == 2
	})
	fix, review := task("fix-1"), task("review/fix-1")
	if fix.Status != "completed" || review.Status != "completed" || fix.Commit == "" || review.Commit == "" || review.Base != fix.Commit || review.Commit == fix.Commit || review.Machine != fix.Machine {
		t.Fatal(fix, review)
	}
	worker := one
	if review.Machine == two.name {
		worker = two
	}
	// The stand-in has already added its review commit. HEAD^ is what it started with.
	inReview := "cd " + quote(review.Folder) + " && "
	if log := worker.do(0, inReview+"git log --format=%H HEAD^"); log != fix.Commit+"\n"+fix.Base+"\n" {
		t.Fatal("unexpected review history", log)
	}
	if worker.do(0, inReview+"git rev-parse before") != fix.Base+"\n" || !strings.Contains(worker.do(0, inReview+"git diff before"), "\n+fix-1\n") {
		t.Fatal("the review cannot see the fix against its base")
	}
	if out := one.do(0, "lynk hook show arrive"); strings.Count(out, "exit 0") < 2 || strings.Contains(out, "exit 1") {
		t.Fatal(out)
	}
	one.do(0, "lynk work rm review/fix-1 && lynk work rm fix-1 && lynk hook rm review")
	for _, m := range []*machine{one, two} {
		if out := m.do(0, "ls ~/.local/share/lynk/work 2>/dev/null; true"); out != "" {
			t.Fatal("left behind:", out)
		}
	}
	two.do(0, `lynk hook set arrive --command 'cat >> $HOME/arrived; echo >> $HOME/arrived'`)
	arrives(one, two, arrive)
}

// Fill the four places, then let only the first runner finish a command.
// The fifth hook must get a turn while all four others still have work.
func turns(from, to *machine, secret string) {
	names := []string{"turn1", "turn2", "turn3", "turn4", "turn5"}
	to.do(0, "rm -f ~/turns ~/go-turn{1..5}")
	for _, name := range names {
		line := `echo "$LYNK_HOOK_ID" >> ~/turns; while [ ! -f ~/go-` + name + ` ]; do sleep 0.1; done`
		if out, code := to.shInput("lynk hook add "+name+" --on cellar --readme arrive.md --secret-file - -- "+quote(line), secret); code != 0 {
			to.t.Fatal(name, code, out)
		}
		for _, id := range []string{name + "-1", name + "-2", name + "-3"} {
			if got := from.deliver(hookURL+name, id, `{}`); got != "202" {
				to.t.Fatal(id, got)
			}
		}
	}
	to.until("four busy hooks and a fifth waiting", 20*time.Second, func() bool {
		list := to.do(0, "lynk hook list")
		return strings.Count(list, "2 waiting  running") == 4 && strings.Contains(list, hookURL+"turn5  3 waiting")
	})
	to.do(0, "touch ~/go-turn1")
	to.until("the fifth hook to run", 20*time.Second, func() bool {
		return strings.Contains(to.do(0, "cat ~/turns"), "turn5-1")
	})
	got := to.do(0, "cat ~/turns")
	to.t.Log("runs when the fifth hook started", strings.Fields(got))
	if strings.Contains(got, "-3\n") {
		to.t.Fatal("a queue emptied before the fifth hook ran", got)
	}
	to.do(0, "touch ~/go-turn{2..5}")
	to.until("all five queues to finish", 20*time.Second, func() bool {
		return strings.Count(to.do(0, "lynk hook list | grep '^turn'"), "0 waiting  last exit 0") == len(names)
	})
	to.do(0, `test "$(sort -u ~/turns | wc -l)" = 15 && test "$(wc -l < ~/turns)" = 15`)
	to.do(0, "set -e; for name in turn{1..5}; do lynk hook rm $name; done")
}

type look struct {
	Looks map[string]struct {
		Away    bool
		Version string
	}
	Hub string
}

func (m *machine) list() (l look) {
	out, _ := m.sh("lynk machine list --json")
	_ = json.Unmarshal([]byte(out), &l)
	return l
}

// well waits until both see each other and everything that was published answers.
func well(one, two *machine) {
	one.t.Helper()
	start := time.Now()
	one.until("both machines to see each other", time.Minute, func() bool {
		for _, m := range []*machine{one, two} {
			l := m.list()
			if len(l.Looks) < 2 || l.Looks["attic"].Away || l.Looks["cellar"].Away || l.Looks["attic"].Version == "" || l.Looks["cellar"].Version == "" {
				return false
			}
		}
		return true
	})
	for _, address := range []string{"https://cellar.tail0test.ts.net:8500", "https://cellar.tail0test.ts.net:8501", "https://" + hubName + ":8500"} {
		one.until(address, 90*time.Second, func() bool { _, code := one.sh("curl -fsS -m 3 " + address); return code == 0 })
	}
	one.t.Logf("all is well after %s", time.Since(start).Round(time.Second))
}

func reboot(one, two *machine) {
	for _, order := range [][]*machine{{one}, {two}, {one, two}, {two, one}} { // which starts last
		names := ""
		for _, m := range order {
			m.stop()
			names += " " + m.name
		}
		for _, m := range order {
			m.start()
		}
		one.t.Logf("restarted%s", names)
		well(one, two)
		arrives(one, two, arrive)
	}
}

// traffic asks an address again and again from a machine until the test wants to know how many answers were missing.
func (m *machine) traffic(address string) (stop func() (asked, missed int)) {
	m.t.Helper()
	m.do(0, `rm -f ~/quiet; cat > ~/traffic.sh <<'END'
n=0; bad=0
while [ ! -e ~/quiet ]; do n=$((n+1)); curl -fsS -o /dev/null -m 5 "$1" 2>/dev/null || bad=$((bad+1)); sleep 0.05; done
echo $n $bad
END
setsid sh ~/traffic.sh `+address+` > ~/traffic.out 2>&1 < /dev/null &`)
	return func() (asked, missed int) {
		m.t.Helper()
		_, _ = fmt.Sscan(m.do(0, "touch ~/quiet; while [ ! -s ~/traffic.out ]; do sleep 0.1; done; cat ~/traffic.out"), &asked, &missed)
		if asked < 10 {
			m.t.Fatal("no traffic")
		}
		return asked, missed
	}
}
func (m *machine) version(want string) {
	m.t.Helper()
	if out := m.do(0, "lynk --version"); strings.TrimSpace(out) != "lynk "+want {
		m.t.Fatalf("%s has %s, not %s", m.name, out, want)
	}
}

// beat starts the cron, runs something, and checks that this run came to its end.
func (m *machine) beat(during func()) {
	m.t.Helper()
	// A cron never runs twice at once, so wait for a scheduled run that is busy.
	m.until("no run", 30*time.Second, func() bool { return !strings.HasPrefix(m.do(0, "lynk cron show beat"), "running") })
	m.do(0, "rm -f ~/beat; setsid lynk cron run beat > /dev/null 2>&1 < /dev/null &")
	m.until("the cron to start", 20*time.Second, func() bool { _, code := m.sh("grep -q . ~/beat"); return code == 0 })
	during()
	m.until("the cron that ran meanwhile", 40*time.Second, func() bool { _, code := m.sh("grep -q done ~/beat"); return code == 0 })
	m.until("its good end", 20*time.Second, func() bool { return strings.HasPrefix(m.do(0, "lynk cron show beat"), "exit 0") }) // the newest run
}

func update(one, two *machine) {
	t := one.t
	const address = "https://cellar.tail0test.ts.net:8500"
	for _, m := range []*machine{one, two} { // when this part runs again
		if v := m.do(0, "lynk --version"); !strings.Contains(v, "v0.1.0") {
			m.do(0, strings.Replace(install, "| sh", "| LYNK_VERSION=v0.1.0 LYNK_SETUP=no sh", 1)+" && rm -f ~/.local/bin/lynk.previous && lynk machine doctor --fix; true")
		}
	}
	well(one, two)
	// The daemon alone restarts: nobody notices.
	stop := one.traffic(address)
	two.beat(func() { two.do(0, "systemctl --user restart lynk; sleep 1; systemctl --user restart lynk") })
	if asked, missed := stop(); missed > 0 {
		t.Errorf("%d of %d requests failed while the daemon restarted", missed, asked)
	}

	one.latest(one.next("v0.1.1", ""))
	stop = one.traffic(address)
	// A publish that is busy holds the update of its machine back, and is not disturbed.
	two.do(0, `[ -f ~/before ] || cp ~/app/Dockerfile ~/before
echo "RUN echo $(date) && sleep 15 && echo new > /www/index.html" > ~/slow; sed '/^RUN/r '$HOME/slow ~/before > ~/app/Dockerfile
setsid sh -c 'lynk site publish app ~/app; echo exit $?' > ~/publish.out 2>&1 < /dev/null &`)
	two.until("the build", 20*time.Second, func() bool { _, code := two.sh("pgrep -f 'docker.*build'"); return code == 0 })
	t.Log(one.do(0, "lynk admin update --all"))
	two.do(0, "grep -q '^exit 0' ~/publish.out")
	two.do(0, "[ $(curl -fsS https://cellar.tail0test.ts.net:8501/) = new ]")
	one.version("v0.1.1")
	two.version("v0.1.1")
	// A cron that runs is no reason to wait. It goes on through the update.
	two.do(0, "lynk admin update --back")
	two.beat(func() { t.Log(one.do(0, "lynk admin update --all")) })
	asked, missed := stop()
	t.Logf("%d of %d requests failed during the updates", missed, asked)
	one.version("v0.1.1")
	two.version("v0.1.1")
	well(one, two)

	// A version whose daemon does not start.
	main, err := os.ReadFile("../../cmd/lynk/main.go")
	if err != nil {
		t.Fatal(err)
	}
	const start = "	d := node.NewDaemon(c.Node)\n"
	one.latest(one.next("v0.1.2", strings.Replace(string(main), start, "	if true {\n		return cli.Exit(1)\n	}\n"+start, 1)))
	out := two.do(1, "lynk admin update")
	if !strings.Contains(out, "restored the previous program") {
		t.Fatal(out)
	}
	t.Log(out)
	two.version("v0.1.1")
	well(one, two)

	t.Log(two.do(0, "lynk admin update --back"))
	two.version("v0.1.0")
	well(one, two)
	one.latest("v0.1.1")
	two.do(0, "lynk admin update")
	two.version("v0.1.1")

	// The worker is killed while it checks the new version: the next start goes back.
	one.latest(one.next("v0.1.3", ""))
	t.Log(two.do(1, "lynk admin update & until [ -e ~/.local/bin/lynk.pending ]; do sleep 0.05; done; sleep 0.3; pkill -9 -f [u]pdate-worker; wait $!"))
	two.version("v0.1.1")
	two.do(0, "[ ! -e ~/.local/bin/lynk.pending ]")
	one.until("the services follow by themselves", 90*time.Second, func() bool { // asked from attic: on cellar the answer is about the program that asks
		gateway, _ := two.sh("cat ~/.local/state/lynk/gateway-version")
		return gateway == "v0.1.1" && one.list().Looks[two.name].Version == "v0.1.1"
	})
	well(one, two)

	// The install line over an older version. The services run the new one afterwards.
	term := two.terminal()
	term.send(install + "\n")
	term.answer(map[string]func(){"GitHub": func() { term.send("n\n") }})
	term.close()
	runs(two, "v0.1.3")
	one.do(0, "lynk admin update")
	runs(one, "v0.1.3")
	well(one, two)
	arrives(one, two, arrive)
}

// runs checks the program and both services.
func runs(m *machine, version string) {
	m.t.Helper()
	m.version(version)
	m.until(version+" in both services", 20*time.Second, func() bool {
		gateway, _ := m.sh("cat ~/.local/state/lynk/gateway-version")
		return gateway == version && m.list().Looks[m.name].Version == version
	})
}

// skewed is a daemon whose clock is wrong: Go's own clock with an offset, from some time after its start.
func (w *world) skewed(version string, by, after time.Duration) string {
	w.t.Helper()
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		w.t.Fatal(err)
	}
	// Through a link, because Go replaces nothing in its module folder, and a downloaded Go is in there.
	link := filepath.Join(w.dir, "go")
	if err := os.Symlink(strings.TrimSpace(string(root)), link); err != nil && !os.IsExist(err) {
		w.t.Fatal(err)
	}
	at := filepath.Join(link, "src/time/time.go")
	source, err := os.ReadFile(at)
	if err != nil {
		w.t.Fatal(err)
	}
	text := string(source)
	for _, r := range []struct {
		from, to string
		times    int
	}{
		{"	mono -= startNano\n", "	mono = skew(mono - startNano)\n	if mono != monoBefore {\n		sec += " + fmt.Sprint(int(by.Seconds())) + "\n	}\n", 1},
		{"	sec, nsec, mono := runtimeNow()\n", "	sec, nsec, mono := runtimeNow()\n	monoBefore := mono - startNano\n", 1},
		{"runtimeNano()-startNano", "skew(runtimeNano()-startNano)", 2},
	} {
		if strings.Count(text, r.from) != r.times {
			w.t.Fatalf("this Go has another clock: %q", r.from)
		}
		text = strings.ReplaceAll(text, r.from, r.to)
	}
	text += fmt.Sprintf("\nfunc skew(mono int64) int64 {\n	if mono >= %d {\n		mono += %d\n	}\n	return mono\n}\n", after, by)
	b, _ := json.Marshal(map[string]any{"Replace": map[string]string{at: w.write("skew/time.go", []byte(text))}})
	out := filepath.Join(w.dir, "skew/lynk")
	cmd := exec.Command(filepath.Join(link, "bin/go"), "build", "-overlay", w.write("skew/overlay.json", b), "-ldflags", "-X github.com/getlynk/lynk/internal/node.Version="+version, "-o", out, "../../cmd/lynk")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOROOT="+link, "GOTOOLCHAIN=local")
	if text, err := cmd.CombinedOutput(); err != nil {
		w.t.Fatalf("%s: %s", err, text)
	}
	return out
}

// wear puts another daemon in place of the installed one.
func (m *machine) wear(program string) {
	m.t.Helper()
	m.docker("cp", program, m.at()+":/skewed")
	m.do(0, "cp ~/.local/bin/lynk ~/right && cp /skewed ~/.local/bin/.new && mv ~/.local/bin/.new ~/.local/bin/lynk && systemctl --user restart lynk")
}
func (m *machine) unwear() {
	m.t.Helper()
	m.do(0, "mv ~/right ~/.local/bin/lynk && systemctl --user restart lynk")
}
func (m *machine) installed() string {
	m.t.Helper()
	return strings.TrimPrefix(strings.TrimSpace(m.do(0, "lynk --version")), "lynk ")
}

func trouble(one, two *machine) {
	t := one.t
	// The network between them is cut. What runs goes on, and a change says why it can't be made.
	two.root("touch /run/tailscale/cut")
	two.until("the cut", 10*time.Second, func() bool { _, code := two.sh("curl -sS -m 1 https://" + hubName + ":8445/"); return code != 0 })
	two.beat(func() {
		if out := two.do(1, "lynk cron stop beat"); !strings.Contains(out, "What is set up already keeps running") {
			t.Fatal(out)
		}
		if out := two.do(0, "lynk machine list && lynk cron list && curl -fsS https://cellar.tail0test.ts.net:8500/"); !strings.Contains(out, "away") {
			t.Fatal(out)
		}
	})
	two.root("rm /run/tailscale/cut")
	well(one, two)

	// The clock of one is wrong by ten minutes.
	two.wear(two.skewed(two.installed(), 10*time.Minute, 0))
	well(one, two)
	if out := one.do(3, "lynk machine doctor"); !strings.Contains(out, "to do  clock with cellar — turn on automatic time") {
		t.Fatal(out)
	}
	two.do(0, "lynk machine set cellar --about skewed")
	two.unwear()
	well(one, two)

	// The hub's disk is full: a small one in place of the home folder's.
	const units = "lynk lynk-gateway"
	const session = "systemctl %s user@$(id -u sam).service; "
	one.root(fmt.Sprintf(session, "stop") + "mkdir -p /small && mount -t tmpfs -o size=700m,mode=700 tmpfs /small && cp -a /home/sam/. /small/ && chown sam:sam /small && mount --bind /small /home/sam; " + fmt.Sprintf(session, "start"))
	well(one, two)
	one.do(1, "cat /dev/zero > ~/full")
	before := one.do(0, "lynk admin history | head -1")
	out := two.do(1, "lynk machine set cellar --about 'on a full disk'")
	t.Log(out)
	if !strings.Contains(out, "The disk of the hub attic is full") {
		t.Errorf("this does not say that the disk is full: %s", out)
	}
	if out := one.do(3, "lynk machine doctor attic"); !strings.Contains(out, "to do  disk") {
		t.Error(out)
	}
	one.do(0, "systemctl --user restart "+units) // and still it comes back
	well(one, two)
	if after := one.do(0, "lynk admin history | head -1"); after != before {
		t.Errorf("half a change was kept: %s then %s", before, after)
	}
	one.do(0, "rm ~/full && lynk machine set cellar --about 'after a full disk'")
	one.root(fmt.Sprintf(session, "stop") + "umount /home/sam && cp -a /small/. /home/sam/ && umount /small; " + fmt.Sprintf(session, "start"))
	well(one, two)
}

func hub(one, two *machine) {
	t := one.t
	is := func(m *machine) {
		t.Helper()
		one.until("the hub on "+m.name, 2*time.Minute, func() bool { return one.list().Hub == m.name && two.list().Hub == m.name })
		well(one, two)
		arrives(one, two, arrive)
		for _, x := range []*machine{one, two} {
			x.do(0, "lynk machine set "+x.name+" --about 'hub on "+m.name+"'")
			x.until("the page", 30*time.Second, func() bool {
				_, code := one.sh("lynk machine show && curl -sS -o /dev/null https://" + m.name + ".tail0test.ts.net:8445/")
				return code == 0
			})
		}
	}
	t.Log(one.do(0, "lynk admin hub cellar"))
	is(two)
	t.Log(one.do(0, "lynk admin hub attic"))
	is(one)
}

// third is a computer that makes a network of its own by mistake, moves over, is removed and comes back.
func third(one, two *machine) {
	t := one.t
	three := one.fresh("loft", "debian")
	setup := func(line string) string {
		term := three.terminal()
		defer term.close()
		term.send(line + "\n")
		text, _ := term.answer(map[string]func(){"GitHub": func() { term.send("n\n") }})
		return text
	}
	three.do(0, "mkdir -p ~/.claude && echo mine > ~/.claude/CLAUDE.md")
	if text := setup(install); !strings.Contains(text, "The page is at https://loft.tail0test.ts.net:8445") {
		t.Fatal(text)
	}
	three.converter()
	if text := setup("lynk machine join attic"); !strings.Contains(text, "--replace") {
		t.Fatal(text)
	}
	if text := setup("lynk machine join attic --replace --name cellar"); !strings.Contains(text, "--name NAME") {
		t.Fatal(text)
	}
	three.do(0, "[ $(lynk machine list --json | grep -c attic) = 0 ]") // it still has its own network
	text := setup("lynk machine join attic --replace")
	if !strings.Contains(text, "Previous network kept in /home/sam/.local/share/old-hub-") || !strings.Contains(text, "The page is at https://"+hubName) {
		t.Fatal(text)
	}
	there := func() {
		t.Helper()
		for _, m := range []*machine{one, two, three} {
			m.until("loft seen by "+m.name, 30*time.Second, func() bool {
				l := m.list()
				return len(l.Looks) == 3 && !l.Looks["loft"].Away && !l.Looks["cellar"].Away
			})
		}
	}
	there()
	one.do(0, "lynk machine rm loft")
	one.until("two machines", 10*time.Second, func() bool { return len(one.list().Looks) == 2 })
	three.until("loft to know", 10*time.Second, func() bool {
		return strings.Contains(three.do(3, "lynk machine doctor"), "loft was removed. lynk machine join "+hubName)
	})
	if text := setup("lynk machine join attic"); !strings.Contains(text, "The page is at https://"+hubName) {
		t.Fatal(text)
	}
	there()

	// It leaves LYNK. Its own instructions are back and nothing runs any more.
	three.do(0, "lynk admin agents --replace; [ -L ~/.claude/CLAUDE.md ]")
	t.Log(three.do(0, "lynk admin uninstall"))
	gone(three)
	three.do(0, "[ $(cat ~/.claude/CLAUDE.md) = mine ]")
	// And comes back on its old data.
	if text := setup(install); !strings.Contains(text, "The page is at https://"+hubName) {
		t.Fatal(text)
	}
	there()
}

// gone checks that nothing of LYNK runs or starts, and that no link to it is left.
func gone(m *machine) {
	m.t.Helper()
	left := ""
	m.until("the end of LYNK on "+m.name, 30*time.Second, func() bool { // a cron that is running may finish
		left = m.do(0, `pgrep -af '[l]ynk admin'; ls ~/.config/systemd/user ~/.config/systemd/user/*.wants 2>/dev/null | grep lynk; ls ~/.local/bin | grep lynk; find ~/.claude ~/.codex ~/.gemini ~/.agents ~/.local/bin -type l -lname '*lynk*' 2>/dev/null; true`)
		return left == "" || !strings.Contains(left, "cron-run")
	})
	if left != "" {
		m.t.Errorf("left on %s:\n%s", m.name, left)
	}
}

// away is a hub that does not answer for five minutes. The clock of the others jumps, so that nobody waits for it.
func away(one, two *machine) {
	t := one.t
	three := &machine{one.world, "loft", "debian"}
	program := one.skewed(two.installed(), 5*time.Minute, 20*time.Second)
	one.stop()
	told := func(m *machine) (told, open int) {
		out, _ := m.sh("cat ~/.local/state/lynk/phone/history.json")
		var h struct {
			Entries []struct{ Title string }
			Open    map[string]bool
		}
		_ = json.Unmarshal([]byte(out), &h)
		for _, e := range h.Entries {
			if e.Title == "The hub attic is away" {
				told++
			}
		}
		if h.Open["hub-away/attic"] {
			open++
		}
		return told, open
	}
	both := func() (all, open int) {
		a, b := told(two)
		c, d := told(three)
		return a + c, b + d
	}
	before, _ := both()
	two.wear(program)
	three.wear(program)
	one.until("a message about the hub", 90*time.Second, func() bool { all, _ := both(); return all > before })
	time.Sleep(35 * time.Second) // the next look of each
	if all, open := both(); all != before+1 || open != 1 {
		t.Errorf("%d messages and %d open, not one", all-before, open)
	}
	one.start()
	one.until("the end of that trouble", 90*time.Second, func() bool { _, open := both(); return open == 0 })
	two.unwear()
	three.unwear()
	well(one, two)
}

// moved loses the new hub in the seconds after a move.
func moved(one, two *machine) {
	t := one.t
	three := &machine{one.world, "loft", "debian"}
	const copies = "~/.local/share/lynk/backups"
	for _, m := range []*machine{one, two, three} { // no copies yet, as in a new network
		m.do(0, "rm -rf "+copies+" ~/.local/share/lynk/backup.json; systemctl --user restart lynk")
	}
	hubIs := func(name string) {
		t.Helper()
		one.until("the hub "+name+" everywhere", 2*time.Minute, func() bool {
			return one.list().Hub == name && two.list().Hub == name && three.list().Hub == name
		})
		well(one, two)
		arrives(one, two, arrive)
	}
	hubIs("attic")

	// Before it has begun its work: the old hub still has everything.
	one.do(0, "lynk admin hub cellar")
	two.docker("kill", two.at())
	out := three.do(1, "lynk admin recover")
	t.Log(out)
	if !strings.Contains(out, "run lynk admin recover --force on attic") || strings.Count(out, "recover") != 1 { // never offered as the next command here
		t.Error("this does not lead to the machine that has the data")
	}
	t.Log(one.do(0, "lynk admin recover --force"))
	three.do(0, "lynk machine set loft --about 'nothing was lost'")
	two.start()
	hubIs("attic")

	// After that, but before the first copy, which can't be made here.
	for _, m := range []*machine{one, three} {
		m.do(0, "rm -rf "+copies+"; touch "+copies)
	}
	one.do(0, "lynk admin hub cellar")
	one.until("attic to step down", time.Minute, func() bool { return one.list().Hub == "cellar" })
	two.docker("kill", two.at())
	out = three.do(1, "lynk admin recover")
	t.Log(out)
	if !strings.Contains(out, "no machine has a checked copy of the hub") || !strings.Contains(out, "If cellar does not come back, its artifacts and the history of the settings are lost") {
		t.Error("this does not say that there is no copy and what is lost")
	}
	two.start()
	hubIs("cellar")

	// With the first copy, which the old hub makes at once.
	for _, m := range []*machine{one, three} {
		m.do(0, "rm "+copies+" && systemctl --user restart lynk")
	}
	one.until("a copy on attic", 3*time.Minute, func() bool { _, code := one.sh("ls " + copies + " | grep -q ^20"); return code == 0 })
	two.docker("kill", two.at())
	t.Log(three.do(0, "lynk admin recover"))
	one.until("the hub on loft", time.Minute, func() bool { return one.list().Hub == "loft" && three.list().Hub == "loft" })
	three.do(0, "lynk machine set loft --about 'the hub now'")
	two.start()
	hubIs("loft")
	three.do(0, "lynk admin hub attic")
	hubIs("attic")
}

func lost(one, two *machine) {
	t := one.t
	// Two sites on it, one with data and a key, have copies on loft.
	one.do(0, `mkdir -p notes && printf 'services:\n  web:\n    image: busybox\n    command: ["sh","-c","[ -e /data/index.html ] || echo empty > /data/index.html; exec httpd -f -p 8080 -h /data"]\n    stop_signal: SIGKILL\n    environment: { NOTES_KEY: "${NOTES_KEY:-none}" }\n    ports: ["8080"]\n    volumes: ["notes:/data"]\nvolumes: { notes: {} }\n' > notes/compose.yaml`)
	one.do(0, "lynk site publish notes ~/notes --on attic --to loft")
	one.do(0, "printf 'NOTES_KEY=made-up\\n' | lynk site env notes -")
	one.do(0, "docker exec $(docker ps -q --filter name=lynk-notes) sh -c 'echo kept > /data/index.html'")
	one.do(0, "lynk site set up --to loft")
	for _, name := range []string{"notes", "up"} { // a first copy may be busy already
		one.until("a copy of "+name, 30*time.Second, func() bool { _, code := one.sh("lynk site backup " + name); return code == 0 })
	}
	// The hub is gone for good, with its disk.
	t.Log(two.do(0, "lynk admin backup --to cellar"))
	last := two.do(0, "lynk admin history | head -1")
	one.docker("rm", "-fv", one.at())
	two.until("the loss", 20*time.Second, func() bool { _, code := two.sh("curl -sS -m 1 https://" + hubName + ":8445/"); return code != 0 })
	t.Log(two.do(0, "lynk admin recover"))
	two.until("the recovered hub", time.Minute, func() bool { return two.list().Hub == "cellar" })
	if out := two.do(0, "lynk admin history"); !strings.Contains(out, strings.TrimSpace(last)) {
		t.Fatal("lost a change:", last, out)
	}
	two.do(0, "lynk machine set cellar --about 'the new hub' && lynk cron run beat && curl -fsS https://cellar.tail0test.ts.net:8501/")
	three := &machine{one.world, "loft", "debian"}
	three.until("the new hub on loft", time.Minute, func() bool { return three.list().Hub == "cellar" })
	three.do(0, "lynk machine set loft --about 'under the new hub'")
	arrives(three, two, arrive)

	// Its sites come back elsewhere, and then it is forgotten.
	out := two.do(1, "lynk machine rm attic")
	t.Log(out, two.do(1, "lynk site move notes cellar"))
	if !strings.Contains(out, "--gone") {
		t.Error("this does not say how to go on")
	}
	t.Log(two.do(0, "lynk site move notes cellar --gone"))
	t.Log(two.do(0, "lynk site move up cellar --gone"))
	list := two.do(0, "lynk site list")
	t.Log(list)
	for name, want := range map[string]string{"notes": "kept", "up": "app"} {
		address := regexp.MustCompile(name + `  (\S+)`).FindStringSubmatch(list)
		if address == nil {
			t.Fatal("no address for ", name)
		}
		two.until(name+" on cellar", time.Minute, func() bool { out, _ := two.sh("curl -fsS " + address[1]); return strings.TrimSpace(out) == want })
	}
	two.do(0, "docker exec $(docker ps -q --filter name=lynk-notes) env | grep -q NOTES_KEY=made-up")
	t.Log(two.do(0, "lynk machine rm attic"))
	three.until("attic to be forgotten", 30*time.Second, func() bool { return len(three.list().Looks) == 2 })
}

// leave takes LYNK off the hub, and puts it back on what stayed.
func leave(one, two *machine) {
	t := two.t
	t.Log(two.do(1, "lynk admin uninstall")) // others need it
	out := two.do(0, "lynk admin uninstall --force")
	t.Log(out)
	gone(two)
	for _, folder := range []string{"/.config/lynk", "/.local/share/lynk", "/.local/state/lynk"} {
		two.do(0, "[ -d ~"+folder+" ]")
		if !strings.Contains(out, folder) {
			t.Errorf("does not name %s", folder)
		}
	}
	term := two.terminal()
	term.send(install + "\n")
	text, _ := term.answer(map[string]func(){"GitHub": func() { term.send("n\n") }})
	term.close()
	if !strings.Contains(text, "The page is at https://cellar.tail0test.ts.net:8445") {
		t.Fatal(text)
	}
	two.until("the site after a new installation", 30*time.Second, func() bool {
		_, code := two.sh("lynk cron show beat && curl -fsS https://cellar.tail0test.ts.net:8501/")
		return code == 0
	})
}
