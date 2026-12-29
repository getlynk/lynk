package web

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"
	"unicode"

	"github.com/getlynk/lynk/internal/artifact/store"
)

// Pages and slides: a picture of each, with its words laid over it, so that they can be selected, found and compared.

type paperDoc struct {
	Kind  string `json:"kind"` // pages or slides
	Total int    `json:"total"`
	Pages []leaf `json:"pages"`
}

// leaf is one page or slide, in points from its upper left corner.
type leaf struct {
	W      float64 `json:"w"`
	H      float64 `json:"h"`
	Look   string  `json:"look"` // a digest of its picture
	Words  []spot  `json:"words"`
	Links  []spot  `json:"links"`
	Notes  string  `json:"notes"`
	Failed bool    `json:"failed"`
}

type spot struct {
	x, y, w, h  float64
	text        string
	line, block int
}

func (s *spot) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &[]any{&s.x, &s.y, &s.w, &s.h, &s.text, &s.line, &s.block})
}

func (p paperDoc) name() string {
	if p.Kind == "slides" {
		return "Slide"
	}
	return "Page"
}

func (s *Server) paper(space string, f store.File) (p paperDoc, err error) {
	b, err := s.Made.Read(ofFile(space, f), "made.json")
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(b, &p)
}

// stain is a place on a page that is marked: number 0 has no name of its own.
type stain struct {
	x, y, w, h float64
	kind       string // ins, del or all: the whole page is new
	number     int
}

func round(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }

func drawPaper(title string, p paperDoc, marks map[int][]stain) drawing {
	var b strings.Builder
	fmt.Fprintf(&b, "<main class=%s data-name=%s>", p.Kind, p.name())
	for i, g := range p.Pages {
		loading, whole := "lazy", ""
		if i < 2 {
			loading = "eager"
		}
		var under strings.Builder
		for _, m := range marks[i] {
			id := ""
			if m.number > 0 {
				id = fmt.Sprintf(" id=lynk-%d", m.number)
			}
			if m.kind == "all" {
				whole = " class=new" + id
				continue
			}
			fmt.Fprintf(&under, "<rect class=%s%s x=%s y=%s width=%s height=%s rx=2 />", m.kind, id, round(m.x), round(m.y), round(m.w), round(m.h))
		}
		if g.H <= 0 || g.W <= 0 {
			g.W, g.H = 595, 842
		}
		fmt.Fprintf(&b, "\n<section id=p%d><div class=sheet style='--r:%.4f'>", i+1, g.W/g.H)
		if g.Failed {
			fmt.Fprintf(&b, "<p>%s %d can’t be shown.</p>", p.name(), i+1)
		} else {
			fmt.Fprintf(&b, "<img src='?as=part&amp;part=p%d.webp' loading=%s alt='%s %d'%s>", i+1, loading, p.name(), i+1, whole)
		}
		fmt.Fprintf(&b, "<svg viewBox='0 0 %s %s'>%s", round(g.W), round(g.H), under.String())
		written := runs(g.Words)
		for _, r := range written {
			fmt.Fprintf(&b, "<text x=%s y=%s font-size=%s textLength=%s>%s </text>", round(r.x), round(r.y+r.h*.8), round(r.h*.82), round(max(r.w, 1)), html.EscapeString(r.text))
		}
		for _, l := range g.Links {
			outside := " target=_blank rel=noopener"
			if strings.HasPrefix(l.text, "#") {
				outside = ""
			}
			fmt.Fprintf(&b, "<a href='%s'%s><rect x=%s y=%s width=%s height=%s /></a>", html.EscapeString(l.text), outside, round(l.x), round(l.y), round(l.w), round(l.h))
		}
		b.WriteString("</svg></div>")
		if g.Notes != "" {
			fmt.Fprintf(&b, "<p class=notes>%s</p>", html.EscapeString(g.Notes))
		}
		b.WriteString("</section>")
	}
	if p.Total > len(p.Pages) {
		fmt.Fprintf(&b, "\n<p class=rest>These are the first %d of %d. Download it to see the rest.</p>", len(p.Pages), p.Total)
	}
	b.WriteString("</main>")
	return drawing{viewStart(title, "pages.js"), []byte(b.String())}
}

// runs puts words together that stand next to each other on a line.
func runs(words []spot) (out []spot) {
	for _, w := range words {
		if n := len(out) - 1; n >= 0 && out[n].line == w.line {
			if r := &out[n]; w.x >= r.x+r.w-1 && w.x-r.x-r.w < 1.2*w.h && math.Abs(w.y-r.y) < .5*w.h {
				right := max(r.x+r.w, w.x+w.w)
				top, foot := min(r.y, w.y), max(r.y+r.h, w.y+w.h)
				r.text += " " + w.text
				r.y, r.w, r.h = top, right-r.x, foot-top
				continue
			}
		}
		out = append(out, w)
	}
	return out
}

