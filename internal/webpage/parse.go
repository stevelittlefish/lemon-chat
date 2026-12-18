// Package webpage turns a fetched web page into readable sections, so a model
// can see a page's outline and then read the parts it needs instead of having
// the whole page put in front of it.
package webpage

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Page is a parsed page: its title and its sections in document order.
type Page struct {
	URL      string // final URL, after redirects
	Title    string
	Image    string // og:image, if the page names one
	Sections []Section
	// NoHeadings is true when the page had no usable headings and its
	// sections are numbered chunks of the text.
	NoHeadings bool
}

// Section is the text under one heading, up to the next heading of any level.
// The text of a section's subsections is in their own Sections.
type Section struct {
	Number  string // "0" for the text before the first heading, then "1", "2.1", …
	Heading string
	Depth   int // 0 for section 0, 1 for top-level headings, 2 for their subsections, …
	Text    string
}

// Size is the length of the page's text in characters.
func (p *Page) Size() int {
	n := 0
	for _, s := range p.Sections {
		n += utf8.RuneCountInString(s.Text)
	}
	return n
}

// Elements whose content is never page text.
var skipTags = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true,
	atom.Svg: true, atom.Math: false, atom.Iframe: true, atom.Object: true,
	atom.Embed: true, atom.Canvas: true, atom.Button: true, atom.Select: true,
	atom.Input: true, atom.Textarea: true, atom.Nav: true, atom.Aside: true,
	atom.Head: true, atom.Dialog: true, atom.Menu: true, atom.Form: false,
	atom.Audio: true, atom.Video: true, atom.Picture: false,
}

// ARIA roles of page chrome.
var skipRoles = map[string]bool{
	"navigation": true, "banner": true, "contentinfo": true, "complementary": true,
	"search": true, "menu": true, "menubar": true, "toolbar": true, "dialog": true,
	"alertdialog": true, "tablist": true,
}

// Class names of page chrome, mostly from MediaWiki (Wikipedia is a common
// target, and its navboxes, edit links and citation markers are a large part
// of each page).
var skipClasses = map[string]bool{
	"navbox": true, "vertical-navbox": true, "navbox-styles": true,
	"mw-editsection": true, "mw-jump-link": true, "catlinks": true,
	"noprint": true, "printfooter": true, "mw-indicators": true,
	"reference": true, "mw-cite-backlink": true, "toc": true, "vector-toc": true,
	"ambox": true, "metadata": true, "sr-only": true, "visually-hidden": true,
	"screen-reader-text": true, "skip-link": true, "mw-empty-elt": true,
	"cookie-banner": true, "cookie-notice": true, "dropdown-menu": true,
	"mw-portlet": true, "vector-dropdown": true, "vector-page-toolbar": true,
	"vector-menu": true, "vector-sticky-pinned-container": true,
}

func attr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

// skipped reports whether an element is page chrome or hidden.
func skipped(n *html.Node, inRoot bool) bool {
	if skipTags[n.DataAtom] {
		return true
	}
	if !inRoot && (n.DataAtom == atom.Header || n.DataAtom == atom.Footer) {
		return true
	}
	if n.DataAtom == atom.Footer {
		return true
	}
	if _, ok := attr(n, "hidden"); ok {
		return true
	}
	if v, _ := attr(n, "aria-hidden"); v == "true" {
		return true
	}
	if v, _ := attr(n, "role"); skipRoles[strings.ToLower(strings.TrimSpace(v))] {
		return true
	}
	if v, _ := attr(n, "style"); v != "" {
		s := strings.ReplaceAll(strings.ToLower(v), " ", "")
		if strings.Contains(s, "display:none") || strings.Contains(s, "visibility:hidden") {
			return true
		}
	}
	if v, _ := attr(n, "id"); v == "toc" {
		return true
	}
	if v, _ := attr(n, "class"); v != "" {
		for _, c := range strings.Fields(v) {
			if skipClasses[c] {
				return true
			}
		}
	}
	return false
}

// Parse reads an HTML document fetched from pageURL (the final URL, used to
// resolve links) into sections.
func Parse(doc string, pageURL string) *Page {
	base, _ := url.Parse(pageURL)
	root, err := html.Parse(strings.NewReader(doc))
	if err != nil || root == nil {
		return PlainText(doc, pageURL)
	}
	if b := findBase(root); b != "" && base != nil {
		if u, err := base.Parse(b); err == nil {
			base = u
		}
	}

	p := &Page{URL: pageURL, Title: collapse(textOf(find(root, func(n *html.Node) bool { return n.DataAtom == atom.Title })))}

	if m := find(root, func(n *html.Node) bool {
		v, _ := attr(n, "property")
		return n.DataAtom == atom.Meta && v == "og:image"
	}); m != nil {
		p.Image, _ = attr(m, "content")
	}

	content, inRoot := contentRoot(root)
	r := &renderer{base: base}
	r.walk(content, inRoot)
	r.flush()
	r.sections = dropEmpty(r.sections)
	p.Sections = number(r.sections)

	// A first heading that every other heading sits under is the page's own
	// title (the usual lone <h1>): fold it into section 0 rather than make
	// the whole page its subsection.
	if len(r.sections) > 1 && titleHeading(r.sections) {
		if p.Title == "" {
			p.Title = r.sections[1].heading
		}
		merged := r.sections[0]
		merged.text = joinText(merged.text, r.sections[1].text)
		p.Sections = number(append([]rawSection{merged}, r.sections[2:]...))
	}
	if p.Title == "" && len(p.Sections) > 1 {
		p.Title = p.Sections[1].Heading
	}
	if len(p.Sections) == 1 {
		p.NoHeadings = true
		p.Sections = chunk(p.Sections[0].Text)
	}
	return p
}

