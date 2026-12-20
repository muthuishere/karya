package webfetch

import (
	"bytes"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

const (
	// maxHTML is how much HTML is converted; the rest is cut with a note.
	maxHTML = 1 << 20
	// maxDepth: deeper nesting is flattened to its text.
	maxDepth = 200
)

var skipTags = map[string]bool{"script": true, "style": true, "noscript": true, "iframe": true,
	"template": true, "svg": true, "head": true, "object": true, "embed": true, "canvas": true}

// ToMarkdown converts an HTML document to markdown. Links and images are
// made absolute against base. If the HTML cannot be parsed, the raw HTML is
// returned.
func ToMarkdown(src []byte, base *url.URL) (md string, title string) {
	note := ""
	if len(src) > maxHTML {
		src = src[:maxHTML]
		note = "\n\n[Page truncated: only the first 1 MB of HTML was converted.]"
	}
	doc, err := html.Parse(bytes.NewReader(src))
	if err != nil {
		return string(src) + note, ""
	}
	c := &conv{base: base}
	if t := findTag(doc, "title"); t != nil {
		title = strings.TrimSpace(nodeText(t))
	}
	root := doc
	if b := findTag(doc, "body"); b != nil {
		root = b
	}
	c.children(root, 0)
	return tidy(c.b.String()) + note, title
}

type conv struct {
	b    strings.Builder
	base *url.URL
	list []listState
}

type listState struct {
	ordered bool
	n       int
}

func (c *conv) abs(h string) string {
	if c.base == nil || h == "" {
		return h
	}
	u, err := url.Parse(strings.TrimSpace(h))
	if err != nil {
		return h
	}
	return c.base.ResolveReference(u).String()
}

func (c *conv) children(n *html.Node, depth int) {
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		c.node(ch, depth+1)
	}
}

func (c *conv) block(s string) {
	c.b.WriteString("\n\n")
	c.b.WriteString(s)
	c.b.WriteString("\n\n")
}

func (c *conv) node(n *html.Node, depth int) {
	switch n.Type {
	case html.TextNode:
		c.b.WriteString(collapse(n.Data))
		return
	case html.ElementNode:
	default:
		c.children(n, depth)
		return
	}
	tag := n.Data
	if skipTags[tag] || hasAttr(n, "hidden") || attrOf(n, "aria-hidden") == "true" {
		return
	}
	if depth > maxDepth {
		c.b.WriteString(collapse(nodeText(n)))
		return
	}
	switch tag {
	case "h1", "h2", "h3", "h4", "h5", "h6":
		lvl := int(tag[1] - '0')
		c.block(strings.Repeat("#", lvl) + " " + strings.TrimSpace(collapse(nodeText(n))))
	case "p", "div", "section", "article", "main", "header", "footer", "nav", "aside", "form", "figure", "dl":
		c.b.WriteString("\n\n")
		c.children(n, depth)
		c.b.WriteString("\n\n")
	case "br":
		c.b.WriteString("  \n")
	case "hr":
		c.block("---")
	case "strong", "b":
		c.wrap(n, depth, "**")
	case "em", "i":
		c.wrap(n, depth, "_")
	case "code":
		t := nodeText(n)
		if t != "" {
			c.b.WriteString("`" + t + "`")
		}
	case "pre":
		lang := ""
		if cd := findTag(n, "code"); cd != nil {
			for _, f := range strings.Fields(attrOf(cd, "class")) {
				if l, ok := strings.CutPrefix(f, "language-"); ok {
					lang = l
				}
			}
		}
		c.block("```" + lang + "\n" + strings.TrimRight(nodeText(n), "\n") + "\n```")
	case "a":
		inner := strings.TrimSpace(c.sub(n, depth))
		h := attrOf(n, "href")
		if strings.TrimSpace(h) == "" || hasScheme(h, "javascript:") || inner == "" {
			c.b.WriteString(inner)
			return
		}
		fmt.Fprintf(&c.b, "[%s](%s)", inner, c.abs(h))
	case "img":
		if src := attrOf(n, "src"); strings.TrimSpace(src) != "" && !hasScheme(src, "data:") {
			fmt.Fprintf(&c.b, "![%s](%s)", attrOf(n, "alt"), c.abs(src))
		}
	case "ul", "ol":
		if len(c.list) == 0 { // a nested list's items follow their parent line directly (a blank line would eat their indent)
			c.b.WriteString("\n")
		}
		c.list = append(c.list, listState{ordered: tag == "ol"})
		c.children(n, depth)
		c.list = c.list[:len(c.list)-1]
		c.b.WriteString("\n")
	case "li":
		ind := strings.Repeat("  ", max(0, len(c.list)-1))
		mark := "- "
		if len(c.list) > 0 && c.list[len(c.list)-1].ordered {
			c.list[len(c.list)-1].n++
			mark = fmt.Sprintf("%d. ", c.list[len(c.list)-1].n)
		}
		c.b.WriteString("\n" + ind + mark + strings.TrimSpace(c.sub(n, depth)))
	case "blockquote":
		inner := tidy(c.sub(n, depth))
		lines := strings.Split(inner, "\n")
		for i, l := range lines {
			lines[i] = "> " + l
		}
		c.block(strings.Join(lines, "\n"))
	case "table":
		c.block(c.table(n))
	default:
		c.children(n, depth)
	}
}

