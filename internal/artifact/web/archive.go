package web

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"fmt"
	"html"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

type entry struct {
	name string
	size float64
	at   time.Time
}

const mostEntries = 5000

type cancelReader struct {
	ctx context.Context
	r   io.Reader
}

func (r cancelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// listed says what is in an archive without unpacking more than the names.
func listed(ctx context.Context, name string, o *os.File) (out []entry, more int, all float64, err error) {
	add := func(e entry) {
		all += e.size
		if len(out) >= mostEntries {
			more++
			return
		}
		e.name = strings.ToValidUTF8(e.name, "\uFFFD")
		out = append(out, e)
	}
	if ending(name) == "zip" {
		st, err := o.Stat()
		if err != nil {
			return nil, 0, 0, err
		}
		z, err := zip.NewReader(o, st.Size())
		if err != nil {
			return nil, 0, 0, err
		}
		for _, f := range z.File {
			if ctx.Err() != nil {
				return nil, 0, 0, ctx.Err()
			}
			if !strings.HasSuffix(f.Name, "/") {
				add(entry{f.Name, float64(f.UncompressedSize64), f.Modified})
			}
		}
	} else {
		var r io.Reader = o
		if ending(name) == "tgz" {
			z, err := gzip.NewReader(r)
			if err != nil {
				return nil, 0, 0, err
			}
			defer z.Close()
			r = cancelReader{ctx, io.LimitReader(z, 64<<20)}
		}
		// Keep plain tar files seekable so large entries can be skipped.
		t := tar.NewReader(r)
		for ctx.Err() == nil {
			h, err := t.Next()
			if err == io.EOF {
				break
			} else if err != nil {
				if len(out) == 0 {
					return nil, 0, 0, err
				}
				break
			}
			if h.Typeflag == tar.TypeReg {
				add(entry{h.Name, float64(h.Size), h.ModTime})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b entry) int { return strings.Compare(path.Dir(a.name), path.Dir(b.name)) })
	return out, more, all, ctx.Err()
}

func archiveText(ctx context.Context, name string, o *os.File) (string, error) {
	list, _, _, err := listed(ctx, name, o)
	var out strings.Builder
	for _, e := range list {
		fmt.Fprintf(&out, "- %s (%s)\n", e.name, byteSize(e.size))
	}
	return out.String(), err
}

func archivePage(ctx context.Context, name string, o *os.File) ([]byte, error) {
	list, more, all, err := listed(ctx, name, o)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	folder := "."
	n := len(list) + more
	fmt.Fprintf(&out, "<main class=archive><p>%d %s, %s unpacked</p><table>", n, map[bool]string{true: "file", false: "files"}[n == 1], byteSize(all))
	for _, e := range list {
		if d := path.Dir(e.name); d != folder {
			folder = d
			fmt.Fprintf(&out, "<tr><th colspan=2>%s</th></tr>", html.EscapeString(strings.TrimPrefix(d, "./")))
		}
		fmt.Fprintf(&out, "<tr><td>%s</td><td>%s</td></tr>", html.EscapeString(path.Base(e.name)), byteSize(e.size))
	}
	out.WriteString("</table>")
	if more > 0 {
		fmt.Fprintf(&out, "<p>And %d more.</p>", more)
	}
	out.WriteString("</main>")
	return []byte(out.String()), nil
}
