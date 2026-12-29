package convert

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var address = regexp.MustCompile(`\.\$?([A-Z]{1,3})\$?([0-9]+)(?::.*?\.\$?([A-Z]{1,3})\$?([0-9]+))?$`)

func column(s string) int {
	n := 0
	for _, c := range s {
		n = n*26 + int(c-'A') + 1
	}
	return n - 1
}

// Apply the marks to displayed values, after Calc has evaluated formulas.
// Bound work by populated cells, even for ranges covering entire columns.
func conditions(sheet *element, rows []list, facts func(string) map[string]string, styles *[]string, ids map[string]int) {
	budget := 5000000
	for _, f := range sheet.all("conditional-format") {
		m := address.FindStringSubmatch(f.attr["target-range-address"])
		if m == nil {
			continue
		}
		if m[3] == "" {
			m[3], m[4] = m[1], m[2]
		}
		first, last := column(m[1]), column(m[3])
		top, _ := strconv.Atoi(m[2])
		bottom, _ := strconv.Atoi(m[4])
		var cells []list
		var values []float64
		for _, r := range rows {
			line := r[1].([]list)
			budget -= len(line)
			if budget < 0 {
				return
			}
			n := r[0].(int) + 1
			if n < top || n > bottom {
				continue
			}
			for _, c := range line {
				if len(c) < 4 || c[0].(int) < first || c[0].(int) > last {
					continue
				}
				if v, ok := c[3].(object)["n"].(float64); ok {
					cells = append(cells, c)
					values = append(values, v)
				}
			}
		}
		if len(values) == 0 {
			continue
		}
		slices.Sort(values)
		for _, rule := range f.kids {
			budget -= len(cells)
			if budget < 0 {
				return
			}
			var marks []float64
			var colors []string
			for _, e := range rule.kids {
				if len(marks) > 10 {
					break
				}
				marks = append(marks, mark(e, values))
				if color.MatchString(e.attr["color"]) {
					colors = append(colors, e.attr["color"])
				}
			}
			for _, c := range cells {
				a := c[3].(object)
				v := a["n"].(float64)
				switch rule.tag {
				case "condition":
					if matches(rule.attr["value"], v) {
						style := (*styles)[c[2].(int)] + css(facts(rule.attr["apply-style-name"]), false)
						i, ok := ids[style]
						if !ok {
							i = len(*styles)
							*styles = append(*styles, style)
							ids[style] = i
						}
						c[2] = i
					}
				case "color-scale":
					if len(marks) < 2 || len(marks) != len(colors) {
						continue
					}
					k := 0
					for k+2 < len(marks) && v > marks[k+1] {
						k++
					}
					a["c"] = blend(colors[k], colors[k+1], fraction(v, marks[k], marks[k+1]))
				case "data-bar":
					if s := rule.attr["positive-color"]; len(marks) == 2 && color.MatchString(s) {
						a["b"] = list{math.RoundToEven(10 + 80*fraction(v, marks[0], marks[1])), s}
					}
				case "icon-set":
					if len(marks) < 3 || len(marks) > 5 {
						continue
					}
					k := 0
					for k+1 < len(marks) && v >= marks[k+1] {
						k++
					}
					icon := "●"
					name := strings.ToLower(rule.attr["icon-set-type"])
					if strings.Contains(name, "flags") {
						icon = "⚑"
					} else if len(marks) == 3 && strings.Contains(name, "arrows") {
						icon = []string{"▼", "▶", "▲"}[k]
					}
					a["s"] = list{icon, []string{"#d6453d", "#e07b00", "#e0a100", "#8bb63d", "#3f9c4a"}[4*k/(len(marks)-1)]}
				}
			}
		}
	}
}

func matches(rule string, v float64) bool {
	for _, op := range []string{">=", "<=", "!=", "=", "<", ">"} {
		if s, ok := strings.CutPrefix(rule, op); ok {
			x, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return false
			}
			switch op {
			case ">=":
				return v >= x
			case "<=":
				return v <= x
			case "!=":
				return v != x
			case "=":
				return v == x
			case "<":
				return v < x
			case ">":
				return v > x
			}
		}
	}
	return false
}
func mark(e *element, values []float64) float64 {
	lo, hi := values[0], values[len(values)-1]
	v, err := strconv.ParseFloat(e.attr["value"], 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		v = 0
	}
	switch e.attr["type"] {
	case "minimum":
		return lo
	case "auto-minimum":
		return min(0, lo)
	case "maximum", "auto-maximum":
		return hi
	case "percent":
		return lo + (hi-lo)*v/100
	case "percentile":
		at := float64(len(values)-1) * max(0, min(100, v)) / 100
		i := int(at)
		return values[i] + (values[min(i+1, len(values)-1)]-values[i])*(at-float64(i))
	}
	return v
}
func fraction(v, lo, hi float64) float64 {
	if lo == hi {
		return 1
	}
	return min(1, max(0, (v-lo)/(hi-lo)))
}
func blend(a, b string, ratio float64) string {
	s := "#"
	for i := 1; i < 7; i += 2 {
		x, _ := strconv.ParseInt(a[i:i+2], 16, 16)
		y, _ := strconv.ParseInt(b[i:i+2], 16, 16)
		s += fmt.Sprintf("%02x", int(math.RoundToEven(float64(x)+float64(y-x)*ratio)))
	}
	return s
}
