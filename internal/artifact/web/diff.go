package web

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// edit: these words of the old text became those of the new one. One of the two may be empty.
type edit struct{ a, a2, b, b2 int }

// compare finds the edits, first by whole blocks and then by words in what is left. So a paragraph that moved a little
// is not taken apart, and long texts take no longer than they have to.
func compare(a, b []word) (out []edit) {
	blocksA, blocksB := grouped(a), grouped(b)
	text := func(words []word, at []int) []string {
		keys := make([]string, len(at)-1)
		for i := range keys {
			var s strings.Builder
			for _, w := range words[at[i]:at[i+1]] {
				s.WriteString(w.text + " ")
			}
			keys[i] = s.String()
		}
		return keys
	}
	words := func(w []word) []string {
		out := make([]string, len(w))
		for i := range w {
			out[i] = w[i].text
		}
		return out
	}
	for _, e := range diff(text(a, blocksA), text(b, blocksB)) {
		at := []edit{{blocksA[e.a], blocksA[e.a2], blocksB[e.b], blocksB[e.b2]}}
		if n := e.a2 - e.a; n > 1 && n == e.b2-e.b { // as many as before, so each became the one in its place
			at = at[:0]
			for i := range n {
				at = append(at, edit{blocksA[e.a+i], blocksA[e.a+i+1], blocksB[e.b+i], blocksB[e.b+i+1]})
			}
		}
		for _, in := range at {
			var inner []edit
			for _, f := range diff(words(a[in.a:in.a2]), words(b[in.b:in.b2])) {
				inner = append(inner, edit{in.a + f.a, in.a + f.a2, in.b + f.b, in.b + f.b2})
			}
			out = append(out, tidy(a, b, inner)...)
		}
	}
	return out
}

// grouped returns where each block starts, and the end.
func grouped(w []word) []int {
	at := []int{0}
	for i := 1; i < len(w); i++ {
		if w[i].block != w[i-1].block {
			at = append(at, i)
		}
	}
	if len(w) > 0 {
		at = append(at, len(w))
	}
	return at
}

// tidy joins edits with only a few letters between them. "The cat sat" to "A dog sat" is one change, not two.
func tidy(a, b []word, edits []edit) []edit {
	size := func(w []word) (n int) {
		for _, x := range w {
			n += utf8.RuneCountInString(x.text)
		}
		return n
	}
	most := func(e edit) int { return max(size(a[e.a:e.a2]), size(b[e.b:e.b2])) }
	for i := 1; i < len(edits); {
		e, f := edits[i-1], edits[i]
		between := b[e.b2:f.b]
		oneBlock := len(between) > 0 && between[0].block == between[len(between)-1].block && (e.b == e.b2 || b[e.b2-1].block == between[0].block) && (f.b == f.b2 || b[f.b].block == between[0].block) &&
			(e.a == e.a2 || a[e.a2-1].block == a[e.a2].block) && (f.a == f.a2 || a[f.a].block == a[f.a-1].block)
		if n := size(between); oneBlock && n < most(e) && n < most(f) {
			edits[i-1] = edit{e.a, f.a2, e.b, f.b2}
			edits = slices.Delete(edits, i, i+1)
			i = max(1, i-1)
			continue
		}
		i++
	}
	return edits
}

// diff is Myers' algorithm. Past a certain effort it calls the rest different and stops.
func diff(a, b []string) (out []edit) {
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA, endB = endA-1, endB-1
	}
	a, b = a[start:endA], b[start:endB]
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	whole := []edit{{start, endA, start, endB}}
	if len(a) == 0 || len(b) == 0 {
		return whole
	}
	effort := min(len(a)+len(b), maxEffort)
	v := make([]int32, 2*effort+3)
	var steps [][]int32
	found := -1
search:
	for d := 0; d <= effort; d++ {
		steps = append(steps, slices.Clone(v[effort-d:effort+d+3]))
		for k := -d; k <= d; k += 2 {
			at := effort + 1 + k
			x := v[at-1] + 1
			if k == -d || k != d && v[at-1] < v[at+1] {
				x = v[at+1]
			}
			y := x - int32(k)
			for int(x) < len(a) && int(y) < len(b) && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[at] = x
			if int(x) >= len(a) && int(y) >= len(b) {
				found = d
				break search
			}
		}
	}
	if found < 0 {
		return whole
	}
	// Back along the way it came.
	x, y := len(a), len(b)
	for d := found; d > 0; d-- {
		was := steps[d] // of diagonals -d-1 to d+1
		k := x - y
		from := k - 1
		if k == -d || k != d && was[k-1+d+1] < was[k+1+d+1] {
			from = k + 1
		}
		px := int(was[from+d+1])
		py := px - from
		e := edit{px, px + 1, py, py}
		if from == k+1 {
			e = edit{px, px, py, py + 1}
		}
		if n := len(out); n > 0 && out[n-1].a == e.a2 && out[n-1].b == e.b2 {
			out[n-1].a, out[n-1].b = e.a, e.b
		} else {
			out = append(out, e)
		}
		x, y = px, py
	}
	slices.Reverse(out)
	for i := range out {
		out[i].a, out[i].a2, out[i].b, out[i].b2 = out[i].a+start, out[i].a2+start, out[i].b+start, out[i].b2+start
	}
	return out
}

// LineChanges uses the viewer's comparison for command output.
func LineChanges(name, one, two string) string {
	a, b := strings.Split(one, "\n"), strings.Split(two, "\n")
	if max(len(a), len(b)) > 20000 {
		return "changed " + name + " (too many lines)\n"
	}
	var out strings.Builder
	out.WriteString("changed " + name + "\n")
	for _, e := range diff(a, b) {
		for _, s := range a[e.a:e.a2] {
			out.WriteString("-" + s + "\n")
		}
		for _, s := range b[e.b:e.b2] {
			out.WriteString("+" + s + "\n")
		}
	}
	return out.String()
}
