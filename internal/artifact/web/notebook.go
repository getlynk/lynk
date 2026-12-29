package web

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
)

type lines string // text that is one string or a list of them

func (l *lines) UnmarshalJSON(b []byte) error {
	var all []string
	if json.Unmarshal(b, &all) == nil {
		*l = lines(strings.Join(all, ""))
		return nil
	}
	var one string
	if json.Unmarshal(b, &one) == nil {
		*l = lines(one)
	}
	return nil
}

type notebookFile struct {
	Cells []struct {
		Kind    string `json:"cell_type"`
		Source  lines  `json:"source"`
		Count   *int   `json:"execution_count"`
		Outputs []struct {
			Kind  string           `json:"output_type"`
			Text  lines            `json:"text"`
			Data  map[string]lines `json:"data"`
			Trace []string         `json:"traceback"`
			Name  string           `json:"ename"`
			Value string           `json:"evalue"`
		} `json:"outputs"`
		Attachments map[string]map[string]lines `json:"attachments"`
	} `json:"cells"`
	Meta struct {
		Kernel struct {
			Language string `json:"language"`
		} `json:"kernelspec"`
		Info struct {
			Name string `json:"name"`
		} `json:"language_info"`
	} `json:"metadata"`
}

var ansi = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")

func readNotebook(b []byte) (n notebookFile, language string, err error) {
	if err := json.Unmarshal(b, &n); err != nil {
		return n, "", err
	}
	if n.Cells == nil {
		return n, "", errors.New("not a notebook of version 4")
	}
	language = strings.ToLower(or(n.Meta.Info.Name, or(n.Meta.Kernel.Language, "python")))
	return n, language, nil
}

const mostOutput = 200 << 10 // letters of one

func notebookPage(b []byte) ([]byte, error) {
	n, language, err := readNotebook(b)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	out.WriteString("<main class=notebook>")
	for _, c := range n.Cells {
		switch c.Kind {
		case "markdown":
			page, err := rendered([]byte(c.Source))
			if err != nil || page == nil {
				page = []byte("<pre>" + html.EscapeString(string(c.Source)) + "</pre>")
			}
			text := string(page)
			for name, data := range c.Attachments {
				for kind, d := range data {
					if strings.HasPrefix(kind, "image/") {
						text = strings.ReplaceAll(text, `src="attachment:`+url.PathEscape(name)+`"`, `src="`+picture64(kind, string(d))+`"`)
					}
				}
			}
			out.WriteString("<article>" + text + "</article>")
		case "code":
			fmt.Fprintf(&out, "<pre class='code cell'>%s</pre>", colored(language, string(c.Source)))
			for _, o := range c.Outputs {
				text := string(o.Text)
				if len(o.Trace) > 0 || o.Name != "" {
					text = or(strings.Join(o.Trace, "\n"), o.Name+": "+o.Value)
				}
				if o.Data != nil {
					if done := bestOf(o.Data); done != "" {
						out.WriteString("<div class=out>" + done + "</div>")
						continue
					}
					text = string(o.Data["text/plain"])
				}
				if text = ansi.ReplaceAllString(text, ""); strings.TrimSpace(text) != "" {
					class := "out"
					if o.Kind == "error" {
						class = "out wrong"
					}
					cut := ""
					if len(text) > mostOutput {
						text, cut = strings.ToValidUTF8(text[:mostOutput], ""), "\n…"
					}
					fmt.Fprintf(&out, "<pre class='%s'>%s%s</pre>", class, html.EscapeString(text), cut)
				}
			}
		default:
			fmt.Fprintf(&out, "<pre>%s</pre>", html.EscapeString(string(c.Source)))
		}
	}
	out.WriteString("</main>")
	return []byte(out.String()), nil
}

// bestOf picks the form of an output that says most without running anything.
func bestOf(data map[string]lines) string {
	for _, kind := range []string{"image/png", "image/jpeg", "image/svg+xml"} {
		if d := string(data[kind]); d != "" {
			return "<img alt='A picture that the code made' src='" + picture64(kind, d) + "'>"
		}
	}
	if d := string(data["text/html"]); d != "" && len(d) < 5<<20 {
		if done := clean(d, nil); strings.TrimSpace(wordsOf([]byte(done))) != "" || strings.Contains(done, "<img") {
			return done
		}
	}
	if d := string(data["text/markdown"]); d != "" {
		if page, err := rendered([]byte(d)); err == nil && page != nil {
			return string(page)
		}
	}
	return ""
}

func picture64(kind, d string) string {
	if kind == "image/svg+xml" {
		return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(d))
	}
	d = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '+' || r == '/' || r == '=' {
			return r
		}
		return -1
	}, d)
	return "data:" + map[string]string{"image/jpeg": "image/jpeg", "image/gif": "image/gif", "image/webp": "image/webp"}[kind] + map[bool]string{true: "image/png"}[kind != "image/jpeg" && kind != "image/gif" && kind != "image/webp"] + ";base64," + d
}

func notebookText(b []byte) (string, error) {
	n, language, err := readNotebook(b)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for i, c := range n.Cells {
		if c.Kind != "code" {
			out.WriteString(strings.TrimSpace(string(c.Source)) + "\n\n")
			continue
		}
		fmt.Fprintf(&out, "Cell %d:\n\n```%s\n%s\n```\n\n", i+1, language, strings.TrimSpace(string(c.Source)))
		for _, o := range c.Outputs {
			text := or(string(o.Text), or(string(o.Data["text/plain"]), or(strings.Join(o.Trace, "\n"), "")))
			if text = strings.TrimSpace(ansi.ReplaceAllString(text, "")); len(text) > 5000 {
				text = strings.ToValidUTF8(text[:5000], "") + "\n…"
			}
			if text != "" {
				out.WriteString("Output:\n\n```\n" + text + "\n```\n\n")
			}
		}
	}
	return strings.TrimSpace(out.String()) + "\n", nil
}
