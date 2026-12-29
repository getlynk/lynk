package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/url"
	"path"
	"strings"
)

const (
	mostChapter  = 4 << 20
	mostBook     = 12 << 20
	mostPictures = 24 << 20
)

// bookPage puts the chapters of an EPUB one after the other.
func bookPage(ctx context.Context, b []byte) ([]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, err
	}
	files := map[string]*zip.File{}
	for _, f := range z.File {
		files[path.Clean(f.Name)] = f
	}
	budget := int64(mostBook + mostPictures)
	read := func(name string, most int64) ([]byte, error) {
		f := files[path.Clean(name)]
		if f == nil {
			return nil, errors.New("a book without " + name)
		}
		most = min(most, budget)
		if most <= 0 || f.UncompressedSize64 > uint64(most) {
			return nil, errors.New("book is too large")
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer r.Close()
		out, err := io.ReadAll(io.LimitReader(cancelReader{ctx, r}, most+1))
		budget -= int64(len(out))
		if err == nil && int64(len(out)) > most {
			err = errors.New("too large: " + name)
		}
		return out, err
	}
	var box struct {
		Root []struct {
			Path string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	raw, err := read("META-INF/container.xml", 1<<20)
	if err != nil {
		return nil, err
	}
	if err := xml.Unmarshal(raw, &box); err != nil || len(box.Root) == 0 {
		return nil, errors.New("a book that doesn't say where it starts")
	}
	var plan struct {
		Title string `xml:"metadata>title"`
		By    string `xml:"metadata>creator"`
		Items []struct {
			ID   string `xml:"id,attr"`
			Href string `xml:"href,attr"`
			Type string `xml:"media-type,attr"`
		} `xml:"manifest>item"`
		Spine []struct {
			ID string `xml:"idref,attr"`
		} `xml:"spine>itemref"`
	}
	if raw, err = read(box.Root[0].Path, 8<<20); err != nil {
		return nil, err
	}
	if err := xml.Unmarshal(raw, &plan); err != nil {
		return nil, err
	}
	types, at := map[string]string{}, map[string]string{}
	in := func(base, href string) string {
		href, _, _ = strings.Cut(href, "#")
		href, _, _ = strings.Cut(href, "?")
		if u, err := url.PathUnescape(href); err == nil {
			href = u
		}
		return path.Join(path.Dir(base), href)
	}
	for _, i := range plan.Items {
		p := in(box.Root[0].Path, i.Href)
		at[i.ID], types[p] = p, i.Type
	}
	var out strings.Builder
	out.WriteString("<main class=book>")
	if plan.Title != "" {
		fmt.Fprintf(&out, "<header><h1>%s</h1><p>%s</p></header>", html.EscapeString(plan.Title), html.EscapeString(plan.By))
	}
	left := mostPictures
	for i, ref := range plan.Spine {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if i >= 5000 || budget <= 0 {
			break
		}
		name := at[ref.ID]
		raw, err := read(name, mostChapter)
		if err != nil {
			continue
		}
		done := clean(string(decoded(raw)), func(src string) string {
			p := in(name, src)
			if !strings.HasPrefix(types[p], "image/") {
				return ""
			}
			raw, err := read(p, int64(left))
			if err != nil {
				return ""
			}
			left -= len(raw)
			return "data:" + types[p] + ";base64," + base64.StdEncoding.EncodeToString(raw)
		})
		if out.WriteString("<article>" + done + "</article>"); out.Len() > mostBook+mostPictures*2 {
			break
		}
	}
	out.WriteString("</main>")
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return []byte(out.String()), nil
}
