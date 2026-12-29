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
