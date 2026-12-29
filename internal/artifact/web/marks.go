package web

import (
	"bytes"
	"fmt"
	"html"
	"slices"
	"strings"
)

// This compares two versions of a page word by word and puts marks into the newer one, so that people see what changed
// where it changed. It works on what is written in the file. What a script draws later can't be marked, but its code
// is compared as well.

const (
	maxMarked  = 2 << 20 // bytes of a file. Longer ones are shown as they are
	maxWords   = 400_000
	maxEffort  = 2000 // differences to look for before two texts count as simply different
	rewritten  = 0.2  // with less than this in common, marks would cover everything
	mostEdits  = 200  // to list
	near       = 5    // words around a change in the list
	nearInCode = 12   // where signs count as words
)

// Difference is what changed in one file, for people.
type Difference struct {
	Edits     []Shown `json:"edits,omitempty"`  // where the text changed
	Code      []Shown `json:"code,omitempty"`   // where its scripts changed, if that is short enough to say something
	Script    bool    `json:"script,omitempty"` // they changed, and it isn't
	More      int     `json:"more,omitempty"`   // edits that are not listed
	Pictures  []Shown `json:"pictures,omitempty"`
	Look      bool    `json:"look,omitempty"`      // its styles changed
	Acts      bool    `json:"acts,omitempty"`      // where links lead changed, or what fields and buttons do and hold
	Rewritten bool    `json:"rewritten,omitempty"` // so different that nothing is marked
	page      []byte
	start     string // what comes before the page, if it is one of ours
}

// Any says whether there is anything to tell.
func (d Difference) Any() bool {
	return len(d.Edits)+len(d.Code)+len(d.Pictures) > 0 || d.Acts || d.Script || d.Look || d.Rewritten
}

// Shown is one place that changed: the words around it, with what went and what came.
type Shown struct {
	Mark  int    `json:"mark,omitempty"`  // its number in the marked page, 0 if it has no mark there
	Where string `json:"where,omitempty"` // such as the slide or the cell
	Parts []Part `json:"parts"`
	key   string // of a picture
	same  int    // in how many other places the same happened
}

type Part struct {
	Kind string `json:"kind"` // same, del or ins
	Text string `json:"text"`
}

