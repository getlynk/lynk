// Package convert runs inside the networkless document image.
package convert

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/cli"
)

//go:embed profile.xcu
var profile []byte

type object = map[string]any
type list = []any

var Command = cli.Command{Noun: "admin", Verb: "convert", Hidden: true, Early: true, Args: []cli.Arg{cli.Word("ext", "EXT", "")}, Run: run}

func run(c *cli.Ctx) error {
	ext := c.Text("ext")
	if os.Getenv("LYNK_OFFLINE") != "1" || !regexp.MustCompile(`^[a-z0-9]{1,8}$`).MatchString(ext) {
		return errors.New("only inside the offline document image")
	}
	if err := os.Mkdir("made", 0700); err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(c.In, 200<<20+1))
	if err != nil {
		return err
	}
	data, text := makeDocument(ext, b)
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := errors.Join(os.WriteFile("made/made.json", raw, 0600), os.WriteFile("made/text", []byte(text), 0600)); err != nil {
		return err
	}
	out := tar.NewWriter(c.Out)
	files, err := os.ReadDir("made")
	if err != nil {
		return err
	}
	for _, f := range files {
		if !f.Type().IsRegular() {
			continue
		}
		p, err := os.ReadFile("made/" + f.Name())
		if err != nil {
			return err
		}
		if err := out.WriteHeader(&tar.Header{Name: f.Name(), Size: int64(len(p)), Mode: 0600}); err != nil {
			return err
		}
		if _, err := out.Write(p); err != nil {
			return err
		}
	}
	return out.Close()
}
func no(why string) (object, string)           { return object{"kind": "no", "why": why}, "" }
func command(name string, args ...string) bool { return exec.Command(name, args...).Run() == nil }
func office(file, target string) string {
	out, err := exec.Command("soffice", "-env:UserInstallation=file:///tmp/profile", "--headless", "--norestore", "--nologo", "--nodefault", "--convert-to", target, file).CombinedOutput()
	if bytes.Contains(bytes.ToLower(out), []byte("password")) {
		return "password"
	}
	if err != nil {
		return "broken"
	}
	return ""
}
func group(ext, group string) bool { return slices.Contains(strings.Fields(group), ext) }
func makeDocument(ext string, b []byte) (object, string) {
	if len(b) == 0 {
		return no("empty")
	}
	if len(b) > 200<<20 {
		return no("large")
	}
	if ext == "preview" {
		return preview(b)
	}
	file := "in." + ext
	if os.WriteFile(file, b, 0600) != nil {
		return no("large")
	}
	switch {
	case ext == "pdf":
		return pages(file, "pages", nil, "")
	case group(ext, "sqlite sqlite3 db"):
		return database(file)
	case group(ext, "heic heif tif tiff mp4 mov m4v webm mkv avi mp3 m4a wav flac ogg oga opus aac"):
		return media(file, ext)
	}
	if bytes.HasPrefix(b, []byte{0xd0, 0xcf}) && bytes.Contains(b, []byte(strings.Join(strings.Split("EncryptedPackage", ""), "\x00"))) {
		return no("password")
	}
	if bytes.HasPrefix(b, []byte("PK")) {
		z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			return no("broken")
		}
		var total uint64
		for _, f := range z.File {
			if f.UncompressedSize64 > 1500<<20-total {
				return no("large")
			}
			total += f.UncompressedSize64
		}
		if bytes.Contains(member(file, "META-INF/manifest.xml"), []byte("encryption-data")) {
			return no("password")
		}
	} else if group(ext, "docx docm pptx pptm xlsx xlsm odt odp ods") && !bytes.HasPrefix(b, []byte{0xd0, 0xcf}) {
		return no("broken")
	}
	if os.MkdirAll("profile/user", 0700) != nil || os.WriteFile("profile/user/registrymodifications.xcu", profile, 0600) != nil {
		return no("broken")
	}
	if group(ext, "xlsx xlsm xlsb xltx xltm xls xlt ods ots fods") {
		if ext == "ods" {
			if os.Mkdir("source", 0700) != nil || os.Rename(file, "source/in.ods") != nil {
				return no("broken")
			}
			file = "source/in.ods"
		}
		if why := office(file, "ods"); why != "" {
			return no(why)
		}
		return workbook("in.ods", file)
	}
	if why := office(file, "pdf"); why != "" {
		return no(why)
	}
	if group(ext, "pptx pptm ppsx ppsm potx potm ppt pps pot odp otp fodp") {
		if !strings.HasSuffix(ext, "x") {
			if office(file, "pptx") == "" {
				file = "in.pptx"
			}
		}
		return pages("in.pdf", "slides", notes(file), "")
	}
	if ext != "docx" && ext != "docm" {
		if office(file, "docx") == "" {
			file = "in.docx"
		}
	}
	return pages("in.pdf", "pages", nil, prose(file))
}
func member(file, name string) []byte {
	z, e := zip.OpenReader(file)
	if e != nil {
		return nil
	}
	defer z.Close()
	f, e := z.Open(name)
	if e != nil {
		return nil
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 64<<20))
	return b
}
func media(file, ext string) (object, string) {
	kind := "media"
	ff := func(args ...string) bool {
		return command("ffmpeg", append([]string{"-loglevel", "error", "-nostdin", "-protocol_whitelist", "file"}, append(args, "-frames:v", "1", "-y", "still.png")...)...)
	}
	switch {
	case group(ext, "heic heif tif tiff"):
		kind = "picture"
		if ext == "heic" || ext == "heif" {
			if !command("heif-convert", file, "image.png") {
				return no("broken")
			}
			file = "image.png"
		}
		command("convert", file+"[0]", "-auto-orient", "-thumbnail", "3000x3000>", "still.png")
	case group(ext, "mp4 mov m4v webm mkv avi"):
		for _, at := range []string{"3", "0"} {
			ff("-ss", at, "-i", file, "-vf", "scale='min(1280,iw)':-2")
			if _, e := os.Stat("still.png"); e == nil {
				break
			}
		}
	default:
		ff("-i", file, "-filter_complex", "aformat=channel_layouts=mono,compand=gain=4,showwavespic=s=1440x480:colors=0x5f5f5f:scale=sqrt")
	}
	if !webp("still.png", "picture.webp") {
		return no("broken")
	}
	size, _ := exec.Command("identify", "-format", "%w %h", "still.png").Output()
	var w, h int
	fmt.Sscan(string(size), &w, &h)
	return object{"kind": kind, "w": w, "h": h}, ""
}
func webp(file, out string) bool { return webpContext(context.Background(), file, out) }
func webpContext(ctx context.Context, file, out string) bool {
	command := func(name string, args ...string) bool { return exec.CommandContext(ctx, name, args...).Run() == nil }
	if !command("cwebp", "-quiet", "-lossless", "-m", "2", file, "-o", "made/"+out) {
		return false
	}
	if st, e := os.Stat("made/" + out); e == nil && st.Size() > 400000 {
		return command("cwebp", "-quiet", "-q", "88", file, "-o", "made/"+out)
	}
	return true
}

