package web

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/getlynk/lynk/internal/artifact/store"

	"golang.org/x/text/encoding/charmap"
)

// Tables: the sheets of a workbook from convert/sheets.py, and CSV files, which are read here. view/table.js draws both,
// only the part that is on the screen, so that a hundred thousand rows are no different from ten.

type workbook struct {
	Sheets []grid `json:"sheets"`
}

type grid struct {
	Name   string     `json:"name"`
	Hidden bool       `json:"hidden"`
	Freeze [2]int     `json:"freeze"`
	Rows   []gridRow  `json:"rows"`
	Data   [][]string `json:"data"` // instead of rows: a plain table with the names of its columns in the first
}

type gridRow struct {
	at    int
	cells []gridCell
}

type gridCell struct {
	at      int
	text    string
	formula string
}

func (r *gridRow) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &[]any{&r.at, &r.cells}) }

func (c *gridCell) UnmarshalJSON(b []byte) error {
	var more struct {
		F string `json:"f"`
	}
	err := json.Unmarshal(b, &[]any{&c.at, &c.text, new(int), &more})
	c.formula = more.F
	return err
}

// lines are the rows that say something, whichever of the two ways a table comes in.
func (g grid) lines() []gridRow {
	if g.Data == nil {
		return slices.DeleteFunc(slices.Clone(g.Rows), func(r gridRow) bool {
			return !slices.ContainsFunc(r.cells, func(c gridCell) bool { return c.text != "" || c.formula != "" })
		})
	}
	out := make([]gridRow, len(g.Data))
	for i, d := range g.Data {
		out[i].at = i
		for k, t := range d {
			if t != "" {
				out[i].cells = append(out[i].cells, gridCell{at: k, text: t})
			}
		}
	}
	return out
}

// tableMarks tell table.js what to mark, for each sheet by its number.
type tableMarks struct {
	Cells map[int][][4]any `json:"cells"` // row, column, number, what was there
	Rows  map[int][][2]int `json:"rows"`  // new ones, with a number
	Gone  map[int][][3]any `json:"gone"`  // before which row, number, what it said
}

func drawTable(title string, b []byte, marks *tableMarks) drawing {
	var out bytes.Buffer
	out.WriteString("<script type='application/json' id=data>")
	out.Write(harmless(b))
	out.WriteString("</script>")
	if marks != nil {
		m, _ := json.Marshal(marks) // which writes < as \u003c by itself
		fmt.Fprintf(&out, "<script type='application/json' id=marks>%s</script>", m)
	}
	return drawing{viewStart(title, "table.css", "table.js"), out.Bytes()}
}

// harmless is JSON that can't end the script element it stands in.
func harmless(b []byte) []byte { return bytes.ReplaceAll(b, []byte("<"), []byte(`\u003c`)) }

const (
	mostRows     = 500_000     // that are shown. Firefox can't make a page much higher
	mostCells    = 5_000_000   // and what a phone can hold
	mostCompared = 400_000     // cells
	oneCell      = 32_767      // letters in it, as in Excel
	sniffed      = 64 << 10    // to find out what separates the columns
	tableTime    = time.Minute // to send all of it
)

// textual gives the text of a file as UTF-8, whatever it was before.
func textual(r io.Reader) *bufio.Reader {
	b := bufio.NewReaderSize(r, sniffed)
	head, _ := b.Peek(sniffed)
	switch {
	case bytes.HasPrefix(head, []byte("\xef\xbb\xbf")):
		b.Discard(3)
	case bytes.HasPrefix(head, []byte("\xff\xfe")) || bytes.HasPrefix(head, []byte("\xfe\xff")):
		return bufio.NewReaderSize(&sixteen{r: b, big: head[0] == 0xfe}, sniffed)
	default:
		for i := 0; i < 3 && len(head) == sniffed && !utf8.Valid(head); i++ { // the last letter may be cut
			head = head[:len(head)-1]
		}
		if !utf8.Valid(head) {
			return bufio.NewReaderSize(charmap.Windows1252.NewDecoder().Reader(b), sniffed)
		}
	}
	return b
}

// sixteen reads UTF-16, as Excel's "Unicode text" is.
type sixteen struct {
	r    *bufio.Reader
	big  bool
	high rune
	left []byte
}