// between compares two versions of a file and marks the newer one.
func between(old, new *doc) Difference {
	out := Difference{Look: old.styles != new.styles, Acts: old.acts != new.acts}
	edits := compare(old.words, new.words)
	gone, came := 0, 0
	for _, e := range edits {
		gone, came = gone+e.a2-e.a, came+e.b2-e.b
	}
	if all := max(len(old.words), len(new.words)); all > 20 && float64(min(len(old.words)-gone, len(new.words)-came)) < rewritten*float64(all) {
		out.Rewritten = true
		return out
	}

	before, after := map[int]string{}, map[int]string{} // what to put around a part
	mark := 0
	marks := make([]int, len(edits))
	for i, e := range edits {
		id := func() string {
			if marks[i] != 0 {
				return ""
			}
			mark++
			marks[i] = mark
			return fmt.Sprintf(` id="lynk-%d"`, mark)
		}
		// What went is struck out where it was: at the end of the word before it if it belonged to that, else before the word after it.
		if e.b == e.b2 && wholeRows(old.words, e.a, e.a2) {
			if p := rowEnd(new, e.b); p >= 0 {
				for from := e.a; from < e.a2; {
					to := from
					for to < e.a2 && old.words[to].row == old.words[from].row {
						to++
					}
					before[p] += `<tr><td colspan="99"><del class="lynk"` + id() + ">" + html.EscapeString(inWords(old.words[from:to])) + "</del></td></tr>"
					from = to
				}
				continue
			}
		}
		if e.a < e.a2 {
			at, ahead := e.b, true
			if at == len(new.words) || e.b == e.b2 && e.b > 0 && !(e.a2 < len(old.words) && old.words[e.a2].block == old.words[e.a2-1].block) {
				at, ahead = e.b-1, false
			}
			if at >= 0 && new.words[at].place == inPage {
				class := "lynk"
				if whole := (e.a == 0 || old.words[e.a-1].block != old.words[e.a].block) && (e.a2 == len(old.words) || old.words[e.a2].block != old.words[e.a2-1].block); whole && e.b == e.b2 {
					class = "lynk lynk-block"
				}
				var s strings.Builder
				fmt.Fprintf(&s, `<del class="%s"%s>`, class, id())
				s.WriteString(html.EscapeString(inWords(old.words[e.a:e.a2])) + "</del>")
				if p := new.words[at].part; ahead {
					if !new.words[at].glued {
						s.WriteString(" ")
					}
					before[p] += s.String()
				} else if old.words[e.a].glued {
					after[p] += s.String()
				} else {
					after[p] += " " + s.String()
				}
			}
		}
		for j := e.b; j < e.b2; {
			w := new.words[j]
			last := j
			// One mark goes as far as nothing but space is in between.
			for last+1 < e.b2 && new.words[last+1].place == w.place && new.words[last+1].part-new.words[last].part <= 2 && joined(new, new.words[last].part, new.words[last+1].part) {
				last++
			}
			switch w.place {
			case inPage:
				before[w.part] += `<ins class="lynk"` + id() + ">"
				after[new.words[last].part] = "</ins>" + after[new.words[last].part]
			case inSVG:
				before[w.part] += `<tspan class="lynk"` + id() + ">"
				after[new.words[last].part] = "</tspan>" + after[new.words[last].part]
			}
			j = last + 1
		}
	}
	had, has := map[string]bool{}, map[string]bool{}
	for _, p := range old.pictures {
		had[p.key] = true
	}
	for _, p := range new.pictures {
		has[p.key] = true
	}
	tagged := map[int]string{}
	for _, p := range new.pictures {
		if !had[p.key] {
			mark++
			tagged[p.part] = fmt.Sprintf(` data-lynk id="lynk-%d"`, mark)
			if hasID(new.parts[p.part]) {
				tagged[p.part] = " data-lynk"
				before[p.part] += fmt.Sprintf(`<a id="lynk-%d"></a>`, mark)
			}
			out.Pictures = append(out.Pictures, Shown{Mark: mark, Parts: []Part{{"same", p.name}}, key: p.key})
		}
	}
	replaced := len(out.Pictures)
	for _, p := range old.pictures {
		if !has[p.key] {
			if replaced--; replaced < 0 { // more went than came
				out.Pictures = append(out.Pictures, Shown{Parts: []Part{{"del", p.name}}, key: p.key})
			}
		}
	}
	if !out.Look {
		for t := range new.tags {
			if !old.tags[t] && len(edits) == 0 && len(out.Pictures) == 0 {
				out.Look = true
			}
		}
	}

	var page bytes.Buffer
	for i, p := range new.parts {
		page.WriteString(before[i])
		if t := tagged[i]; t != "" {
			page.WriteString(p[:4] + t + p[4:]) // after "<svg" or "<img"
		} else {
			page.WriteString(p)
		}
		page.WriteString(after[i])
	}
	out.page = page.Bytes()
	out.Edits, out.More = shown(old.words, new.words, edits, marks, old.near)
	if n := len(out.Pictures) - mostEdits; n > 0 {
		out.Pictures, out.More = out.Pictures[:mostEdits], out.More+n
	}
	// A few numbers in a script are worth reading, a new way to do things is not.
	code, more := shown(old.code, new.code, compare(old.code, new.code), nil, nearInCode)
	long := func(s Shown) bool {
		return slices.ContainsFunc(s.Parts, func(p Part) bool { return p.Kind != "same" && len(p.Text) > 60 })
	}
	if out.Script = len(code)+more > 5 || slices.ContainsFunc(code, long); !out.Script {
		out.Code = code
	}
	return out
}

func hasID(tag string) bool { return strings.Contains(strings.ToLower(tag), " id=") }

// wholeRows: these are all the words of one or more rows of a table.
func wholeRows(w []word, from, to int) bool {
	return from < to && !slices.ContainsFunc(w[from:to], func(x word) bool { return x.row == 0 }) &&
		(from == 0 || w[from-1].row != w[from].row) && (to == len(w) || w[to].row != w[to-1].row)
}

// rowEnd is the part before which a row can be put that stood before word `at`, or -1 if there is no table there now.
func rowEnd(d *doc, at int) int {
	starts := func(i int, tags ...string) bool {
		return slices.ContainsFunc(tags, func(t string) bool { return len(d.parts[i]) >= len(t) && strings.EqualFold(d.parts[i][:len(t)], t) })
	}
	if at > 0 && d.words[at-1].row > 0 {
		for i := d.words[at-1].part; i < len(d.parts); i++ {
			if starts(i, "<tr", "</tbody", "</thead", "</tfoot", "<tbody", "<tfoot", "</table") {
				return i
			}
		}
	} else if at < len(d.words) && d.words[at].row > 0 {
		for i := d.words[at].part; i >= 0; i-- {
			if starts(i, "<tr") {
				return i
			}
		}
	}
	return -1
}

