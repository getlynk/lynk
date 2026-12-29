package web

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"html"
	"io"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	nethtml "golang.org/x/net/html"
)

// Parse HTML and plain text into words for diff.go. Keep their places for marks.go.
type place uint8

const (
	inPage  place = iota
	inSVG         // text of a drawing: it can be marked, but nothing can be struck out in it
	unmarks       // such as the choices in a menu, where a mark would do harm
)

type word struct {
	text  string // as a reader sees it
	part  int    // where it is in the document
	block int    // words of one paragraph, cell or line belong together
	place place
	row   int  // of a table, where the cell before says what it is about. 0 is not in one
	glued bool // no space between this and the word before
}

// doc is a page in parts that add up to the whole file.
type doc struct {
	parts    []string
	words    []word // what it says
	code     []word // of its scripts, a block for each line
	pictures []picture
	styles   string
	acts     string          // of where its links lead, and what its fields and buttons do and hold: a digest
	tags     map[string]bool // each kind of start tag that it uses
	blocks   int
	last     int // the part that holds the last word
	near     int // how many words around a change make sense of it
}

// picture is an image or a drawing in the page. It has changed if the other version has none with the same key.
type picture struct {
	part int // its start tag
	key  string
	name string
}

var inline = map[string]bool{"a": true, "abbr": true, "b": true, "bdi": true, "bdo": true, "cite": true, "code": true, "del": true, "dfn": true, "em": true, "font": true, "i": true, "ins": true,
	"kbd": true, "mark": true, "q": true, "s": true, "samp": true, "small": true, "span": true, "strong": true, "sub": true, "sup": true, "time": true, "tspan": true, "u": true, "var": true, "wbr": true}

// acting are the attributes that say what something does, not how it looks.
var acting = map[string]bool{"href": true, "src": true, "srcdoc": true, "data": true, "action": true, "formaction": true, "method": true, "value": true, "type": true, "name": true, "target": true,
	"placeholder": true, "checked": true, "selected": true, "disabled": true}