type page struct {
	Width  float64 `xml:"width,attr"`
	Height float64 `xml:"height,attr"`
	Words  []struct {
		X    float64 `xml:"xMin,attr"`
		Y    float64 `xml:"yMin,attr"`
		R    float64 `xml:"xMax,attr"`
		B    float64 `xml:"yMax,attr"`
		Text string  `xml:",chardata"`
	} `xml:"word"`
}

func pages(file, kind string, notes []string, prose string) (object, string) {
	info, err := exec.Command("pdfinfo", file).CombinedOutput()
	if err != nil {
		if bytes.Contains(info, []byte("password")) {
			return no("password")
		}
		return no("broken")
	}
	m := regexp.MustCompile(`(?m)^Pages:\s+(\d+)`).FindSubmatch(info)
	if m == nil {
		return no("broken")
	}
	n, _ := strconv.Atoi(string(m[1]))
	b, e := exec.Command("pdftotext", "-raw", "-bbox", "-l", "400", file, "-").Output()
	var doc struct {
		Pages []page `xml:"body>doc>page"`
	}
	if e != nil || xml.Unmarshal(b, &doc) != nil || len(doc.Pages) == 0 {
		return no("broken")
	}
	out := make([]object, len(doc.Pages))
	links, _ := exec.Command("pdftohtml", "-xml", "-i", "-hidden", "-zoom", "1", "-l", "400", "-stdout", file).Output()
	pages := tree(links).all("page")
	var text strings.Builder
	var wg sync.WaitGroup
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	slots := make(chan struct{}, 3)
	internalLink := regexp.MustCompile(`^[^:/]*\.html#([1-9][0-9]*)$`)
	for i, p := range doc.Pages {
		slots <- struct{}{}
		if ctx.Err() != nil {
			out = out[:i]
			break
		}
		label := "Page"
		if kind == "slides" {
			label = "Slide"
		}
		fmt.Fprintf(&text, "## %s %d\n\n", label, i+1)
		words := []list{}
		line, block := 0, 0
		for k, w := range p.Words[:min(len(p.Words), 60000)] {
			if k > 0 {
				prev := p.Words[k-1]
				if w.Y < prev.Y-2 || w.Y > prev.Y+(prev.B-prev.Y)*0.5 {
					line++
					text.WriteByte('\n')
					if w.Y < prev.Y-2 || w.Y > prev.B+(prev.B-prev.Y)*0.7 {
						block++
						text.WriteByte('\n')
					}
				} else {
					text.WriteByte(' ')
				}
			}
			words = append(words, list{w.X, w.Y, w.R - w.X, w.B - w.Y, w.Text, line, block})
			text.WriteString(w.Text)
		}
		text.WriteString("\n\n")
		obj := object{"w": p.Width, "h": p.Height, "words": words, "links": []list{}}
		if i < len(pages) {
			spots := []list{}
			for _, t := range pages[i].all("text") {
				href := t.first("a").attr["href"]
				if m := internalLink.FindStringSubmatch(href); m != nil {
					href = "#p" + m[1]
				} else if !strings.HasPrefix(href, "https://") && !strings.HasPrefix(href, "http://") && !strings.HasPrefix(href, "mailto:") {
					continue
				}
				spots = append(spots, list{t.number("left", 0), t.number("top", 0), t.number("width", 0), t.number("height", 0), href})
			}
			obj["links"] = spots
		}
		if i < len(notes) && notes[i] != "" {
			obj["notes"] = notes[i]
			text.WriteString("Notes: " + notes[i] + "\n\n")
		}
		out[i] = obj
		wg.Go(func() {
			defer func() { <-slots }()
			num := strconv.Itoa(i + 1)
			name := "p" + num
			defer os.Remove(name + ".png")
			width := 1600.
			if p.Width > p.Height {
				width = 1920
			}
			dpi := min(width*72/max(1, p.Width), 6000*72/max(1, p.Height))
			if exec.CommandContext(ctx, "pdftoppm", "-f", num, "-l", num, "-r", fmt.Sprintf("%.4f", dpi), "-singlefile", "-png", file, name).Run() != nil || !webpContext(ctx, name+".png", name+".webp") {
				obj["failed"] = true
				return
			}
			b, _ := os.ReadFile("made/" + name + ".webp")
			obj["look"] = fmt.Sprintf("%x", sha256.Sum256(b))[:16]
		})
	}
	wg.Wait()
	if !slices.ContainsFunc(out, func(p object) bool { return p["failed"] != true }) {
		if ctx.Err() != nil {
			return no("large")
		}
		return no("broken")
	}
	if prose == "" {
		prose = text.String()
	}
	return object{"kind": kind, "total": n, "pages": out}, prose
}
