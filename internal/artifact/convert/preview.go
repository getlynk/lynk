package convert

import (
	"archive/tar"
	"bytes"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
)

func preview(b []byte) (object, string) {
	in := tar.NewReader(bytes.NewReader(b))
	entry := ""
	if os.Mkdir("site", 0700) != nil {
		return no("broken")
	}
	for i := 0; ; i++ {
		h, e := in.Next()
		if e == io.EOF {
			break
		}
		if e != nil || h.Typeflag != tar.TypeReg || !filepath.IsLocal(h.Name) || i >= 5000 {
			return no("broken")
		}
		if i == 0 {
			entry = h.Name
		}
		p := filepath.Join("site", h.Name)
		if os.MkdirAll(filepath.Dir(p), 0700) != nil {
			return no("broken")
		}
		f, e := os.Create(p)
		if e != nil {
			return no("broken")
		}
		_, e = io.Copy(f, in)
		if f.Close() != nil || e != nil {
			return no("broken")
		}
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		return no("broken")
	}
	defer l.Close()
	files := http.FileServer(http.Dir("site"))
	go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'self' data: blob: 'unsafe-inline' 'unsafe-eval'; form-action 'none'; base-uri 'none'")
		files.ServeHTTP(w, r)
	}))
	for name, size := range map[string]string{"desktop": "1376,860", "mobile": "390,760", "picture": "760,502"} {
		if !command("chromium-headless-shell", "--no-sandbox", "--disable-dev-shm-usage", "--disable-gpu", "--disable-background-networking", "--hide-scrollbars", "--window-size="+size, "--virtual-time-budget=2000", "--screenshot=still.png", previewURL(l.Addr().String(), entry)) || !webp("still.png", name+".webp") {
			return no("broken")
		}
	}
	return object{"kind": "picture", "w": 760, "h": 502}, ""
}

func previewURL(host, entry string) string {
	return (&url.URL{Scheme: "http", Host: host, Path: "/" + entry}).String()
}
