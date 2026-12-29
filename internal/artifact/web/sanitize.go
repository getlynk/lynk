package web

import (
	"fmt"
	"html"
	"strings"

	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var allowed = func() map[atom.Atom]bool {
	out := map[atom.Atom]bool{}
	for _, n := range strings.Fields("table thead tbody tfoot tr th td caption colgroup col div p span b i strong em u s sub sup small code pre kbd br hr ul ol li dl dt dd h1 h2 h3 h4 h5 h6 blockquote a img figure figcaption section article mark cite q abbr") {
		out[atom.Lookup([]byte(n))] = true
	}
	return out
}()

// hollow are the elements whose content isn't for readers either.
var hollow = map[atom.Atom]bool{atom.Script: true, atom.Style: true, atom.Template: true, atom.Head: true, atom.Title: true, atom.Iframe: true, atom.Object: true, atom.Svg: true, atom.Math: true, atom.Noscript: true, atom.Textarea: true, atom.Select: true, atom.Button: true}

// clean keeps the text, tables, lists and pictures of some HTML and nothing that acts or changes the page around it.
// picture turns the address of an image into one that works here, or "".
func clean(text string, picture func(src string) string) string {
	list, err := nethtml.ParseFragment(strings.NewReader(text), &nethtml.Node{Type: nethtml.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		return ""
	}
	var out strings.Builder
	var walk func(n *nethtml.Node, deep int)
	walk = func(n *nethtml.Node, deep int) {
		if n.Type == nethtml.TextNode {
			out.WriteString(html.EscapeString(n.Data))
			return
		}
		if n.Type != nethtml.ElementNode && n.Type != nethtml.DocumentNode || hollow[n.DataAtom] || deep > 200 {
			return
		}
		keep := n.Type == nethtml.ElementNode && allowed[n.DataAtom]
		if keep {
			out.WriteString("<" + n.Data)
			for _, a := range n.Attr {
				v := a.Val
				switch {
				case a.Key == "dir" && (v == "rtl" || v == "ltr" || v == "auto"):
				case a.Key == "colspan" || a.Key == "rowspan" || a.Key == "alt" || a.Key == "title":
				case a.Key == "href" && (strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "mailto:")):
					out.WriteString(` target="_blank" rel="noopener"`)
				case a.Key == "src" && n.DataAtom == atom.Img:
					if !strings.HasPrefix(v, "data:image/") {
						if picture == nil {
							continue
						}
						if v = picture(v); v == "" {
							continue
						}
					}
				default:
					continue
				}
				fmt.Fprintf(&out, ` %s="%s"`, a.Key, html.EscapeString(v))
			}
			out.WriteString(">")
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, deep+1)
		}
		if keep && n.DataAtom != atom.Br && n.DataAtom != atom.Hr && n.DataAtom != atom.Img && n.DataAtom != atom.Col {
			out.WriteString("</" + n.Data + ">")
		}
	}
	for _, n := range list {
		walk(n, 0)
	}
	return out.String()
}

// wordsOf is what a page of ours says, a line for each paragraph.
func wordsOf(page []byte) string {
	d := parse(page, func(string) string { return "" })
	var out strings.Builder
	for i, w := range d.words {
		if i > 0 && w.block != d.words[i-1].block {
			out.WriteString("\n")
		} else if i > 0 && !w.glued {
			out.WriteString(" ")
		}
		out.WriteString(w.text)
	}
	return out.String()
}