func (c *conv) wrap(n *html.Node, depth int, m string) {
	inner := strings.TrimSpace(c.sub(n, depth))
	if inner != "" {
		c.b.WriteString(m + inner + m)
	}
}

// sub renders n's children into a separate buffer.
func (c *conv) sub(n *html.Node, depth int) string {
	saved := c.b
	c.b = strings.Builder{}
	c.children(n, depth)
	out := c.b.String()
	c.b = saved
	return out
}

func (c *conv) table(t *html.Node) string {
	var rows [][]string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			if ch.Type != html.ElementNode {
				continue
			}
			if ch.Data == "table" { // nested tables become text
				continue
			}
			if ch.Data == "tr" {
				var row []string
				for cell := ch.FirstChild; cell != nil; cell = cell.NextSibling {
					if cell.Type == html.ElementNode && (cell.Data == "td" || cell.Data == "th") {
						s := strings.TrimSpace(strings.ReplaceAll(tidy(c.sub(cell, 0)), "\n", " "))
						row = append(row, strings.ReplaceAll(s, "|", `\|`))
					}
				}
				if len(row) > 0 {
					rows = append(rows, row)
				}
				continue
			}
			walk(ch)
		}
	}
	walk(t)
	if len(rows) == 0 {
		return ""
	}
	cols := 0
	for _, r := range rows {
		cols = max(cols, len(r))
	}
	var b strings.Builder
	for i, r := range rows {
		for len(r) < cols {
			r = append(r, "")
		}
		b.WriteString("| " + strings.Join(r, " | ") + " |\n")
		if i == 0 {
			b.WriteString("|" + strings.Repeat(" --- |", cols) + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

var spaceRun = regexp.MustCompile(`[ \t\r\n\f]+`)

func collapse(s string) string { return spaceRun.ReplaceAllString(s, " ") }

var blankRun = regexp.MustCompile(`\n[ \t]*(\n[ \t]*)+`)

// tidy trims trailing spaces and squeezes runs of blank lines to one.
func tidy(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if strings.HasSuffix(l, "  ") && strings.TrimSpace(l) != "" {
			lines[i] = strings.TrimRight(l, " ") + "  " // keep a markdown line break
			continue
		}
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(blankRun.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

func findTag(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := findTag(c, tag); f != nil {
			return f
		}
	}
	return nil
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.ElementNode && skipTags[x.Data] && x.Data != "head" {
			return
		}
		if x.Type == html.TextNode {
			b.WriteString(x.Data)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func attrOf(n *html.Node, k string) string {
	for _, a := range n.Attr {
		if a.Key == k {
			return a.Val
		}
	}
	return ""
}

// hasAttr reports whether n carries attribute k (a boolean attribute such
// as hidden has an empty value).
func hasAttr(n *html.Node, k string) bool {
	for _, a := range n.Attr {
		if a.Key == k {
			return true
		}
	}
	return false
}

// hasScheme: s starts with scheme, ignoring case and leading space.
func hasScheme(s, scheme string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), scheme)
}