// parse reads a page. digest says which bytes a picture's address leads to, or "" if it is not a file of this version.
func parse(b []byte, digest func(src string) string) *doc {
	d := &doc{tags: map[string]bool{}, last: -1, near: near}
	z := nethtml.NewTokenizer(bytes.NewReader(b))
	var skip, choices, drawings, foreign, texts, row, rows int
	drawing := -1
	var drawn, styles strings.Builder
	acts := sha256.New()
	defer func() { d.styles, d.acts = styles.String(), string(acts.Sum(nil)) }()
	add := func(s string) int { d.parts = append(d.parts, s); return len(d.parts) - 1 }
	var in string // the element whose text is not HTML
	for {
		kind := z.Next()
		raw := string(z.Raw())
		if kind == nethtml.ErrorToken {
			if raw != "" {
				add(raw)
			}
			if drawing >= 0 {
				d.pictures[drawing].key = drawn.String()
			}
			return d
		}
		if kind == nethtml.TextToken {
			switch {
			case in == "script":
				add(raw)
				for line := range strings.Lines(raw) {
					d.blocks++
					glued := false
					for piece, space := range pieces(line, true) {
						if !space {
							d.code = append(d.code, word{text: piece, part: -1, block: d.blocks, place: unmarks, glued: glued})
						}
						glued = !space
					}
				}
			case in != "" || skip > 0 || drawings > foreign && texts == 0:
				if in == "style" {
					styles.WriteString(raw)
				} else if drawings == 0 && in != "title" {
					io.WriteString(acts, raw)
				}
				add(raw)
			default:
				where := inPage
				if choices > 0 {
					where = unmarks
				} else if drawings > foreign {
					where = inSVG
				}
				for piece, space := range pieces(raw, false) {
					if n := add(piece); !space {
						d.say(word{text: html.UnescapeString(piece), part: n, block: d.blocks, place: where, row: row})
					}
				}
			}
			if drawing >= 0 {
				drawn.WriteString(raw)
			}
			continue
		}
		n := add(raw)
		if kind != nethtml.StartTagToken && kind != nethtml.EndTagToken && kind != nethtml.SelfClosingTagToken {
			continue
		}
		b, more := z.TagName()
		tag, step := string(b), 1
		var src, alt string
		for more {
			var k, v []byte
			k, v, more = z.TagAttr()
			switch key := string(k); {
			case tag == "img" && key == "src":
				src = string(v)
			case tag == "img" && key == "alt":
				alt = string(v)
			case tag == "link" || key == "style":
				styles.Write(v)
			case tag == "script" && key == "src":
				d.blocks++
				d.code = append(d.code, word{text: string(v), part: -1, block: d.blocks, place: unmarks})
			case drawings == 0 && tag != "meta" && tag != "script" && (acting[key] || strings.HasPrefix(key, "on")):
				fmt.Fprintf(acts, "%s %s %q\n", tag, k, v)
			}
		}
		if kind == nethtml.EndTagToken {
			step = -1
		} else if kind == nethtml.SelfClosingTagToken {
			step = 0
		}
		if !inline[tag] {
			d.blocks++
		}
		if tag == "svg" && step == 1 && drawings == 0 {
			drawing = len(d.pictures)
			d.pictures = append(d.pictures, picture{part: n, name: "Drawing"})
			drawn.Reset()
		}
		if drawing >= 0 {
			drawn.WriteString(raw)
		} else if step >= 0 && !strings.HasPrefix(raw, "<img") {
			d.tags[raw] = true
		}
		switch tag {
		case "script", "style", "title", "textarea", "noscript", "iframe", "noembed", "noframes", "xmp":
			in = ""
			if step == 1 && drawings == foreign {
				in = tag
			} else if drawings > foreign { // in a drawing these are ordinary elements
				skip = max(0, skip+step)
			}
		case "template", "desc":
			skip = max(0, skip+step)
		case "select", "datalist":
			choices = max(0, choices+step)
		case "tr":
			if row = 0; step == 1 {
				rows++
				row = rows
			}
		case "table":
			row = 0
		case "svg":
			if drawings = max(0, drawings+step); drawings == 0 {
				if drawing >= 0 {
					d.pictures[drawing].key = drawn.String()
				}
				drawing, foreign, texts = -1, 0, 0
			}
		case "foreignobject":
			foreign = min(drawings, max(0, foreign+step))
		case "text":
			texts = max(0, texts+step)
		case "img":
			key := digest(src)
			if key == "" {
				key = src
			}
			if alt == "" && !strings.HasPrefix(src, "data:") {
				alt = path.Base(src)
			}
			d.pictures = append(d.pictures, picture{part: n, key: key, name: strings.TrimSpace("Picture " + alt)})
		}
	}
}

// say adds a word. If only tags are between it and the last one, a reader sees no space there.
func (d *doc) say(w word) {
	if n := len(d.words); n > 0 && d.words[n-1].block == w.block {
		w.glued = true
		for _, p := range d.parts[d.last+1 : w.part] {
			if p[0] != '<' {
				w.glued = false
			}
		}
	}
	d.last = w.part
	d.words = append(d.words, w)
}

// pieces cuts raw text into space and words. Fine means that signs count as words too, as in code and tables of numbers.
func pieces(raw string, fine bool) func(yield func(piece string, space bool) bool) {
	kind := func(r rune) int {
		switch {
		case unicode.IsSpace(r):
			return 0
		case alone(r), fine && !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_':
			return 2 // one by one
		}
		return 1
	}
	return func(yield func(string, bool) bool) {
		for raw != "" {
			first, end := utf8.DecodeRuneInString(raw)
			k := kind(first)
			for end < len(raw) && k != 2 {
				r, n := utf8.DecodeRuneInString(raw[end:])
				if kind(r) != k {
					break
				}
				end += n
			}
			if !yield(raw[:end], k == 0) {
				return
			}
			raw = raw[end:]
		}
	}
}

// alone: a letter of a language that puts no space between words.
func alone(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// plainDoc is a file of plain text, a block for each line.
func plainDoc(b []byte) *doc {
	d := &doc{tags: map[string]bool{}, last: -1, near: nearInCode}
	for line := range strings.Lines(string(bytes.ToValidUTF8(b, []byte("\uFFFD")))) {
		d.blocks++
		glued := false
		for piece, space := range pieces(line, true) {
			d.parts = append(d.parts, html.EscapeString(piece))
			if !space {
				d.words = append(d.words, word{text: piece, part: len(d.parts) - 1, block: d.blocks, glued: glued})
			}
			glued = !space
		}
	}
	return d
}
