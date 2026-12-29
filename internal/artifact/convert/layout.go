package convert

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var formulaParts = regexp.MustCompile(`"(?:[^"]|"")*"|\[[^\]]*\]|;`)

func excel(f string) string {
	if _, rest, ok := strings.Cut(f, ":="); ok {
		f = "=" + rest
	}
	return formulaParts.ReplaceAllStringFunc(f, func(piece string) string {
		switch piece[0] {
		case ';':
			return ","
		case '[':
			ends := strings.Split(piece[1:len(piece)-1], ":")
			for i, ref := range ends {
				if dot := strings.LastIndexByte(ref, '.'); dot == 0 {
					ends[i] = ref[1:]
				} else if dot > 0 {
					ends[i] = strings.TrimPrefix(ref[:dot], "$") + "!" + ref[dot+1:]
				}
			}
			return strings.Join(ends, ":")
		}
		return piece
	})
}

type view struct {
	freeze [2]int
	grid   bool
}

func sheetViews(file, original string) map[string]view {
	out := map[string]view{}
	settings := tree(member(file, "settings.xml"))
	grid := true
	for _, k := range settings.all("config-item") {
		if k.attr["name"] == "ShowGrid" {
			grid = k.words() != "false"
		}
	}
	out[""] = view{grid: grid}
	for _, tables := range settings.all("config-item-map-named") {
		if tables.attr["name"] != "Tables" {
			continue
		}
		for _, table := range tables.children("config-item-map-entry") {
			v := view{grid: grid}
			opts := map[string]string{}
			for _, k := range table.children("config-item") {
				opts[k.attr["name"]] = k.words()
			}
			for i, axis := range []string{"Vertical", "Horizontal"} {
				if opts[axis+"SplitMode"] == "2" {
					v.freeze[i], _ = strconv.Atoi(opts[axis+"SplitPosition"])
				}
			}
			if x := opts["ShowGrid"]; x != "" {
				v.grid = x != "false"
			}
			out[table.attr["name"]] = v
		}
	}
	const book = "xl/workbook.xml"
	parts := relationships(original, book)
	for i, s := range tree(member(original, book)).all("sheet") {
		if i >= 200 {
			break
		}
		part := parts[s.attr["rid"]]
		if part == "" {
			continue
		}
		x := tree(member(original, part)).first("sheetView")
		if x.tag == "" {
			continue
		}
		v := view{grid: !group(x.attr["showGridLines"], "0 false")}
		if p := x.first("pane"); group(p.attr["state"], "frozen frozenSplit") {
			v.freeze = [2]int{p.number("ySplit", 0), p.number("xSplit", 0)}
		}
		out[s.attr["name"]] = v
	}
	return out
}

var borders = []string{"border-top", "border-right", "border-bottom", "border-left"}

type styleKey struct{ family, name string }
type styleBook struct {
	named map[styleKey]*element
	cache map[styleKey]map[string]string
}

func readStyles(docs ...*element) styleBook {
	b := styleBook{map[styleKey]*element{}, map[styleKey]map[string]string{}}
	for _, doc := range docs {
		for _, tag := range []string{"style", "default-style", "number-style", "currency-style", "percentage-style", "date-style", "time-style", "text-style", "boolean-style"} {
			for _, s := range doc.all(tag) {
				family := s.attr["family"]
				if family == "" {
					family = "number"
				}
				b.named[styleKey{family, s.attr["name"]}] = s
			}
		}
	}
	return b
}
func (b styleBook) facts(family, name string) map[string]string {
	key := styleKey{family, name}
	if a, ok := b.cache[key]; ok {
		return a
	}
	a := map[string]string{}
	b.cache[key] = a
	var chain []*element
	for name != "" && len(chain) < 30 {
		s := b.named[styleKey{family, name}]
		if s == nil {
			break
		}
		chain = append(chain, s)
		name = s.attr["parent-style-name"]
	}
	if d := b.named[styleKey{family, ""}]; d != nil {
		chain = append(chain, d)
	}
	for _, s := range slices.Backward(chain) {
		if data := s.attr["data-style-name"]; data != "" {
			a["data"] = data
		}
		for _, k := range s.kids {
			if !strings.HasSuffix(k.tag, "-properties") {
				continue
			}
			if v := k.attr["border"]; v != "" {
				for _, side := range borders {
					a[side] = v
				}
			}
			maps.Copy(a, k.attr)
		}
		if s.tag == "default-style" {
			delete(a, "wrap-option")
		}
	}
	return a
}
func (b styleBook) numberColor(name string, value float64) string {
	s := b.named[styleKey{"number", name}]
	if s == nil {
		return ""
	}
	for _, m := range s.children("map") {
		if matches(strings.TrimPrefix(m.attr["condition"], "value()"), value) {
			s = b.named[styleKey{"number", m.attr["apply-style-name"]}]
			if s == nil {
				return ""
			}
			break
		}
	}
	return s.first("text-properties").attr["color"]
}
func painted(a map[string]string) bool {
	if color.MatchString(a["background-color"]) {
		return true
	}
	for _, side := range borders {
		if v := a[side]; v != "" && v != "none" {
			return true
		}
	}
	return false
}

func addShapes(file string, index, x, y int, parent *element, shapes []list) []list {
	for _, frame := range parent.all("frame") {
		if len(shapes) >= 60 {
			break
		}
		href := strings.TrimPrefix(frame.first("image").attr["href"], "./")
		data := member(file, href)
		if len(data) == 0 {
			continue
		}
		const src = "shape.png"
		os.Remove(src)
		if strings.HasPrefix(href, "ObjectReplacements/") {
			if os.WriteFile("shape.svm", data, 0600) != nil || office("shape.svm", "png") != "" {
				continue
			}
		} else if os.WriteFile("shape.img", data, 0600) != nil || !command("convert", "shape.img", src) {
			continue
		}
		img := fmt.Sprintf("s%d-%d.webp", index+1, len(shapes)+1)
		if webp(src, img) {
			shapes = append(shapes, list{x + px(frame.attr["x"], 0), y + px(frame.attr["y"], 0), px(frame.attr["width"], 200), px(frame.attr["height"], 120), img})
		}
	}
	return shapes
}

func sheetText(text *strings.Builder, rows []list) {
	wide := 0
	for _, row := range rows {
		for _, c := range row[1].([]list) {
			if c[1] != "" || len(c) > 3 {
				wide = max(wide, c[0].(int)+1)
			}
		}
	}
	if wide == 0 {
		text.WriteString("Nothing in it.\n\n")
		return
	}
	text.WriteString("|  |")
	for i := 1; i <= wide; i++ {
		name := ""
		for j := i; j > 0; j = (j - 1) / 26 {
			name = string(rune('A'+(j-1)%26)) + name
		}
		fmt.Fprintf(text, " %s |", name)
	}
	text.WriteString("\n|" + strings.Repeat(" --- |", wide+1) + "\n")
	for _, row := range rows {
		if text.Len() >= 1000000 {
			break
		}
		words := make([]string, wide)
		content := false
		for _, c := range row[1].([]list) {
			value := c[1].(string)
			if len(c) > 3 {
				more := c[3].(object)
				if f, ok := more["f"]; ok {
					value += fmt.Sprintf(" (%v)", f)
				}
				if a, ok := more["a"]; ok {
					value += fmt.Sprintf(" [comment: %v]", a)
				}
			}
			if value != "" {
				words[c[0].(int)] = cellText(value)
				content = true
			}
		}
		if content {
			fmt.Fprintf(text, "| %d | %s |\n", row[0].(int)+1, strings.Join(words, " | "))
		}
	}
	text.WriteByte('\n')
}
