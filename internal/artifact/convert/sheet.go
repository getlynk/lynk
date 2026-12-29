package convert

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math"
	_ "modernc.org/sqlite"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func px(s string, def int) int {
	if len(s) < 3 {
		return def
	}
	v, e := strconv.ParseFloat(s[:len(s)-2], 64)
	factor := map[string]float64{"in": 96, "pt": 96. / 72, "cm": 96. / 2.54, "mm": 96. / 25.4, "px": 1}[s[len(s)-2:]]
	if e != nil || factor == 0 {
		return def
	}
	return min(10000, max(0, int(math.Round(v*factor))))
}

var color = regexp.MustCompile(`^#[a-fA-F0-9]{6}$`)

var mono = regexp.MustCompile("mono|courier|consol|menlo")
var serif = regexp.MustCompile("times|cambria|georgia|garamond|serif|book|palatino")

func css(a map[string]string, right bool) string {
	s := ""
	for _, k := range []string{"background-color", "color"} {
		if color.MatchString(a[k]) {
			s += k + ":" + a[k] + ";"
		}
	}
	if n, _ := strconv.Atoi(a["font-weight"]); a["font-weight"] == "bold" || n > 500 {
		s += "font-weight:700;"
	}
	if a["font-style"] == "italic" {
		s += "font-style:italic;"
	}
	var lines []string
	if v := a["text-underline-style"]; v != "" && v != "none" {
		lines = append(lines, "underline")
	}
	if v := a["text-line-through-style"]; v != "" && v != "none" {
		lines = append(lines, "line-through")
	}
	if len(lines) > 0 {
		s += "text-decoration:" + strings.Join(lines, " ") + ";"
	}
	font := strings.ToLower(a["font-name"] + " " + a["font-family"])
	if mono.MatchString(font) {
		s += "font-family:var(--mono);"
	} else if serif.MatchString(font) && !strings.Contains(font, "sans") {
		s += "font-family:var(--serif);"
	}
	if indent := px(a["margin-left"], 0); indent > 0 {
		s += fmt.Sprintf("--i:%dpx;", min(indent, 200))
	}
	if a["wrap-option"] == "wrap" {
		s += "--w:pre-wrap;"
	}
	if size := px(a["font-size"], 0); size > 0 {
		s += fmt.Sprintf("font-size:%dpx;", size)
	}
	if a["text-align"] == "center" {
		s += "text-align:center;"
	} else if a["text-align"] == "end" || right && a["text-align-source"] != "fix" {
		s += "text-align:right;"
	}
	if a["vertical-align"] == "middle" {
		s += "--v:center;"
	} else if a["vertical-align"] == "top" {
		s += "--v:start;"
	}
	for _, k := range borders {
		v := strings.Fields(a[k])
		if len(v) == 3 && color.MatchString(v[2]) {
			kind, width := v[1], min(3, max(1, px(v[0], 1)))
			if !group(kind, "dashed dotted double") {
				kind = "solid"
			}
			if kind == "double" {
				width = 3
			}
			s += fmt.Sprintf("%s:%dpx %s %s;", k, width, kind, v[2])
		}
	}
	return s
}
func workbook(file, original string) (object, string) {
	root := tree(member(file, "content.xml"))
	styles := readStyles(tree(member(file, "styles.xml")), root)
	views := sheetViews(file, original)
	facts := func(name string) map[string]string { return styles.facts("table-cell", name) }
	looks := []string{}
	ids := map[string]int{}
	sheets := []object{}
	var text strings.Builder
	left := 300000
	for index, t := range root.first("spreadsheet").all("table") {
		if index >= 200 || left <= 0 {
			break
		}
		name := t.attr["name"]
		props := styles.facts("table", t.attr["style-name"])
		view, ok := views[name]
		if !ok {
			view = views[""]
		}
		cols := []int{}
		defaults := []string{}
		rows := []list{}
		heights := map[int]int{}
		merges := []list{}
		shapes := addShapes(file, index, 0, 0, t.first("shapes"), []list{})
		hidden := props["display"] == "false"
		fmt.Fprintf(&text, "## %s", name)
		if hidden {
			text.WriteString(" (hidden)")
		}
		text.WriteString("\n\n")
		for _, c := range t.all("table-column") {
			width := px(styles.facts("table-column", c.attr["style-name"])["column-width"], 64)
			if c.attr["visibility"] == "collapse" || c.attr["visibility"] == "filter" {
				width = 0
			}
			for range min(c.number("number-columns-repeated", 1), 1024-len(cols)) {
				cols = append(cols, width)
				defaults = append(defaults, c.attr["default-cell-style-name"])
			}
		}
		wide, row, y, total := 1, 0, 0, 0
		for _, r := range t.all("table-row") {
			n := max(1, r.number("number-rows-repeated", 1))
			high := px(styles.facts("table-row", r.attr["style-name"])["row-height"], 20)
			if r.attr["visibility"] == "collapse" || r.attr["visibility"] == "filter" {
				high = 0
			}
			if row >= 50000 || left <= 0 {
				break
			}
			line := []list{}
			col, x := 0, 0
			real := false
			for _, c := range r.kids {
				if col >= 1024 || len(line) >= left {
					break
				}
				if c.tag != "table-cell" && c.tag != "covered-table-cell" {
					continue
				}
				times := min(1024-col, max(1, c.number("number-columns-repeated", 1)))
				style := c.attr["style-name"]
				if style == "" && col < len(defaults) {
					style = defaults[col]
				}
				a := facts(style)
				value := short(c.words())
				more := object{}
				kind := c.attr["value-type"]
				if v, e := strconv.ParseFloat(c.attr["value"], 64); e == nil && !math.IsInf(v, 0) && !math.IsNaN(v) {
					more["n"] = v
				}
				if kind == "date" {
					more["n"] = c.attr["date-value"]
				}
				if kind == "boolean" {
					more["n"] = c.attr["boolean-value"] == "true"
				}
				if f := c.attr["formula"]; f != "" && f != "of:=TRUE()" && f != "of:=FALSE()" {
					more["f"] = short(excel(f))
				}
				var note []string
				for _, p := range c.first("annotation").children("p") {
					note = append(note, p.words())
				}
				if len(note) > 0 {
					more["a"] = short(strings.Join(note, "\n"))
				}
				if href := c.first("a").attr["href"]; strings.HasPrefix(href, "https://") || strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "mailto:") {
					more["l"] = href
				}
				shapes = addShapes(file, index, x, y, c, shapes)
				if c.tag == "table-cell" && (value != "" || len(more) > 0 || times < 200 && painted(a)) {
					look := css(a, kind != "" && kind != "string")
					if v, ok := more["n"].(float64); ok {
						if col := styles.numberColor(a["data"], v); color.MatchString(col) {
							look += "color:" + col + ";"
						}
					}
					i, ok := ids[look]
					if !ok {
						i = len(looks)
						looks = append(looks, look)
						ids[look] = i
					}
					h, w := max(1, c.number("number-rows-spanned", 1)), max(1, c.number("number-columns-spanned", 1))
					for k := range times {
						cell := list{col + k, value, i}
						if len(more) > 0 {
							cell = append(cell, maps.Clone(more))
						}
						line = append(line, cell)
						if h > 1 || w > 1 {
							merges = append(merges, list{row, col + k, h, w})
						}
					}
					if value != "" || len(more) > 0 {
						real = true
						total = row + n
						wide = max(wide, col+times+w-1)
					}
				}
				for k := range times {
					if col+k < len(cols) {
						x += cols[col+k]
					}
				}
				col += times
			}
			if n < 5000 || real {
				for k := range min(n, 50000-row) {
					if high != 20 {
						heights[row+k] = high
					}
					if len(line) > 0 && left >= len(line) {
						rows = append(rows, list{row + k, line})
						left -= len(line)
					}
				}
			}
			y += n * high
			row += n
		}
		sheetText(&text, rows)
		reach, shown := wide, total
		for _, r := range rows {
			if i := r[0].(int); i < total+50 {
				shown = max(shown, i+1)
				for _, cell := range r[1].([]list) {
					if c := cell[0].(int); c < wide+30 {
						reach = max(reach, c+1)
					}
				}
			}
		}
		wide = reach
		for len(cols) < min(wide, 1024) {
			cols = append(cols, 64)
		}
		conditions(t, rows, facts, &looks, ids)
		sheets = append(sheets, object{"name": name, "cols": cols[:min(len(cols), wide)], "rows": rows, "height": 20, "heights": heights, "count": min(shown, 50000), "total": total, "freeze": view.freeze[:], "grid": view.grid, "hidden": hidden, "merges": merges, "shapes": shapes})
		if tab := props["tab-color"]; color.MatchString(tab) {
			sheets[len(sheets)-1]["tab"] = tab
		}
	}
	if len(sheets) == 0 {
		return no("broken")
	}
	return object{"kind": "sheet", "sheets": sheets, "styles": looks}, text.String()
}
func database(file string) (object, string) {
	db, err := sql.Open("sqlite", "file:"+file+"?immutable=1&mode=ro&_pragma=trusted_schema(0)")
	if err != nil {
		return no("broken")
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	names, err := db.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%' ORDER BY type,name LIMIT 100")
	if err != nil {
		return no("broken")
	}
	defer names.Close()
	var sheets []object
	var text strings.Builder
	found := false
	for names.Next() {
		found = true
		var name string
		if names.Scan(&name) != nil {
			return no("broken")
		}
		quoted := "\"" + strings.ReplaceAll(name, "\"", "\"\"") + "\""
		query, stop := context.WithTimeout(ctx, 3*time.Second)
		sheet := readSheet(query, db, quoted, name)
		stop()
		if sheet == nil {
			continue
		}
		sheets = append(sheets, sheet)
		fmt.Fprintf(&text, "## %s\n\n", name)
		for i, row := range sheet["data"].([][]string) {
			if text.Len() >= 1000000 {
				break
			}
			text.WriteString("| ")
			for j, c := range row {
				if j > 0 {
					text.WriteString(" | ")
				}
				text.WriteString(cellText(c))
			}
			text.WriteString(" |\n")
			if i == 0 {
				text.WriteString("|" + strings.Repeat(" --- |", len(row)) + "\n")
			}
		}
	}
	if len(sheets) == 0 {
		if found || names.Err() != nil {
			return no("broken")
		}
		return no("empty")
	}
	return object{"kind": "sheet", "sheets": sheets}, text.String()
}

func short(s string) string {
	for i, n := 0, 0; i < len(s); n++ {
		if n == 4000 {
			return s[:i]
		}
		_, w := utf8.DecodeRuneInString(s[i:])
		i += w
	}
	return s
}
func readSheet(ctx context.Context, db *sql.DB, quoted, name string) object {
	var total int
	if db.QueryRowContext(ctx, "SELECT count(*) FROM "+quoted).Scan(&total) != nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, "SELECT * FROM "+quoted+" LIMIT 20000")
	if err != nil {
		return nil
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil
	}
	data := [][]string{cols[:min(200, len(cols))]}
	v := make([]any, len(cols))
	ptr := make([]any, len(cols))
	for i := range v {
		ptr[i] = &v[i]
	}
	for rows.Next() {
		if rows.Scan(ptr...) != nil {
			return nil
		}
		line := make([]string, len(data[0]))
		for i := range line {
			if b, ok := v[i].([]byte); ok {
				line[i] = fmt.Sprintf("%d bytes", len(b))
			} else if v[i] != nil {
				line[i] = short(fmt.Sprint(v[i]))
			}
		}
		data = append(data, line)
	}
	if rows.Err() != nil {
		return nil
	}
	return object{"name": name, "data": data, "count": len(data), "total": total + 1, "all": total+1 == len(data)}
}