// inWords puts words together as they were, with a dot between paragraphs, lines or cells.
func inWords(w []word) string {
	var s strings.Builder
	for i, x := range w {
		if i > 0 && x.block != w[i-1].block {
			s.WriteString(" · ")
		} else if i > 0 && !x.glued {
			s.WriteString(" ")
		}
		s.WriteString(x.text)
	}
	return s.String()
}

// joined: nothing but space is between two parts.
func joined(d *doc, from, to int) bool {
	for _, p := range d.parts[from+1 : to] {
		if strings.TrimSpace(p) != "" {
			return false
		}
	}
	return true
}

// shown lists edits with some words around them, one entry for each block of the new text.
func shown(a, b []word, edits []edit, marks []int, near int) (out []Shown, more int) {
	clip := func(s string) string {
		if r := []rune(s); len(r) > 160 {
			return strings.TrimSpace(string(r[:110])) + " … " + strings.TrimSpace(string(r[len(r)-40:]))
		}
		return s
	}
	block := func(e edit) int {
		if e.b < e.b2 {
			return b[e.b].block
		}
		if (e.a == 0 || a[e.a-1].block != a[e.a].block) && (e.a2 == len(a) || a[e.a2].block != a[e.a2-1].block) {
			return -1 // a whole one that is gone
		}
		if e.b > 0 && !(e.b < len(b) && e.a > 0 && a[e.a-1].block != a[e.a].block) {
			return b[e.b-1].block
		}
		if e.b < len(b) {
			return b[e.b].block
		}
		return -1
	}
	for i := 0; i < len(edits); {
		if len(out) == mostEdits {
			return out, len(edits) - i
		}
		j, here := i+1, block(edits[i])
		for j < len(edits) && here >= 0 && edits[j-1].b2 > 0 && block(edits[j]) == here && b[edits[j-1].b2-1].block == here {
			j++
		}
		s := Shown{}
		add := func(kind, t string) {
			if t != "" {
				s.Parts = append(s.Parts, Part{kind, clip(t)})
			}
		}
		// Words before, up to the start of the block. A lone cell says more with the one before it.
		first := edits[i]
		from := first.b
		for from > 0 && first.b-from < near && b[from-1].block == here {
			from--
		}
		if lead := inWords(b[from:first.b]); from > 0 && b[from-1].block == here {
			add("same", "… "+lead)
		} else if from == first.b && from > 0 && first.b < first.b2 && b[from].row > 0 && b[from].row == b[from-1].row {
			start := from - 1
			for start > 0 && from-start < near && b[start-1].block == b[from-1].block {
				start--
			}
			add("same", inWords(b[start:from])+":")
		} else {
			add("same", lead)
		}
		for n, e := range edits[i:j] {
			if n > 0 {
				middle := b[edits[i+n-1].b2:e.b]
				if len(middle) > 2*near {
					add("same", inWords(middle[:near])+" … "+inWords(middle[len(middle)-near:]))
				} else {
					add("same", inWords(middle))
				}
			}
			add("del", inWords(a[e.a:e.a2]))
			add("ins", inWords(b[e.b:e.b2]))
			if marks != nil && s.Mark == 0 {
				s.Mark = marks[i+n]
			}
		}
		end := edits[j-1].b2
		to := end
		for to < len(b) && to-end < near && b[to].block == here {
			to++
		}
		tail := inWords(b[end:to])
		if to < len(b) && b[to].block == here && tail != "" {
			tail += " …"
		}
		add("same", tail)
		out = append(out, s)
		i = j
	}
	return out, 0
}

const markStyle = `<style>ins.lynk,del.lynk{text-decoration:none!important;border-radius:3px;padding:.05em .15em;margin:0 -.05em;-webkit-box-decoration-break:clone;box-decoration-break:clone;scroll-margin:35vh 0}` +
	`ins.lynk{background:rgba(46,160,67,.26)!important}del.lynk{background:rgba(229,72,77,.16)!important;text-decoration:line-through!important;text-decoration-thickness:1px!important;opacity:.75}` +
	`del.lynk-block{display:block;margin:.4em 0;font-size:max(.85em,12px);font-weight:400;line-height:1.4}tspan.lynk{fill:#2ea043!important;font-weight:700;text-decoration:underline}[data-lynk]{outline:2px solid rgba(46,160,67,.7)!important;outline-offset:5px;border-radius:4px;scroll-margin:20vh 0}` +
	`:target{animation:lynk 1.4s ease-out}@keyframes lynk{0%,35%{box-shadow:0 0 0 5px rgba(46,160,67,.45);outline-color:rgb(46,160,67)}}@media(prefers-reduced-motion:reduce){:target{animation:none}}</style>`