// PlainText splits a text document (or anything that isn't HTML) into
// numbered chunks.
func PlainText(text, pageURL string) *Page {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	return &Page{URL: pageURL, NoHeadings: true, Sections: chunk(text)}
}

// dropEmpty removes headings with no text under them, in themselves or in
// any subsection (screen-reader headings, empty sidebars), keeping section 0.
func dropEmpty(ss []rawSection) []rawSection {
	keep := make([]bool, len(ss))
	for i := len(ss) - 1; i >= 0; i-- {
		if i == 0 || strings.TrimSpace(ss[i].text) != "" {
			keep[i] = true
			continue
		}
		for j := i + 1; j < len(ss) && ss[j].level > ss[i].level; j++ {
			if keep[j] {
				keep[i] = true
				break
			}
		}
	}
	out := ss[:0]
	for i, s := range ss {
		if keep[i] {
			out = append(out, s)
		}
	}
	return out
}

func titleHeading(ss []rawSection) bool {
	for _, s := range ss[2:] {
		if s.level <= ss[1].level {
			return false
		}
	}
	return true
}

func findBase(root *html.Node) string {
	b := find(root, func(n *html.Node) bool { return n.DataAtom == atom.Base })
	if b == nil {
		return ""
	}
	v, _ := attr(b, "href")
	return v
}

func find(n *html.Node, match func(*html.Node) bool) *html.Node {
	if n.Type == html.ElementNode && match(n) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := find(c, match); f != nil {
			return f
		}
	}
	return nil
}

func findAll(n *html.Node, match func(*html.Node) bool, out []*html.Node) []*html.Node {
	if n.Type == html.ElementNode && match(n) {
		return append(out, n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out = findAll(c, match, out)
	}
	return out
}

func textOf(n *html.Node) string {
	if n == nil {
		return ""
	}
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			sb.WriteString(n.Data)
		}
		if n.Type == html.ElementNode && skipped(n, true) {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return sb.String()
}

// contentRoot picks the element holding the page's main content: <main> (or
// role=main), else a single <article>, else <body>. A candidate holding
// almost none of the page's text is ignored. inRoot is false for <body>, so
// site headers and footers are dropped there.
func contentRoot(doc *html.Node) (*html.Node, bool) {
	body := find(doc, func(n *html.Node) bool { return n.DataAtom == atom.Body })
	if body == nil {
		body = doc
	}
	bodyLen := len(collapse(textOf(body)))
	ok := func(n *html.Node) bool {
		return n != nil && len(collapse(textOf(n)))*5 >= bodyLen
	}
	mains := findAll(body, func(n *html.Node) bool {
		if n.DataAtom == atom.Main {
			return true
		}
		v, _ := attr(n, "role")
		return v == "main"
	}, nil)
	if len(mains) == 1 && ok(mains[0]) {
		return mains[0], true
	}
	articles := findAll(body, func(n *html.Node) bool { return n.DataAtom == atom.Article }, nil)
	if len(articles) == 1 && ok(articles[0]) {
		return articles[0], true
	}
	return body, false
}

func collapse(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, " ", " ")), " ")
}

func joinText(a, b string) string {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n\n" + b
}

type rawSection struct {
	level   int // HTML heading level, 0 for the text before the first heading
	heading string
	text    string
}

// number gives sections outline numbers from their heading levels. Skipped
// levels (an h4 straight under an h2) nest one deep; a heading shallower than
// anything open closes back to its own depth.
func number(raw []rawSection) []Section {
	out := make([]Section, 0, len(raw))
	type open struct{ level, count int }
	var stack []open // stack[i] is the open heading at depth i+1
	var counters []int
	for i, r := range raw {
		if i == 0 && r.level == 0 {
			out = append(out, Section{Number: "0", Heading: "Start of page", Text: strings.TrimSpace(r.text)})
			continue
		}
		for len(stack) > 0 && stack[len(stack)-1].level >= r.level {
			stack = stack[:len(stack)-1]
		}
		depth := len(stack) + 1
		for len(counters) < depth {
			counters = append(counters, 0)
		}
		counters = counters[:depth]
		counters[depth-1]++
		stack = append(stack, open{level: r.level})
		parts := make([]string, depth)
		for j, c := range counters {
			parts[j] = itoa(c)
		}
		out = append(out, Section{
			Number:  strings.Join(parts, "."),
			Heading: r.heading,
			Depth:   depth,
			Text:    strings.TrimSpace(r.text),
		})
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
