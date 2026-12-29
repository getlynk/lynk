package convert

import (
	"archive/zip"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func packageFile(t *testing.T, files map[string]string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "sample.zip")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for name, body := range files {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fmt.Fprint(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return file
}
func TestOfficeRelationships(t *testing.T) {
	file := packageFile(t, map[string]string{
		"ppt/presentation.xml":            `<presentation xmlns:r="rel"><sldIdLst><sldId r:id="b" id="10"/><sldId id="11" r:id="a"/></sldIdLst></presentation>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships><Relationship Id="a" Target="slides/slide4.xml"/><Relationship Id="b" Target="slides/slide2.xml"/></Relationships>`,
		"ppt/slides/slide2.xml":           "<sld/>", "ppt/slides/slide4.xml": "<sld/>",
		"ppt/slides/_rels/slide4.xml.rels": `<Relationships><Relationship Type="test/notesSlide" Target="../notesSlides/notesSlide1.xml"/></Relationships>`,
		"ppt/notesSlides/notesSlide1.xml":  `<notes><sp><ph type="body"/><p>Two</p></sp></notes>`,
		"word/styles.xml":                  `<styles><style styleId="Titre"><pPr><outlineLvl val="1"/></pPr></style></styles>`,
		"word/numbering.xml":               `<numbering><abstractNum abstractNumId="1"><lvl ilvl="1"><numFmt val="decimal"/></lvl></abstractNum><num numId="2"><abstractNumId val="1"/></num></numbering>`,
		"word/document.xml":                `<body><sdt><sdtContent><p><pPr><pStyle val="Titre"/></pPr>Title</p></sdtContent></sdt><ins><p><numPr/>One</p><p><numPr><numId val="2"/><ilvl val="1"/></numPr>Two</p></ins><tbl><tr><tc><p>A<br/>B</p></tc></tr></tbl></body>`,
		"word/footnotes.xml":               `<footnotes><footnote type="separator" id="-1">bad</footnote></footnotes>`,
	})
	if n := notes(file); !slices.Equal(n, []string{"", "Two"}) {
		t.Fatal(n)
	}
	if s := prose(file); s != "## Title\n\n- One\n  1. Two\n\n| A B |\n| --- |" {
		t.Fatal(s)
	}
}
func TestWorkbook(t *testing.T) {
	ods := packageFile(t, map[string]string{
		"content.xml": `<doc><style name="same" family="table"><table-properties display="false" tab-color="#0000ff"/></style>
 <default-style family="table-cell"><text-properties font-name="Courier" text-underline-style="solid"/></default-style>
 <number-style name="N"><map condition="value()&lt;0" apply-style-name="red"/></number-style><number-style name="red"><text-properties color="#ff0000"/></number-style>
 <style name="parent" family="table-cell"><table-cell-properties border="1pt dashed #000000"/></style>
 <style name="same" family="table-cell" parent-style-name="parent" data-style-name="N"><table-cell-properties border-bottom="none"/></style>
 <spreadsheet><table name="Trees" style-name="same"><table-row>
 <table-cell number-columns-repeated="2" formula="of:=TRUE()"><p>A<line-break/>B</p></table-cell>
 <table-cell style-name="same" value="-1" formula="of:=SUM([Trees.B2:.B10])"><annotation><creator>Author</creator><p>Check</p></annotation><p>-1</p></table-cell>
 <table-cell style-name="same"/></table-row></table><table name="More"/></spreadsheet></doc>`,
		"settings.xml": `<config-item-map-named name="Tables"><config-item-map-entry name="More"><config-item name="VerticalSplitMode">2</config-item><config-item name="VerticalSplitPosition">3</config-item></config-item-map-entry></config-item-map-named>`,
	})
	xlsx := packageFile(t, map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="rel"><sheet name="Trees" r:id="ref"/></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationship Id="ref" Target="/xl/worksheets/sheet9.xml"/>`,
		"xl/worksheets/sheet9.xml":   `<sheetView showGridLines="0"><pane state="split" ySplit="4500"/></sheetView>`,
	})
	o, s := workbook(ods, xlsx)
	if !strings.Contains(s, "|  | A | B | C |\n| --- | --- | --- | --- |\n| 1 | A B | A B | -1 (=SUM(Trees!B2:B10)) [comment: Check] |") {
		t.Fatal(s)
	}
	sheets := o["sheets"].([]object)
	a := sheets[0]
	if a["hidden"] != true || a["tab"] != "#0000ff" || a["grid"] != false || a["freeze"].([]int)[0] != 0 || sheets[1]["freeze"].([]int)[0] != 3 || len(a["cols"].([]int)) != 4 {
		t.Fatal(sheets)
	}
	styles := strings.Join(o["styles"].([]string), "")
	for _, want := range []string{"underline", "--mono", "dashed", "color:#ff0000"} {
		if !strings.Contains(styles, want) || strings.Contains(styles, "border-bottom") {
			t.Fatal(styles)
		}
	}
	if got := excel(`of:=IF([.A1]>0;"a;b";"c;d")`); got != `=IF(A1>0,"a;b","c;d")` {
		t.Fatal(got)
	}
}
func TestDatabaseSkipsBadViews(t *testing.T) {
	file := filepath.Join(t.TempDir(), "in.db")
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE good (val TEXT); CREATE VIEW bad AS SELECT * FROM missing; INSERT INTO good VALUES (?)", "A|B\n"+strings.Repeat("é", 4100)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	o, s := database(file)
	if o["kind"] != "sheet" || !strings.Contains(s, "| --- |\n| A\\|B ") || strings.Count(s, "é") != 3996 {
		t.Fatal(o["kind"], strings.Count(s, "é"))
	}
}
func TestPreviewURL(t *testing.T) {
	if got := previewURL("localhost", "a folder/1#2?.html"); got != "http://localhost/a%20folder/1%232%3F.html" {
		t.Fatal(got)
	}
}
func TestPDFPages(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("PATH", dir)
	for name, body := range map[string]string{
		"pdfinfo":   "echo 'Pages: 1'",
		"pdftotext": `echo '<html><body><doc><page width="100" height="100"><word xMin="30" yMin="5" yMax="10">first</word><word xMin="10" yMin="5" yMax="10">second</word></page></doc></body></html>'`,
		"pdftohtml": `echo '<page><text><a href="in.html#1">first</a></text></page>'`,
		"pdftoppm":  "exit 0", "cwebp": "exit 0", "soffice": "echo 'Password required' >&2;exit 1",
	} {
		if err := os.WriteFile(name, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	o, s := pages("in.pdf", "pages", nil, "")
	if !strings.Contains(s, "first second") || o["pages"].([]object)[0]["links"].([]list)[0][4] != "#p1" {
		t.Fatal(o, s)
	}
	if err := os.Remove("pdftoppm"); err != nil {
		t.Fatal(err)
	}
	if o, _ := pages("in.pdf", "pages", nil, ""); o["why"] != "broken" {
		t.Fatal(o)
	}
	if why := office("in.doc", "pdf"); why != "password" {
		t.Fatal(why)
	}
}

func TestSlowView(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE VIEW slow AS WITH RECURSIVE seq(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM seq WHERE x<100000000) SELECT * FROM seq"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if got := readSheet(ctx, db, "slow", "slow"); got != nil || ctx.Err() != context.DeadlineExceeded {
		t.Fatal(ctx.Err())
	}
}

func TestSheetShapes(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("PATH", dir)
	for name, body := range map[string]string{"convert": `if [ -f shape.png ]; then exit 1; fi
 read -r value <shape.img
 if [ "$value" = ok ]; then echo ok >shape.png; else exit 1; fi`, "cwebp": "test -f shape.png"} {
		if err := os.WriteFile(name, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	file := packageFile(t, map[string]string{"content.xml": `<spreadsheet><table><shapes><frame><image href="one"/></frame><frame><image href="two"/></frame></shapes></table></spreadsheet>`, "one": "ok\n", "two": "bad\n"})
	o, _ := workbook(file, file)
	if shapes := o["sheets"].([]object)[0]["shapes"].([]list); len(shapes) != 1 {
		t.Fatal(shapes)
	}
	if _, err := os.Stat("shape.png"); !os.IsNotExist(err) {
		t.Fatal("stale shape")
	}
}
