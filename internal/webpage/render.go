package webpage

import (
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var blockTags = map[atom.Atom]bool{
	atom.P: true, atom.Div: true, atom.Section: true, atom.Article: true,
	atom.Main: true, atom.Header: true, atom.Footer: true, atom.Blockquote: true,
	atom.Figure: true, atom.Figcaption: true, atom.Dl: true, atom.Dt: true,
	atom.Dd: true, atom.Ul: true, atom.Ol: true, atom.Table: true,
	atom.Caption: true, atom.Details: true, atom.Summary: true, atom.Address: true,
	atom.Hr: true, atom.Center: true, atom.Fieldset: true, atom.Form: true,
}

func headingLevel(a atom.Atom) int {
	switch a {
	case atom.H1:
		return 1
	case atom.H2:
		return 2
	case atom.H3:
		return 3
	case atom.H4:
		return 4
	case atom.H5:
		return 5
	case atom.H6:
		return 6
	}
	return 0
}

// renderer writes page content as lightly marked-up text: paragraphs
// separated by blank lines, "- " list items, "a | b" table rows, fenced code
// blocks and [text](url) links with absolute targets. Each heading starts a
// new section.
type renderer struct {
	base     *url.URL
	sections []rawSection
	cur      rawSection
	sb       strings.Builder

	brk     int  // pending break: 1 newline, 2 blank line
	space   bool // pending space
	prefix  string
	lists   []int // open lists: 0 unordered, else the next item number
	cell    int   // depth of table cells (breaks become spaces inside one)
	pre     int
	inLink  int
	started bool   // the current line has text
	sep     string // written before the next text on this line (table cells)
	layout  map[*html.Node]bool
}

func (r *renderer) flush() {
	r.cur.text = r.sb.String()
	r.sections = append(r.sections, r.cur)
	r.sb.Reset()
	r.brk, r.space, r.prefix, r.started = 0, false, "", false
}

func (r *renderer) breakLine(n int) {
	if r.cell > 0 {
		r.space = true
		return
	}
	if n > r.brk {
		r.brk = n
	}
}

// write emits inline text, applying any pending break, prefix or space.
func (r *renderer) write(s string) {
	if s == "" {
		return
	}
	if r.sb.Len() > 0 && r.brk > 0 {
		r.sb.WriteString(strings.Repeat("\n", r.brk))
		r.started = false
	}
	if r.brk > 0 || r.sb.Len() == 0 {
		r.sb.WriteString(r.prefix)
		r.prefix = ""
		r.space = false
	}
	r.brk = 0
	if r.sep != "" && r.started {
		r.sb.WriteString(r.sep)
		r.space = false
	}
	r.sep = ""
	if r.space && r.started {
		r.sb.WriteByte(' ')
	}
	r.space = false
	r.sb.WriteString(s)
	r.started = true
}

func (r *renderer) text(s string) {
	if r.pre > 0 {
		if r.sb.Len() > 0 && r.brk > 0 {
			r.sb.WriteString(strings.Repeat("\n", r.brk))
			r.brk = 0
		}
		r.sb.WriteString(s)
		r.started = true
		return
	}
	s = strings.ReplaceAll(s, " ", " ")
	lead := len(s) > 0 && isSpace(s[0])
	trail := len(s) > 0 && isSpace(s[len(s)-1])
	words := strings.Fields(s)
	if len(words) == 0 {
		if len(s) > 0 {
			r.space = true
		}
		return
	}
	if lead {
		r.space = true
	}
	r.write(strings.Join(words, " "))
	if trail {
		r.space = true
	}
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\n' || b == '\t' || b == '\r' || b == '\f'
}

func (r *renderer) walk(n *html.Node, inRoot bool) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		r.node(c, inRoot)
	}
}

