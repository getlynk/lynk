package convert

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSamples(t *testing.T) {
	root := os.Getenv("LYNK_SAMPLE_RESULTS")
	if root == "" {
		t.Skip("set LYNK_SAMPLE_RESULTS to the unpacked document results")
	}
	for _, kind := range []string{"pages", "slides", "sheet", "no", "picture", "media"} {
		for _, name := range strings.Fields(map[string]string{
			"pages":   "oaks.docx oaks.2.docx long.pdf report.pdf report.2.pdf letter.rtf rules.odt macro.odt",
			"slides":  "oaks.pptx oaks.2.pptx",
			"sheet":   "budget.xlsx budget.2.xlsx old.xls walks.ods macro.xlsm trees.sqlite",
			"no":      "locked.xlsx locked.docx locked.pdf locked.pptx broken.docx broken.pdf",
			"picture": "trees.heic", "media": "bell.wav"}[kind]) {
			t.Run(name, func(t *testing.T) {
				read := func(part string) []byte {
					b, e := os.ReadFile(filepath.Join(root, name, part))
					if e != nil {
						t.Fatal(e)
					}
					return b
				}
				var o object
				if e := json.Unmarshal(read("made.json"), &o); e != nil || o["kind"] != kind {
					t.Fatal(e, o["kind"])
				}
				text := string(read("text"))
				pictures, _ := filepath.Glob(filepath.Join(root, name, "*.webp"))
				for _, p := range pictures {
					b := read(filepath.Base(p))
					if len(b) < 12 || !bytes.Equal(b[8:12], []byte("WEBP")) {
						t.Fatal("invalid picture")
					}
				}
				if kind == "no" {
					why := "password"
					if strings.HasPrefix(name, "broken") {
						why = "broken"
					}
					if o["why"] != why {
						t.Fatal(o)
					}
					return
				}
				if kind == "pages" || kind == "slides" {
					if float64(len(pictures)) != o["total"] || name == "long.pdf" && len(pictures) != 120 {
						t.Fatal("page count")
					}
				}
				if kind == "sheet" && text == "" {
					t.Fatal("empty sheet")
				}
				for _, want := range map[string][]string{"oaks.docx": {"# Oaks along the lane", "| Gate | 12 m | 1931 |"}, "oaks.pptx": {"thank the parish", "## Slide 2"}, "old.xls": {"Pond"}, "trees.sqlite": {"Gate"}, "budget.xlsx": {"640.00 € (=SUM(B4:E4))"}, "macro.odt": {"Rules for the lane"}}[name] {
					if !strings.Contains(text, want) {
						t.Fatal(want)
					}
				}
				if strings.Contains(text, "root:") || strings.Contains(strings.ToLower(text), "the macro ran") {
					t.Fatal("external content")
				}
				if name == "budget.xlsx" {
					sheets := o["sheets"].(list)
					budget := sheets[0].(object)
					trees := sheets[1].(object)["rows"].(list)[1].(list)[1].(list)
					if trees[1].(list)[3].(object)["c"] != "#f8696b" || trees[5].(list)[3].(object)["b"].(list)[0] != float64(37) {
						t.Fatal("conditional formatting")
					}
					if len(budget["merges"].(list)) == 0 || len(budget["shapes"].(list)) == 0 || budget["freeze"].(list)[0] != float64(2) || sheets[2].(object)["heights"].(object)["3"] != float64(145) {
						t.Fatal("sheet layout")
					}
				}
			})
		}
	}
}