// ---- comparing ---------------------------------------------------------------

// said are the words of some pages, and where each one stands. The numbers of the pages themselves are left out: with a new
// page they would all be different.
func said(p paperDoc, pages ...int) (words []word, at []spot, on []int) {
	block := 0
	for _, i := range pages {
		g, last := p.Pages[i], -1
		block++
		for _, w := range g.Words {
			if n, err := strconv.Atoi(w.text); err == nil && (n == i+1 || n == p.Total) && (w.y < .12*g.H || w.y > .86*g.H) {
				continue
			}
			if last >= 0 && w.block != last {
				block++
			}
			last = w.block
			for piece, space := range pieces(w.text, false) {
				if !space {
					words, at, on = append(words, word{text: piece, block: block}), append(at, w), append(on, i)
				}
			}
		}
	}
	return words, at, on
}

func (s leaf) key() string {
	var b strings.Builder
	for _, w := range s.Words {
		b.WriteString(w.text + " ")
	}
	return b.String()
}

// alike says how much two lists have in common, from 0 to 1, whatever the order.
func alike(a, b []string) float64 {
	if len(a)+len(b) == 0 {
		return 1
	}
	have, same := map[string]int{}, 0
	for _, x := range a {
		have[x]++
	}
	for _, x := range b {
		if have[x] > 0 {
			have[x]--
			same++
		}
	}
	return 2 * float64(same) / float64(len(a)+len(b))
}

// pairs finds which of a became which of b: the same ones first, then in between those that are most alike. -1 is for one
// that has no other. The pairs come in the order of b, with what is gone before what stood after it.
func pairs(a, b []string, near func(i, j int) float64) (out [][2]int) {
	i, j := 0, 0
	same := func(toA int) {
		for ; i < toA; i, j = i+1, j+1 {
			out = append(out, [2]int{i, j})
		}
	}
	for _, e := range diff(a, b) {
		same(e.a)
		reach := min(40, max(3, 40_000/max(1, e.b2-e.b)))
		for i < e.a2 || j < e.b2 {
			// The next one in b goes to the best of the next few in a.
			best, score := -1, .35
			for k := i; j < e.b2 && k < min(e.a2, i+reach); k++ {
				if v := near(k, j); v > score+.05 {
					best, score = k, v
				}
			}
			switch {
			case best >= 0:
				for ; i < best; i++ {
					out = append(out, [2]int{i, -1})
				}
				out = append(out, [2]int{i, j})
				i, j = i+1, j+1
			case j < e.b2:
				out = append(out, [2]int{-1, j})
				j++
			default:
				out = append(out, [2]int{i, -1})
				i++
			}
		}
	}
	same(len(a))
	return out
}

func every(p paperDoc) []int {
	out := make([]int, len(p.Pages))
	for i := range out {
		out[i] = i
	}
	return out
}

