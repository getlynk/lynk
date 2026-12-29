package convert

import (
	"bytes"
	"encoding/xml"
	"path"
	"strconv"
	"strings"
)

// Keep mixed content in order. Use local names for the different office namespaces.
type element struct {
	tag, text string
	attr      map[string]string
	kids      []*element
}

func tree(b []byte) *element {
	root := &element{}
	chain := []*element{root}
	d := xml.NewDecoder(bytes.NewReader(b))
	for count := 0; count < 1500000; count++ {
		t, e := d.Token()
		if e != nil {
			break
		}
		p := chain[len(chain)-1]
		switch x := t.(type) {
		case xml.StartElement:
			if len(chain) > 200 {
				return &element{}
			}
			a := map[string]string{}
			for _, v := range x.Attr {
				a[v.Name.Local] = v.Value
				if v.Name.Local == "id" && v.Name.Space != "" {
					a["rid"] = v.Value
				}
			}
			child := &element{tag: x.Name.Local, attr: a}
			p.kids = append(p.kids, child)
			chain = append(chain, child)
		case xml.EndElement:
			chain = chain[:len(chain)-1]
		case xml.CharData:
			if strings.TrimSpace(string(x)) != "" || p.tag == "t" || p.tag == "p" || p.tag == "span" {
				p.kids = append(p.kids, &element{text: string(x)})
			}
		}
	}
	return root
}
func (e *element) all(tag string) (out []*element) {
	for _, k := range e.kids {
		if k.tag == tag {
			out = append(out, k)
		} else {
			out = append(out, k.all(tag)...)
		}
	}
	return
}
func (e *element) first(tag string) *element {
	for _, k := range e.kids {
		if k.tag == tag {
			return k
		}
		if f := k.first(tag); f.tag != "" {
			return f
		}
	}
	return &element{}
}
func (e *element) number(key string, def int) int {
	n, err := strconv.Atoi(e.attr[key])
	if err != nil {
		return def
	}
	return min(max(0, n), 1048576)
}
func (e *element) words() string {
	var out strings.Builder
	var add func(*element)
	add = func(k *element) {
		switch k.tag {
		case "del", "annotation", "Fallback", "pPr", "rPr", "frame":
			return
		case "s":
			out.WriteString(strings.Repeat(" ", min(k.number("c", 1), 1000)))
		case "tab":
			out.WriteString("\t")
		case "br", "line-break":
			out.WriteString("\n")
		case "footnoteReference":
			out.WriteString("[^" + k.attr["id"] + "]")
		default:
			out.WriteString(k.text)
			for _, child := range k.kids {
				add(child)
			}
			if k.tag == "p" {
				out.WriteString("\n")
			}
		}
	}
	for _, k := range e.kids {
		add(k)
	}
	return strings.TrimSpace(out.String())
}

// Office parts refer to one another by relationship ID, independent of file order.
func relationships(file, part string) map[string]string {
	dir := path.Dir(part)
	out := map[string]string{}
	for _, r := range tree(member(file, path.Join(dir, "_rels", path.Base(part)+".rels"))).all("Relationship") {
		if r.attr["TargetMode"] == "External" {
			continue
		}
		target := r.attr["Target"]
		if strings.HasPrefix(target, "/") {
			target = strings.TrimPrefix(target, "/")
		} else {
			target = path.Join(dir, target)
		}
		out[r.attr["Id"]] = target
		if strings.HasSuffix(r.attr["Type"], "/notesSlide") {
			out["notes"] = target
		}
	}
	return out
}
func notes(file string) []string {
	const part = "ppt/presentation.xml"
	slides := relationships(file, part)
	var out []string
	for _, id := range tree(member(file, part)).first("sldIdLst").all("sldId") {
		if len(out) >= 400 {
			break
		}
		slide := slides[id.attr["rid"]]
		if group(tree(member(file, slide)).first("sld").attr["show"], "0 false") {
			continue
		}
		note := relationships(file, slide)["notes"]
		var lines []string
		if note != "" {
			for _, s := range tree(member(file, note)).all("sp") {
				if s.first("ph").attr["type"] == "body" {
					lines = append(lines, s.words())
				}
			}
		}
		out = append(out, strings.Join(lines, "\n"))
	}
	return out
}

