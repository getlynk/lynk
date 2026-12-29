package web

import (
	"fmt"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"
)

func compared(old, new string) Difference {
	none := func(string) string { return "" }
	return between(parse([]byte(old), none), parse([]byte(new), none))
}

func inOneLine(list []Shown) string {
	var out []string
	for _, s := range list {
		line := ""
		for _, p := range s.Parts {
			line += map[string]string{"del": "[-" + p.Text + "-] ", "ins": "{+" + p.Text + "+} ", "same": p.Text + " "}[p.Kind]
		}
		out = append(out, strings.TrimSpace(line))
	}
	return strings.Join(out, " | ")
}

func TestMarks(t *testing.T) {
	for _, c := range []struct{ name, old, new, list, page string }{
		{"a word", "<p>The oak is 12 m high</p>", "<p>The oak is 14 m high</p>", "The oak is [-12-] {+14+} m high",
			`<p>The oak is <del class="lynk" id="lynk-1">12</del> <ins class="lynk">14</ins> m high</p>`},
		{"through a tag", "<p>It is <b>very</b> old</p>", "<p>It is <b>not very</b> young</p>", "It is {+not+} very [-old-] {+young+}",
			`<p>It is <b><ins class="lynk" id="lynk-1">not</ins> very</b> <del class="lynk" id="lynk-2">old</del> <ins class="lynk">young</ins></p>`},
		{"a cell", "<table><tr><td>Oak<td>12<tr><td>Elm<td>9</table>", "<table><tr><td>Oak<td>14<tr><td>Elm<td>9</table>", "Oak: [-12-] {+14+}",
			`<table><tr><td>Oak<td><del class="lynk" id="lynk-1">12</del> <ins class="lynk">14</ins><tr><td>Elm<td>9</table>`},
		{"a paragraph more", "<p>One</p><p>Three</p>", "<p>One</p><p>Two is <i>new</i> here</p><p>Three</p>", "{+Two is new here+}",
			`<p>One</p><p><ins class="lynk" id="lynk-1">Two is</ins> <i><ins class="lynk">new</ins></i> <ins class="lynk">here</ins></p><p>Three</p>`},
		{"a paragraph less", "<p>One</p><p>Two</p><p>Three</p>", "<p>One</p><p>Three</p>", "[-Two-]",
			`<p>One <del class="lynk lynk-block" id="lynk-1">Two</del></p><p>Three</p>`},
		{"a drawing", `<svg><title>Old</title><text>12</text></svg>`, `<svg><title>New</title><text>14</text></svg>`, "[-12-] {+14+}",
			`<svg data-lynk id="lynk-2"><title>New</title><text><tspan class="lynk" id="lynk-1">14</tspan></text></svg>`},
		{"a row more", "<table><tr><td>Oak<td>12</table>", "<table><tr><td>Oak<td>12<tr><td>Elm<td>9</table><p>x</p>", "{+Elm · 9 · x+}", ""},
		{"a row less", "<table><tr><td>Oak<td>12<tr><td>Elm<td>9<tr><td>Ash<td>7</table>", "<table><tr><td>Oak<td>12<tr><td>Ash<td>7</table>", "[-Elm · 9-]",
			`<table><tr><td>Oak<td>12<tr><td colspan="99"><del class="lynk" id="lynk-1">Elm · 9</del></td></tr><tr><td>Ash<td>7</table>`},
		{"the last row", "<table><tr><td>Oak</tr><tr><td>Elm</tr></table>", "<table><tr><td>Oak</tr></table>", "[-Elm-]", `<table><tr><td>Oak</tr><tr><td colspan="99"><del class="lynk" id="lynk-1">Elm</del></td></tr></table>`},
		{"the first row", "<table><tr><td>Oak</tr><tr><td>Elm</tr></table>", "<table><tr><td>Elm</tr></table>", "[-Oak-]", `<table><tr><td colspan="99"><del class="lynk" id="lynk-1">Oak</del></td></tr><tr><td>Elm</tr></table>`},
		{"in one word", "<p><b>O</b>ak</p>", "<p><b>O</b>ats</p>", "O [-ak-] {+ats+}", `<p><b>O</b><del class="lynk" id="lynk-1">ak</del><ins class="lynk">ats</ins></p>`},
		{"a menu", `<select><option>Mon</select>`, `<select><option>Tue</select>`, "[-Mon-] {+Tue+}", `<select><option>Tue</select>`},
		{"signs", `<p>a &lt;b&gt; c</p>`, `<p>a &amp; c</p>`, "a [-<b>-] {+&+} c", `<p>a <del class="lynk" id="lynk-1">&lt;b&gt;</del> <ins class="lynk">&amp;</ins> c</p>`},
		{"no spaces", `<p>私は猫です</p>`, `<p>私は犬です</p>`, "私は [-猫-] {+犬+} です", `<p>私は<del class="lynk" id="lynk-1">猫</del><ins class="lynk">犬</ins>です</p>`},
		{"nothing", `<p>One</p>`, `<p>One</p>`, "", `<p>One</p>`},
		{"broken", `<p>One</b><td>x`, `<p>Two</b><td>x<`, "[-One-] {+Two+} | [-x-] {+x<+}", ""},
		{"an ending", "<p>One two three four</p><p>Five</p>", "<p>One two</p><p>Five</p>", "One two [-three four-]", `<p>One two <del class="lynk" id="lynk-1">three four</del></p><p>Five</p>`},
		{"a beginning", "<p>So one two</p>", "<p>one two</p>", "[-So-] one two", `<p><del class="lynk" id="lynk-1">So</del> one two</p>`},
	} {
		d := compared(c.old, c.new)
		if got := inOneLine(d.Edits); got != c.list {
			t.Errorf("%s: listed %q, not %q", c.name, got, c.list)
		}
		if c.page != "" && string(d.page) != c.page {
			t.Errorf("%s:\n%s\nnot\n%s", c.name, d.page, c.page)
		}
	}
	d := compared(`<script>const data=[{tree:"Oak",m:12}]</script><style>a{}</style>`, `<script>const data=[{tree:"Oak",m:14}]</script><style>b{}</style>`)
	if inOneLine(d.Code) != `… data=[{tree:"Oak",m: [-12-] {+14+} }]` || !d.Look || len(d.Edits) != 0 {
		t.Errorf("a script and a style: %+v", d)
	}
	if d := compared("<p>"+strings.Repeat("one two three ", 20), "<p>"+strings.Repeat("four five six ", 20)); !d.Rewritten || d.page != nil {
		t.Error("marks everything in a page that is new")
	}
	digest := map[string]string{"a.png": "1"}
	old := parse([]byte(`<img src=a.png>`), func(s string) string { return digest[s] })
	digest["a.png"] = "2"
	if d := between(old, parse([]byte(`<img src=a.png>`), func(s string) string { return digest[s] })); len(d.Pictures) != 1 || string(d.page) != `<img data-lynk id="lynk-1" src=a.png>` {
		t.Errorf("a picture: %+v %s", d, d.page)
	}
}