func (r *renderer) node(n *html.Node, inRoot bool) {
	switch n.Type {
	case html.TextNode:
		r.text(n.Data)
		return
	case html.ElementNode:
	default:
		r.walk(n, inRoot)
		return
	}
	if skipped(n, inRoot) {
		return
	}
	if lvl := headingLevel(n.DataAtom); lvl > 0 && r.cell == 0 && r.pre == 0 {
		h := collapse(textOf(n))
		if h != "" {
			r.flush()
			r.cur = rawSection{level: lvl, heading: h}
			return
		}
	}

	switch n.DataAtom {
	case atom.Br:
		if r.pre > 0 {
			r.sb.WriteByte('\n')
		} else {
			r.breakLine(1)
		}
		return
	case atom.Img:
		// Images only matter as the text of a link that has none.
		if r.inLink > 0 {
			if alt, _ := attr(n, "alt"); strings.TrimSpace(alt) != "" {
				r.text(" " + alt + " ")
			}
		}
		return
	case atom.A:
		r.link(n, inRoot)
		return
	case atom.Pre:
		r.breakLine(2)
		r.write("```")
		r.brk = 1
		r.pre++
		r.walk(n, inRoot)
		r.pre--
		if !strings.HasSuffix(r.sb.String(), "\n") {
			r.sb.WriteByte('\n')
		}
		r.sb.WriteString("```")
		r.brk = 2
		return
	case atom.Code:
		if r.pre > 0 {
			r.walk(n, inRoot)
			return
		}
		r.write("`")
		r.space = false
		r.walk(n, inRoot)
		r.space = false
		r.sb.WriteString("`")
		return
	case atom.Ul, atom.Ol:
		start := 0
		if n.DataAtom == atom.Ol {
			start = 1
		}
		gap := 2
		if len(r.lists) > 0 {
			gap = 1 // a nested list stays with its item
		}
		r.breakLine(gap)
		r.lists = append(r.lists, start)
		r.walk(n, inRoot)
		r.lists = r.lists[:len(r.lists)-1]
		r.breakLine(gap)
		return
	case atom.Li:
		r.breakLine(1)
		if r.cell == 0 {
			indent := ""
			if len(r.lists) > 1 {
				indent = strings.Repeat("  ", len(r.lists)-1)
			}
			marker := "- "
			if len(r.lists) > 0 && r.lists[len(r.lists)-1] > 0 {
				marker = itoa(r.lists[len(r.lists)-1]) + ". "
				r.lists[len(r.lists)-1]++
			}
			r.prefix = indent + marker
		}
		r.walk(n, inRoot)
		r.breakLine(1)
		return
	case atom.Td, atom.Th:
		// Only reached in a layout table (a data table's cells are written
		// by its row): each cell is a block.
		r.breakLine(2)
		r.walk(n, inRoot)
		r.breakLine(2)
		return
	case atom.Tr:
		if r.layoutTable(n) {
			r.breakLine(2)
			r.walk(n, inRoot)
			r.breakLine(2)
			return
		}
		r.breakLine(1)
		r.sep = ""
		first := true
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode || (c.DataAtom != atom.Td && c.DataAtom != atom.Th) || skipped(c, inRoot) {
				continue
			}
			if !first {
				r.sep = " | "
			}
			first = false
			r.cell++
			r.walk(c, inRoot)
			r.cell--
			r.space = true
		}
		r.breakLine(1)
		return
	}

	if blockTags[n.DataAtom] {
		r.breakLine(2)
		r.walk(n, inRoot)
		r.breakLine(2)
		return
	}
	r.walk(n, inRoot)
}

// layoutTable reports whether a row belongs to a table used for page
// layout (forums like Hacker News lay out whole threads in tables) rather
// than data: one that holds another table, or a cell with a lot of text.
// Its rows and cells are written as blocks instead of "a | b" lines.
func (r *renderer) layoutTable(tr *html.Node) bool {
	t := tr.Parent
	for t != nil && t.DataAtom != atom.Table {
		t = t.Parent
	}
	if t == nil {
		return false
	}
	if v, ok := r.layout[t]; ok {
		return v
	}
	layout := false
	var check func(n *html.Node, depth int)
	check = func(n *html.Node, depth int) {
		for c := n.FirstChild; c != nil && !layout; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			switch {
			case c.DataAtom == atom.Table:
				layout = true
			case (c.DataAtom == atom.Td || c.DataAtom == atom.Th) && len(collapse(textOf(c))) > 400:
				layout = true
			default:
				check(c, depth+1)
			}
		}
	}
	check(t, 0)
	if r.layout == nil {
		r.layout = map[*html.Node]bool{}
	}
	r.layout[t] = layout
	return layout
}

// link writes an anchor as [text](absolute URL), or just its text when it
// has no usable target.
func (r *renderer) link(n *html.Node, inRoot bool) {
	href, _ := attr(n, "href")
	target := r.resolve(href)
	if target == "" || r.inLink > 0 || r.pre > 0 {
		r.walk(n, inRoot)
		return
	}
	text := collapse(linkText(n))
	if text == "" {
		return
	}
	if text == target || text == strings.TrimSuffix(target, "/") {
		r.space = r.space || hasLeadingSpace(n)
		r.write(target)
		return
	}
	r.space = r.space || hasLeadingSpace(n)
	r.write("[" + strings.ReplaceAll(text, "]", "\\]") + "](" + target + ")")
}

func hasLeadingSpace(n *html.Node) bool {
	t := textOf(n)
	return len(t) > 0 && isSpace(t[0])
}

// linkText is an anchor's text, or its images' alt text when it has none.
func linkText(n *html.Node) string {
	if t := collapse(textOf(n)); t != "" {
		return t
	}
	var alts []string
	for _, img := range findAll(n, func(m *html.Node) bool { return m.DataAtom == atom.Img }, nil) {
		if a, _ := attr(img, "alt"); strings.TrimSpace(a) != "" {
			alts = append(alts, a)
		}
	}
	return strings.Join(alts, " ")
}

func (r *renderer) resolve(href string) string {
	href = strings.TrimSpace(href)
	if href == "" {
		return ""
	}
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if r.base != nil {
		u = r.base.ResolveReference(u)
	}
	switch u.Scheme {
	case "http", "https", "mailto":
	default:
		return ""
	}
	s := u.String()
	// Links within the same site are written from the root ("/wiki/X"): on
	// sites like Wikipedia, repeating the host in every link nearly doubles
	// the text. The page header says which site they are on.
	if r.base != nil && u.Scheme == r.base.Scheme && u.Host == r.base.Host && u.User == nil {
		rel := *u
		rel.Scheme, rel.Host = "", ""
		s = rel.String()
		if !strings.HasPrefix(s, "/") {
			s = "/" + s
		}
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "(", "%28"), ")", "%29")
}
