package web

import (
	"encoding/json"
	"fmt"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/getlynk/lynk/internal/artifact/store"
)

func columnName(n int) string {
	name := ""
	for n++; n > 0; n = (n - 1) / 26 {
		name = string(rune('A'+(n-1)%26)) + name
	}
	return name
}

// betweenBooks compares two versions of a workbook or a table, cell by cell. It says no if they are too large for that.
func betweenBooks(title string, raw []byte, old, new workbook) (d Difference, ok bool) {
	marks, number := &tableMarks{map[int][][4]any{}, map[int][][2]int{}, map[int][][3]any{}}, 0
	next := func() int { number++; return number }
	had := map[string]int{}
	for i, g := range old.Sheets {
		had[g.Name] = i
	}
	partner, taken := make([]int, len(new.Sheets)), map[int]bool{}
	for j, g := range new.Sheets {
		partner[j] = -1
		if i, ok := had[g.Name]; ok {
			partner[j], taken[i] = i, true
		}
	}
	for j := range new.Sheets { // with another name in the same place, it was renamed
		if partner[j] < 0 && j < len(old.Sheets) && !taken[j] {
			partner[j], taken[j] = j, true
			if len(new.Sheets) > 1 {
				d.Edits = append(d.Edits, Shown{Where: "Name of a sheet", Parts: []Part{{"del", old.Sheets[j].Name}, {"ins", new.Sheets[j].Name}}})
			}
		}
	}
	var results []Shown // what only follows from the rest comes last
	all := 0
	for j, g := range new.Sheets {
		prefix := ""
		if g.Data == nil || len(new.Sheets) > 1 {
			prefix = g.Name + " "
		}
		b := g.lines()
		if partner[j] < 0 {
			d.Edits = append(d.Edits, Shown{Where: "Sheet", Parts: []Part{{"ins", g.Name}}})
			continue
		}
		a := old.Sheets[partner[j]].lines()
		for _, r := range slices.Concat(a, b) {
			all += len(r.cells)
		}
		if all > mostCompared {
			return d, false
		}
		columns, moved := matching(a, b)
		texts := func(rows []gridRow, to map[int]int) (keys []string, cells [][]string) {
			for _, r := range rows {
				var k []string
				for _, c := range r.cells {
					at := c.at
					if to != nil {
						at = to[c.at]
					}
					if c.text != "" {
						k = append(k, strconv.Itoa(at)+"\x00"+c.text)
					}
				}
				keys, cells = append(keys, strings.Join(k, "\x01")), append(cells, k)
			}
			return keys, cells
		}
		keysA, cellsA := texts(a, columns)
		keysB, cellsB := texts(b, nil)
		label := func(r gridRow, column int) string { // what the row and the column are about
			var l []string
			if len(r.cells) > 0 && r.cells[0].at != column && r.cells[0].at < 3 {
				l = append(l, short(r.cells[0].text, 40))
			}
			if t := heading(g, b, r.at, column); t != "" {
				l = append(l, short(t, 40))
			}
			return strings.Join(l, ", ")
		}
		whole := func(r gridRow) string {
			var l []string
			for _, c := range r.cells {
				if c.text != "" {
					l = append(l, c.text)
				}
			}
			return short(strings.Join(l, " · "), 160)
		}
		rowsMoved := false
		add := func(to *[]Shown, x Shown) {
			if len(d.Edits)+len(results) >= mostEdits {
				d.More++
				return
			}
			*to = append(*to, x)
		}
		type changed struct {
			i, j int
		}
		var both []changed
		for _, p := range pairs(keysA, keysB, func(i, j int) float64 {
			v := alike(cellsA[i], cellsB[j])
			if len(cellsA[i]) > 0 && len(cellsB[j]) > 0 && cellsA[i][0] == cellsB[j][0] { // the name of the row
				v = max(v, .5)
			}
			return v
		}) {
			switch i, k := p[0], p[1]; {
			case i < 0:
				rowsMoved = true
				n := next()
				marks.Rows[j] = append(marks.Rows[j], [2]int{b[k].at, n})
				add(&d.Edits, Shown{Mark: n, Where: rowName(g, b[k].at) + " is new", Parts: []Part{{"ins", whole(b[k])}}})
			case k < 0:
				rowsMoved = true
				at := 0
				for q := len(both) - 1; q >= 0; q-- {
					at = b[both[q].j].at + 1
					break
				}
				n := next()
				marks.Gone[j] = append(marks.Gone[j], [3]any{at, n, whole(a[i])})
				add(&d.Edits, Shown{Mark: n, Where: rowName(old.Sheets[partner[j]], a[i].at) + " of before is gone", Parts: []Part{{"del", whole(a[i])}}})
			default:
				both = append(both, changed{i, k})
			}
		}
		for _, name := range moved.gone {
			add(&d.Edits, Shown{Where: strings.TrimSpace(prefix + "Column"), Parts: []Part{{"del", name}}})
		}
		for _, c := range moved.came {
			t := columnName(c)
			if h := heading(g, b, math.MaxInt, c); h != "" {
				t += ", " + short(h, 60)
			}
			add(&d.Edits, Shown{Where: strings.TrimSpace(prefix + "Column"), Parts: []Part{{"ins", t}}})
		}
		for _, p := range both {
			was, now := map[int]gridCell{}, map[int]gridCell{}
			var at []int
			for _, c := range a[p.i].cells {
				if to, ok := columns[c.at]; ok {
					was[to], at = c, append(at, to)
				}
			}
			for _, c := range b[p.j].cells {
				if _, ok := was[c.at]; !ok && !slices.Contains(moved.came, c.at) {
					at = append(at, c.at)
				}
				now[c.at] = c
			}
			slices.Sort(at)
			for _, c := range at {
				x, y := was[c], now[c]
				say := []Part{{"del", short(x.text, 160)}, {"ins", short(y.text, 160)}}
				if x.text == y.text {
					// A formula also changes when rows come and go above it. That says nothing.
					if x.formula == y.formula || rowsMoved || len(moved.gone)+len(moved.came) > 0 {
						continue
					}
					say = []Part{{"del", or(short(x.formula, 160), x.text)}, {"ins", or(short(y.formula, 160), y.text)}}
				}
				say = slices.DeleteFunc(say, func(p Part) bool { return p.Text == "" })
				if l := label(b[p.j], c); l != "" {
					say = append([]Part{{"same", l + ":"}}, say...)
				}
				n := next()
				marks.Cells[j] = append(marks.Cells[j], [4]any{b[p.j].at, c, n, or(x.text, "empty")})
				e := Shown{Mark: n, Where: rowName(g, b[p.j].at), Parts: say}
				if g.Data == nil {
					e.Where = fmt.Sprintf("%s%s%d", prefix, columnName(c), b[p.j].at+1)
				}
				if y.formula != "" && x.formula != "" && x.text != y.text {
					add(&results, e)
				} else {
					add(&d.Edits, e)
				}
			}
		}
	}
	for i, g := range old.Sheets {
		if !taken[i] {
			d.Edits = append(d.Edits, Shown{Where: "Sheet", Parts: []Part{{"del", g.Name}}})
		}
	}
	d.Edits = append(d.Edits, results...)
	page := drawTable(title, raw, marks)
	d.start, d.page = page.start, page.body
	return d, true
}

