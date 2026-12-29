package store

import (
	"strings"
	"testing"
	"time"
)

func TestPlain(t *testing.T) {
	for markup, want := range map[string]string{
		"<p>One <b>t</b>wo<p>three":                                       "One two\nthree",
		"<td>a</td><td>b</td> 1 < 2 &amp; <!-- no --> 3":                  "a b 1 < 2 & 3",
		"<script>no</script>yes<STYLE>no</style >yes":                     "yes yes",
		`<a title="a > b" href=x>link</a>`:                                "link",
		"a<script><!---->b":                                               "a",
		"a<!-->b":                                                         "a b",
		"<svg/>a<svg><path d=M0 /><text>12</text><text>kg</text></svg>b<": "a\n12 kg\nb<",
		"<w:p><w:t>Rev</w:t><w:t>enue</w:t><w:tab/>5</w:p>x</p":           "Revenue 5\nx",
		"<h1>caf&eacute;</h1>\n\n  <div>\u00a0 two   spaces </div>":       "café\ntwo spaces",
	} {
		if got := plain(markup); got != want {
			t.Errorf("%q: got %q, want %q", markup, got, want)
		}
	}
	start := time.Now()
	for _, s := range []string{"<script><!---->", "<a", "<!--", "<a b='", "<p>", "</", "&lt", "<script></", "<svg", "\n ", "`<"} {
		plain(strings.Repeat(s, maxRead/len(s)))
	}
	if d := time.Since(start); d > 30*time.Second { // under 2 on an idle machine; a mistake takes minutes
		t.Errorf("took %s", d)
	}
}

func TestAround(t *testing.T) {
	long := strings.Repeat("x ", 1000) + "the Résumé of the harbour contract" + strings.Repeat(" y", 1000)
	for _, c := range [][3]string{{long, "resume", "… x x x the Résumé of the harbour"}, {long, "contract harb", "… the Résumé of the harbour contract y"}, {"short", "sho", "short"}, {"short", "long", ""}, {"", "x", ""}} {
		words := []string{}
		for _, w := range strings.Fields(c[1]) {
			words = append(words, simple(w))
		}
		if got := around(c[0], words); !strings.HasPrefix(got, c[2]) || (got == "") != (c[2] == "") || len(got) > 320 {
			t.Errorf("%s: got %q", c[1], got)
		}
	}
}
