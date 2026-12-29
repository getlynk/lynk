package machine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getlynk/lynk/internal/testnet"
)

func TestCleanAliasedTempDir(t *testing.T) {
	w := testnet.New(t, "one")
	d := w.Start("one", nil)
	t.Setenv("HOME", d.Home)
	tmp := t.TempDir()
	link := filepath.Join(t.TempDir(), "alias")
	if e := os.Symlink(tmp, link); e != nil {
		t.Fatal(e)
	}
	t.Setenv("TMPDIR", link)
	past := time.Now().Add(-25 * time.Hour)
	for _, s := range []string{"go-build-old", "lynk-test-old", "lynk-test-new", "keep"} {
		p := filepath.Join(tmp, s)
		if e := os.Mkdir(p, 0700); e != nil {
			t.Fatal(e)
		}
		if s != "lynk-test-new" {
			if e := os.Chtimes(p, past, past); e != nil {
				t.Fatal(e)
			}
		}
	}
	var out strings.Builder
	_ = cleanup(t.Context(), d.Node, true, func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) })
	for _, name := range []string{"go-build-old", "lynk-test-old", "lynk-test-new", "keep"} {
		if strings.Contains(out.String(), "/"+name+"\n") != strings.HasSuffix(name, "-old") {
			t.Error(name, out.String())
		}
		if _, err := os.Stat(filepath.Join(tmp, name)); err != nil {
			t.Error(err)
		}
	}
}