func cellText(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ", "|", "\\|").Replace(s)
}
func (e *element) children(tag string) (out []*element) {
	for _, k := range e.kids {
		if k.tag == tag {
			out = append(out, k)
		}
	}
	return
}
func prose(file string) string {
	styles := map[string]*element{}
	for _, s := range tree(member(file, "word/styles.xml")).all("style") {
		styles[s.attr["styleId"]] = s
	}
	numbers := tree(member(file, "word/numbering.xml"))
	formats := map[string]map[int]string{}
	for _, a := range numbers.all("abstractNum") {
		levels := map[int]string{}
		for _, l := range a.all("lvl") {
			levels[l.number("ilvl", 0)] = l.first("numFmt").attr["val"]
		}
		formats[a.attr["abstractNumId"]] = levels
	}
	lists := map[string]map[int]string{}
	for _, n := range numbers.all("num") {
		lists[n.attr["numId"]] = formats[n.first("abstractNumId").attr["val"]]
	}
	var out []string
	var walk func(*element)
	previousList := false
	walk = func(parent *element) {
		for _, k := range parent.kids {
			switch k.tag {
			case "sdt", "sdtContent", "ins", "smartTag", "customXml":
				walk(k)
			case "p":
				s := k.words()
				if s == "" {
					continue
				}
				id := k.first("pStyle").attr["val"]
				style := strings.ToLower(id)
				level := 0
				if def := styles[id]; def != nil {
					if name := def.first("name").attr["val"]; name != "" {
						style = strings.ToLower(name)
					}
					if n := def.first("outlineLvl").number("val", 9); n < 6 {
						level = n + 1
					}
				}
				if strings.HasPrefix(style, "heading") || style == "title" {
					n, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(style, "heading")))
					level = max(1, min(n, 6))
				}
				num := k.first("numPr")
				listed := level == 0 && (strings.HasPrefix(style, "list") || num.tag != "")
				if level > 0 {
					s = strings.Repeat("#", level) + " " + strings.Join(strings.Fields(s), " ")
				} else if listed {
					depth := min(9, num.first("ilvl").number("val", 0))
					marker := "- "
					if kind := lists[num.first("numId").attr["val"]][depth]; kind != "" && kind != "bullet" && kind != "none" {
						marker = "1. "
					}
					s = strings.Repeat("  ", depth) + marker + s
				}
				if previousList && listed {
					out[len(out)-1] += "\n" + s
				} else {
					out = append(out, s)
				}
				previousList = listed
			case "tbl":
				previousList = false
				var lines []string
				for i, row := range k.children("tr") {
					var cells []string
					for _, c := range row.children("tc") {
						cells = append(cells, cellText(c.words()))
					}
					lines = append(lines, "| "+strings.Join(cells, " | ")+" |")
					if i == 0 {
						lines = append(lines, "|"+strings.Repeat(" --- |", len(cells)))
					}
				}
				out = append(out, strings.Join(lines, "\n"))
			}
		}
	}
	walk(tree(member(file, "word/document.xml")).first("body"))
	for _, f := range tree(member(file, "word/footnotes.xml")).all("footnote") {
		if !group(f.attr["type"], "separator continuationSeparator") && f.words() != "" {
			out = append(out, "[^"+f.attr["id"]+"]: "+f.words())
		}
	}
	for _, c := range tree(member(file, "word/comments.xml")).all("comment") {
		out = append(out, "Comment by "+c.attr["author"]+": "+c.words())
	}
	return strings.Join(out, "\n\n")
}