func (s *sixteen) Read(p []byte) (int, error) {
	for len(s.left) == 0 {
		a, err := s.r.ReadByte()
		if err != nil {
			return 0, err
		}
		b, err := s.r.ReadByte()
		if err != nil {
			return 0, io.EOF
		}
		if !s.big {
			a, b = b, a
		}
		c := rune(a)<<8 | rune(b)
		switch {
		case c == 0xfeff:
			continue
		case s.high == 0 && utf16.IsSurrogate(c):
			s.high = c
			continue
		case s.high != 0:
			c, s.high = utf16.DecodeRune(s.high, c), 0
		}
		s.left = utf8.AppendRune(s.left, c)
	}
	n := copy(p, s.left)
	s.left = s.left[n:]
	return n, nil
}

// separator is the sign that cuts the first lines into the most columns, as evenly as possible.
func separator(name string, r *bufio.Reader) rune {
	if ending(name) == "tsv" {
		return '\t'
	}
	head, _ := r.Peek(sniffed / 2)
	best, score := ',', 0.0
	for _, sep := range ",;\t|" {
		c := csvReader(bytes.NewReader(head), sep)
		counts := map[int]int{}
		for range 20 {
			row, err := c.Read()
			if err != nil {
				break
			}
			counts[len(row)]++
		}
		for wide, n := range counts {
			if v := float64(n) * math.Log(float64(wide)); v > score*1.01 {
				best, score = sep, v
			}
		}
	}
	return best
}

func csvReader(r io.Reader, sep rune) *csv.Reader {
	c := csv.NewReader(r)
	c.Comma, c.LazyQuotes, c.FieldsPerRecord, c.ReuseRecord = sep, true, -1, true
	return c
}

// readTable hands over one row after the other. It says how many there are and whether that is all.
func readTable(name string, r io.Reader, rows, cells int, each func(row []string) error) (n int, all bool, err error) {
	b := textual(r)
	const maxRecord = 1 << 20
	limited := &io.LimitedReader{R: b}
	c := csvReader(limited, separator(name, b))
	for ; ; n++ {
		limited.N = maxRecord + 1
		row, err := c.Read()
		if limited.N == 0 {
			return n, false, nil
		}
		if err == io.EOF {
			return n, true, nil
		} else if err != nil && row == nil {
			return n, false, err
		}
		if cells -= len(row); n >= rows || cells < 0 {
			return n, false, nil
		}
		for i, t := range row {
			if len(t) > oneCell {
				row[i] = strings.ToValidUTF8(t[:oneCell], "")
			}
		}
		if err := each(row); err != nil {
			return n, false, err
		}
	}
}

// tableFile sends a CSV file as a page while it is being read.
func (s *Server) tableFile(w http.ResponseWriter, r *http.Request, space string, f store.File, pictures string) {
	o, err := s.Store.Object(space, f.Digest)
	if err != nil {
		s.notice(w, http.StatusInternalServerError, "This file can’t be read.", false)
		return
	}
	defer o.Close()
	c := http.NewResponseController(w)
	c.SetWriteDeadline(time.Now().Add(tableTime))
	defer c.SetWriteDeadline(time.Time{})
	out := bufio.NewWriterSize(w, 64<<10)
	defer out.Flush()
	start := drawTable(path.Base(f.Path), nil, nil).start
	w.Header().Set("Content-Security-Policy", s.viewPolicy(pictures, start))
	fmt.Fprintf(out, `%s<script type='application/json' id=data>{"kind":"sheet","sheets":[{"name":%s,"data":[`, inLight(r, start), harmless(quoted(path.Base(f.Path))))
	first := true
	n, all, err := readTable(f.Path, o, mostRows, mostCells, func(row []string) error {
		if !first {
			out.WriteString(",")
		}
		first = false
		b, err := json.Marshal(row)
		if err == nil {
			_, err = out.Write(b)
		}
		if err != nil {
			return err
		}
		return r.Context().Err()
	})
	if err != nil && r.Context().Err() == nil {
		slog.Warn("a table can't be read to its end", "digest", f.Digest, "row", n, "error", err)
	}
	fmt.Fprintf(out, `],"count":%d,"all":%t}]}</script>%s`, n, all, frameScript)
}

func quoted(s string) []byte { b, _ := json.Marshal(s); return b }