func TestScripts(t *testing.T) {
	if d := compared("<script>let v = [41, 55, 72]</script>", "<script>let v = [41, 55, 78]</script>"); len(d.Code) != 1 || d.Script {
		t.Errorf("%+v", d)
	}
	if d := compared("<script>one()</script>", "<script>"+strings.Repeat("another(thing);", 20)+"</script>"); len(d.Code) != 0 || !d.Script || !d.Any() {
		t.Errorf("%+v", d)
	}
}

func TestWhatThingsDo(t *testing.T) {
	for _, x := range [][2]string{
		{`<a href=1>x</a>`, `<a href=2>x</a>`}, {`<button onclick="a()">x</button>`, `<button onclick="b()">x</button>`}, {`<textarea>a</textarea>`, `<textarea>b</textarea>`}, {`<input value=1>`, `<input value=2>`},
	} {
		if d := compared(x[0], x[1]); !d.Acts || !d.Any() || len(d.Edits) != 0 {
			t.Errorf("%q: %+v", x, d)
		}
	}
	for _, x := range [][2]string{{`<title>a</title>x`, `<title>b</title>x`}, {`<p class=a>x`, `<p class=b>y`}, {`<meta name=a content=b>x`, `<meta name=a content=c>x`}} {
		if d := compared(x[0], x[1]); d.Acts {
			t.Errorf("%q: %+v", x, d)
		}
	}
	if d := compared("<script src=a@1></script>", "<script src=a@2></script>"); len(d.Code) != 1 || d.Acts {
		t.Errorf("%+v", d)
	}
}