// rowName is what a row is called next to the table: in one with the names of its columns, the first row after them is 1.
func rowName(g grid, at int) string {
	if g.Data == nil {
		return fmt.Sprintf("%s row %d", g.Name, at+1)
	}
	if len(g.Data) > 1 && !slices.ContainsFunc(g.Data[0], func(t string) bool { return t != "" && strings.ContainsAny(t[:1], "0123456789-+") }) {
		at--
	}
	return fmt.Sprintf("Row %d", at+1)
}

func or(a, b string) string {
	if a == "" {
		return b
	}
	return a
}

func short(s string, most int) string {
	if r := []rune(oneLine(s)); len(r) > most {
		return strings.TrimSpace(string(r[:most])) + " …"
	}
	return oneLine(s)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// heading is the name of a column: what stands in the last row that is frozen, or in the first with words in several cells.
func heading(g grid, rows []gridRow, above, column int) string {
	for n, r := range rows {
		if r.at >= above || n > 20 {
			break
		}
		if g.Data == nil && g.Freeze[0] > 0 && r.at < g.Freeze[0]-1 || len(r.cells) < 2 && g.Data == nil {
			continue
		}
		for _, c := range r.cells {
			if c.at == column {
				return c.text
			}
		}
		return ""
	}
	return ""
}

type columnsMoved struct {
	gone []string // their names
	came []int
}

// matching says where each column of a is in b. Only if there is one more or less, or their names changed places, is that
// another one than before.
func matching(a, b []gridRow) (to map[int]int, moved columnsMoved) {
	wide := func(rows []gridRow) (n int) {
		for _, r := range rows {
			for _, c := range r.cells {
				n = max(n, c.at+1)
			}
		}
		return n
	}
	to = map[int]int{}
	na, nb := wide(a), wide(b)
	names := func(rows []gridRow, n int) []string { // the row that looks most like names
		out := make([]string, n)
		best := -1
		for i, r := range rows[:min(len(rows), 15)] {
			words := 0
			for _, c := range r.cells {
				if _, err := strconv.ParseFloat(c.text, 64); err != nil && c.text != "" {
					words++
				}
			}
			if words > 1 && words*2 > n && best < 0 {
				best = i
			}
		}
		if best >= 0 {
			for _, c := range rows[best].cells {
				out[c.at] = c.text
			}
		}
		return out
	}
	x, y := names(a, na), names(b, nb)
	if na == nb || alike(x, y) < .4 || !slices.ContainsFunc(x, func(s string) bool { return s != "" }) {
		for i := range na {
			to[i] = i
		}
		return to, moved
	}
	for _, p := range pairs(x, y, func(i, j int) float64 { return 0 }) {
		switch {
		case p[0] < 0:
			moved.came = append(moved.came, p[1])
		case p[1] < 0:
			moved.gone = append(moved.gone, or(x[p[0]], columnName(p[0])))
		default:
			to[p[0]] = p[1]
		}
	}
	return to, moved
}

// book reads either kind of table for comparing it, and what the page of it is drawn from.
func (s *Server) book(space string, f store.File) (w workbook, raw []byte, err error) {
	if familyOf(f) == sheets {
		if raw, err = s.Made.Read(ofFile(space, f), "made.json"); err == nil {
			err = json.Unmarshal(raw, &w)
		}
		return w, raw, err
	}
	o, err := s.Store.Object(space, f.Digest)
	if err != nil {
		return w, nil, err
	}
	defer o.Close()
	g := grid{Name: path.Base(f.Path), Data: [][]string{}}
	n, all, err := readTable(f.Path, o, mostRows, mostCompared, func(row []string) error { g.Data = append(g.Data, slices.Clone(row)); return nil })
	if err != nil || !all {
		return w, nil, fmt.Errorf("a table with too many cells to compare: %w", err)
	}
	raw, err = json.Marshal(map[string]any{"kind": "sheet", "sheets": []any{map[string]any{"name": g.Name, "data": g.Data, "count": n, "all": true}}})
	return workbook{[]grid{g}}, raw, err
}