// betweenPaper compares two versions of a document. Slides are compared one with another, and in a text that flows from one
// page to the next, all of it.
func betweenPaper(title string, old, new paperDoc) Difference {
	d, marks, number := Difference{}, map[int][]stain{}, 0
	told := map[string]int{} // the same change in the head of every page is told once
	compareWords := func(a, b []word, at []spot, on []int, where func(page int) string) bool {
		edits := compare(a, b)
		gone, came := 0, 0
		for _, e := range edits {
			gone, came = gone+e.a2-e.a, came+e.b2-e.b
		}
		if all := max(len(a), len(b)); len(edits) > 0 && all > 60 && float64(min(len(a)-gone, len(b)-came)) < rewritten*float64(all) {
			return false
		}
		numbers := make([]int, len(edits))
		places := make([]int, len(edits)) // the page of each
		for n, e := range edits {
			places[n] = -1
			if len(b) == 0 {
				continue
			}
			number++
			numbers[n] = number
			id := number
			places[n] = on[min(e.b, len(b)-1)]
			if e.b == e.b2 { // a thin line where it was
				k, after := e.b, false
				if k == len(b) || k > 0 && !(e.a2 < len(a) && a[e.a2].block == a[e.a2-1].block) {
					k, after = k-1, true
				}
				w, x := at[k], at[k].x-2.5
				if after {
					x = w.x + w.w + 1
				}
				places[n] = on[k]
				marks[on[k]] = append(marks[on[k]], stain{x, w.y, 1.6, w.h, "del", id})
				continue
			}
			for k := e.b; k < e.b2; {
				r, to := at[k], k+1
				for ; to < e.b2 && on[to] == on[k] && at[to].line == at[k].line && at[to].x-r.x-r.w < 2*r.h && at[to].x >= r.x; to++ {
					r.w = max(r.w, at[to].x+at[to].w-r.x)
				}
				marks[on[k]] = append(marks[on[k]], stain{r.x - 1.5, r.y - .5, r.w + 3, r.h + 1, "ins", id})
				k, id = to, 0
			}
		}
		// One at a time, so that each says where it is.
		for n := range edits {
			list, _ := shown(a, b, edits[n:n+1], numbers[n:n+1], near)
			for _, x := range list {
				if places[n] >= 0 {
					x.Where = where(places[n])
				}
				key := fmt.Sprint(x.Parts)
				if first, ok := told[key]; ok && d.Edits[first].Where != x.Where {
					d.Edits[first].same++
					continue
				}
				if len(d.Edits) >= mostEdits {
					d.More++
					continue
				}
				told[key] = len(d.Edits)
				d.Edits = append(d.Edits, x)
			}
		}
		return true
	}
	start := func(g leaf) string {
		var w []string
		for _, r := range runs(g.Words) {
			if w = append(w, r.text); len(w) == 3 {
				break
			}
		}
		if t := []rune(strings.Join(w, " · ")); len(t) > 90 {
			return strings.TrimRightFunc(string(t[:90]), unicode.IsSpace) + " …"
		} else if len(t) > 0 {
			return string(t)
		}
		return "without words"
	}
	different := func(i int) { // a page that says the same and looks different
		number++
		marks[i] = append(marks[i], stain{kind: "all", number: number})
		d.Pictures = append(d.Pictures, Shown{Mark: number, Parts: []Part{{"same", fmt.Sprintf("%s %d", new.name(), i+1)}}})
	}

	if new.Kind != "slides" || old.Kind != "slides" {
		a, _, _ := said(old, every(old)...)
		b, at, on := said(new, every(new)...)
		if !compareWords(a, b, at, on, func(page int) string {
			if len(new.Pages) == 1 {
				return ""
			}
			return fmt.Sprintf("Page %d", page+1)
		}) {
			return Difference{Rewritten: true}
		}
		if len(d.Edits) == 0 || len(old.Pages) == len(new.Pages) {
			for i := range min(len(old.Pages), len(new.Pages)) {
				if g := new.Pages[i]; g.Look != old.Pages[i].Look && len(marks[i]) == 0 && g.key() == old.Pages[i].key() {
					different(i)
				}
			}
		}
	} else {
		keys := func(p paperDoc) (out []string, words [][]string) {
			for _, g := range p.Pages {
				k := g.key()
				out, words = append(out, k), append(words, strings.Fields(k))
			}
			return out, words
		}
		a, wordsA := keys(old)
		b, wordsB := keys(new)
		for _, p := range pairs(a, b, func(i, j int) float64 { return alike(wordsA[i], wordsB[j]) }) {
			i, j := p[0], p[1]
			switch {
			case i < 0:
				number++
				marks[j] = append(marks[j], stain{kind: "all", number: number})
				d.Edits = append(d.Edits, Shown{Mark: number, Where: fmt.Sprintf("Slide %d is new", j+1), Parts: []Part{{"ins", start(new.Pages[j])}}})
			case j < 0:
				d.Edits = append(d.Edits, Shown{Where: fmt.Sprintf("The old slide %d is gone", i+1), Parts: []Part{{"del", start(old.Pages[i])}}})
			case a[i] != b[j]:
				x, _, _ := said(old, i)
				y, at, on := said(new, j)
				if !compareWords(x, y, at, on, func(int) string { return fmt.Sprintf("Slide %d", j+1) }) {
					different(j)
				}
			case old.Pages[i].Look != new.Pages[j].Look:
				different(j)
			}
			if i >= 0 && j >= 0 && old.Pages[i].Notes != new.Pages[j].Notes {
				x, y := old.Pages[i].Notes, new.Pages[j].Notes
				list, _ := shown(plainDoc([]byte(x)).words, plainDoc([]byte(y)).words, compare(plainDoc([]byte(x)).words, plainDoc([]byte(y)).words), nil, near)
				for _, e := range list {
					e.Where = fmt.Sprintf("Notes of slide %d", j+1)
					d.Edits = append(d.Edits, e)
				}
			}
		}
	}
	for i := range d.Edits {
		if n := d.Edits[i].same; n > 0 {
			d.Edits[i].Where += fmt.Sprintf(" and %d more", n)
		}
	}
	page := drawPaper(title, new, marks)
	d.start, d.page = page.start, page.body
	return d
}
