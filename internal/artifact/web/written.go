package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"strings"

	"github.com/alecthomas/chroma/v2"
	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
)

// What is written in words and signs is drawn here, from the file itself: code, JSON, notebooks, diagrams, books, and what is in an archive.

// languages are the ends of names that get colours, with what they are to the program that does it.
var languages = map[string]string{"py": "python", "go": "go", "js": "javascript", "mjs": "javascript", "cjs": "javascript", "ts": "typescript", "tsx": "tsx", "jsx": "jsx", "css": "css", "scss": "scss", "rs": "rust", "swift": "swift",
	"kt": "kotlin", "java": "java", "rb": "ruby", "php": "php", "c": "c", "h": "c", "cc": "c++", "cpp": "c++", "hpp": "c++", "cs": "c#", "m": "objective-c", "sh": "bash", "bash": "bash", "zsh": "bash", "ps1": "powershell",
	"sql": "sql", "yaml": "yaml", "yml": "yaml", "toml": "toml", "ini": "ini", "conf": "ini", "xml": "xml", "plist": "xml", "vue": "vue", "svelte": "svelte", "lua": "lua", "r": "r", "tf": "terraform", "dart": "dart", "ex": "elixir",
	"exs": "elixir", "hs": "haskell", "scala": "scala", "pl": "perl", "graphql": "graphql", "proto": "protobuf", "diff": "diff", "patch": "diff", "tex": "tex", "dockerfile": "docker", "makefile": "make"}

func written(ctx context.Context, k family, name string, b []byte) ([]byte, error) {
	switch k {
	case code:
		return []byte("<pre class='code lines'>" + colored(languages[ending(name)], string(bytes.ToValidUTF8(b, []byte("\uFFFD")))) + "</pre>"), nil
	case data:
		return tree(name, b), nil
	case diagram:
		return []byte("<main class=diagram><pre class=mermaid>" + html.EscapeString(string(bytes.ToValidUTF8(b, nil))) + "</pre></main>"), nil
	case notebook:
		return notebookPage(b)
	case book:
		return bookPage(ctx, b)
	}
	return nil, errors.New("nothing draws this")
}

// saying is what of those an agent reads, or a search finds.
func saying(ctx context.Context, k family, b []byte) (string, error) {
	switch k {
	case notebook:
		return notebookText(b)
	case book:
		page, err := bookPage(ctx, b)
		return wordsOf(page), err
	}
	return "", nil
}

// ---- code --------------------------------------------------------------------

var colors = chromahtml.New(chromahtml.WithClasses(true), chromahtml.WithPreWrapper(noPre{}))

type noPre struct{}

func (noPre) Start(bool, string) string { return "" }
func (noPre) End(bool) string           { return "" }

const mostColored = 256 << 10 // finding the words of a language can take long

// colored is code as HTML, one element for each line.
func colored(language, text string) string {
	var l chroma.Lexer
	if language != "" && len(text) <= mostColored {
		l = lexers.Get(language)
	}
	if l != nil {
		if it, err := chroma.Coalesce(l).Tokenise(nil, text); err == nil {
			var out strings.Builder
			if colors.Format(&out, styles.Fallback, it) == nil {
				return out.String()
			}
		}
	}
	var out strings.Builder
	for line := range strings.Lines(text) {
		out.WriteString("<span class=line><span class=cl>" + html.EscapeString(line) + "</span></span>")
	}
	return out.String()
}

// inFences colours code in Markdown, and leaves Mermaid to view/diagram.js.
type inFences struct{}

func (inFences) RegisterFuncs(r renderer.NodeRendererFuncRegisterer) {
	r.Register(ast.KindFencedCodeBlock, func(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		b := n.(*ast.FencedCodeBlock)
		var text strings.Builder
		for i := range b.Lines().Len() {
			at := b.Lines().At(i)
			text.Write(at.Value(source))
		}
		language := strings.ToLower(string(b.Language(source)))
		if language == "mermaid" {
			w.WriteString("<pre class=mermaid>" + html.EscapeString(text.String()) + "</pre>\n")
			return ast.WalkSkipChildren, nil
		}
		if l := languages[language]; l != "" {
			language = l
		}
		w.WriteString("<pre class=code>" + colored(language, text.String()) + "</pre>\n")
		return ast.WalkSkipChildren, nil
	})
}

// ---- JSON --------------------------------------------------------------------

const mostNodes = 30_000

// tree is JSON to fold up. Lines of JSON are one after the other.
func tree(name string, b []byte) []byte {
	var out strings.Builder
	left := mostNodes
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	e := strings.HasSuffix(ending(name), "l") || ending(name) == "ndjson"
	out.WriteString("<main class=tree>")
	for n := 0; ; n++ {
		err := branch(&out, d, "", 0, &left)
		if err == io.EOF && n > 0 {
			break
		}
		if err != nil || left <= 0 || !e && n > 0 { // broken or long: as it is written
			return []byte("<pre class='code lines'>" + colored("json", pretty(b)) + "</pre>")
		}
	}
	out.WriteString("</main>")
	return []byte(out.String())
}

// branch writes one value and what is in it, in the order of the file.
func branch(out *strings.Builder, d *json.Decoder, key string, deep int, left *int) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	if *left--; *left <= 0 || deep > 100 {
		*left = 0
		return nil
	}
	name := ""
	if key != "" {
		name = "<b>" + html.EscapeString(key) + "</b>"
	}
	if open, ok := t.(json.Delim); ok {
		var in strings.Builder
		n, list := 0, open == '['
		for d.More() {
			k := ""
			if !list {
				t, err := d.Token()
				if err != nil {
					return err
				}
				k, _ = t.(string)
				if k == "" {
					k = `""`
				}
			}
			if err := branch(&in, d, k, deep+1, left); err != nil || *left <= 0 {
				return err
			}
			n++
		}
		if _, err := d.Token(); err != nil {
			return err
		}
		what := map[bool]string{true: "item", false: "field"}[list]
		if n != 1 {
			what += "s"
		}
		if n == 0 {
			fmt.Fprintf(out, "<div>%s<i>%s</i></div>", name, map[bool]string{true: "[ ]", false: "{ }"}[list])
			return nil
		}
		unfolded := ""
		if deep < 2 || deep < 4 && n <= 8 {
			unfolded = " open"
		}
		fmt.Fprintf(out, "<details%s><summary>%s<i>%d %s</i></summary>%s</details>", unfolded, name, n, what, in.String())
		return nil
	}
	kind, text := "l", fmt.Sprint(t)
	switch v := t.(type) {
	case string:
		kind = "s"
		if strings.HasPrefix(v, "https://") && !strings.ContainsAny(v, " \n") {
			text = v
			fmt.Fprintf(out, "<div>%s<a class=s href='%s' target=_blank rel=noopener>%s</a></div>", name, html.EscapeString(v), html.EscapeString(v))
			return nil
		}
	case json.Number:
		kind = "n"
	case nil:
		text = "null"
	}
	fmt.Fprintf(out, "<div>%s<span class=%s>%s</span></div>", name, kind, html.EscapeString(text))
	return nil
}

// pretty is JSON with one thing on each line, which is what two versions are compared by.
func pretty(b []byte) string {
	var out bytes.Buffer
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if json.Indent(&out, b, "", "  ") != nil {
		return string(bytes.ToValidUTF8(b, []byte("\uFFFD")))
	}
	return out.String()
}