// Nothing that someone can publish keeps the server busy for long.
func TestTime(t *testing.T) {
	// Race instrumentation changes allocation and parser timings substantially.
	// Exercise the same cases on shorter inputs there. The normal run uses the full limits.
	markedBytes, markdownBytes := maxMarked, maxMarkdown
	most := 8 * time.Second // about 2 on an idle machine
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "-race" && setting.Value == "true" {
				markedBytes /= 8
				markdownBytes /= 8
				most = time.Minute
			}
		}
	}
	quick := func(name string, do func()) {
		t.Helper()
		if at := time.Now(); true {
			do()
			if took := time.Since(at); took > most {
				t.Errorf("%s took %s", name, took)
			}
		}
	}
	for _, p := range [][2]string{{"<svg>", "<a>"}, {"", "<style>a</style>"}, {"<table>", "<tr>a"}, {"", "<img src=a>"}, {"", "<a href=b>"}} {
		n := markedBytes/len(p[1]) - 10
		quick(p[1], func() {
			d := compared(p[0]+strings.Repeat(p[1], n), p[0]+strings.Repeat(strings.Replace(p[1], "a", "b", 1), n))
			if len(d.Pictures) > mostEdits {
				t.Error(len(d.Pictures), "pictures")
			}
		})
	}
	for _, p := range []string{"*a_ ", "[", "![", "[a](", "[a][", "**a", "a* ", "`a``", "<a ", "> ", "http://a ", "- a\n", "[^a] ", "~a", "*a\n\n", "[a](\n\n"} {
		quick(p, func() { rendered([]byte(strings.Repeat(p, markdownBytes/len(p)))) })
		quick(p+" just allowed", func() {
			n := markdownBytes / len(p)
			for tangle([]byte(strings.Repeat(p, n))) > maxTangle {
				n = n * 9 / 10
			}
			rendered([]byte(strings.Repeat(p, n)))
		})
	}
}

func TestPicturesThatWent(t *testing.T) {
	if d := compared("<p>x</p><img src=x>", "<p>x</p>"); len(d.Pictures) != 1 || d.Pictures[0].Mark != 0 || d.Pictures[0].Parts[0].Text != "Picture x" {
		t.Errorf("%+v", d.Pictures)
	}
	if d := compared("<img src=x><img src=y><svg></svg>", "<img src=y><svg><g/></svg>"); len(d.Pictures) != 2 {
		t.Errorf("%+v", d.Pictures)
	}
}

// Whatever the two texts are, the edits lead from one to the other, and the marked page is the new one with marks in it.
func TestAnyTwo(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pieces := []string{"a", "b", "c", "d ", " ", " ", "<p>", "</p>", "<b>", "</b>", "<td>", "<svg>", "</svg>", "<text>", "</text>", "&amp;", "<", ">", "猫", "<select>", "</select>", "<script>", "</script>", "<!--", "-->", "\n", "<img src=x>", "<title>", "</title>", "<svg id=x>", "é\xff"}
	some := func() string {
		var s strings.Builder
		for range r.IntN(40) {
			s.WriteString(pieces[r.IntN(len(pieces))])
		}
		return s.String()
	}
	for range 20000 {
		x, y := some(), some()
		none := func(string) string { return "" }
		a, b := parse([]byte(x), none), parse([]byte(y), none)
		if strings.Join(b.parts, "") != y {
			t.Fatalf("%q became %q", y, strings.Join(b.parts, ""))
		}
		var got []string
		at := 0
		for _, e := range compare(a.words, b.words) {
			for _, w := range a.words[at:e.a] {
				got = append(got, w.text)
			}
			for _, w := range b.words[e.b:e.b2] {
				got = append(got, w.text)
			}
			at = e.a2
		}
		for _, w := range a.words[at:] {
			got = append(got, w.text)
		}
		var want []string
		for _, w := range b.words {
			want = append(want, w.text)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%q to %q: %q", x, y, got)
		}
		between(a, b)
	}
}

func TestPlainText(t *testing.T) {
	d := between(plainDoc([]byte("tree,height\nGate,12\nBend,18\n")), plainDoc([]byte("tree,height\nGate,12\nBend,19\nWell,6\n")))
	if got := inOneLine(d.Edits); got != "Bend, [-18-] {+19 · Well,6+}" {
		t.Error(got)
	}
	if got := string(d.page); got != "tree,height\nGate,12\nBend,<del class=\"lynk\" id=\"lynk-1\">18</del><ins class=\"lynk\">19\nWell,6</ins>\n" {
		t.Error(got)
	}
}

func TestLongTexts(t *testing.T) {
	var a, b strings.Builder
	for i := range 60000 {
		fmt.Fprintf(&a, "<p>line %d of it</p>", i)
		fmt.Fprintf(&b, "<p>line %d of it</p>", i+i%7)
	}
	compared(a.String(), b.String())
}
