package webpage

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// PartSize is the most text one read returns, in characters. Longer
// sections, and the raw source, come in parts of about this size.
const PartSize = 8000

// outlineIntro is how much of section 0 the outline shows.
const outlineIntro = 1500

// maxOutline is how many sections the outline lists before it leaves out the
// deepest levels.
const maxOutline = 120

// chunk splits headingless text into numbered sections of at most PartSize,
// cut at paragraph breaks, each headed with its first words.
func chunk(text string) []Section {
	text = strings.TrimSpace(text)
	parts := split(text, PartSize)
	if len(parts) <= 1 {
		return []Section{{Number: "0", Heading: "Start of page", Text: text}}
	}
	out := make([]Section, len(parts))
	for i, p := range parts {
		out[i] = Section{Number: itoa(i + 1), Heading: preview(p, 60), Depth: 1, Text: p}
	}
	return out
}

// reLink matches a link as the renderer writes it: "]" in the text is
// escaped and the target has no spaces or parentheses.
var reLink = regexp.MustCompile(`\[((?:[^\]\\]|\\.)*)\]\([^()\s]*\)`)

// Text is the whole page with markdown headings. Without links, each link is
// written as just its text.
func (p *Page) Text(links bool) string {
	t := p.fullText()
	if !links {
		t = reLink.ReplaceAllStringFunc(t, func(m string) string {
			text := reLink.FindStringSubmatch(m)[1]
			return strings.ReplaceAll(text, "\\]", "]")
		})
	}
	return t
}

// preview is the start of a chunk's first line, with links as their text.
func preview(s string, n int) string {
	line := reLink.ReplaceAllString(s, "$1")
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimLeft(line, "-#|>` ")
	if utf8.RuneCountInString(line) <= n {
		return line
	}
	return truncateRunes(line, n) + "…"
}

func truncateRunes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// split cuts text into parts of at most size characters, at the last blank
// line, else line break, else space, before the limit. It never splits a
// character.
func split(text string, size int) []string {
	var out []string
	for text != "" {
		if utf8.RuneCountInString(text) <= size {
			out = append(out, text)
			break
		}
		limit := len(truncateRunes(text, size))
		cut := -1
		for _, sep := range []string{"\n\n", "\n", " "} {
			if i := strings.LastIndex(text[:limit], sep); i > limit/2 {
				cut = i
				break
			}
		}
		if cut < 0 {
			cut = limit
		}
		out = append(out, strings.TrimSpace(text[:cut]))
		text = strings.TrimSpace(text[cut:])
	}
	return out
}

// subtree returns the index range [i, j) of section i and its subsections.
func (p *Page) subtree(i int) int {
	j := i + 1
	if p.Sections[i].Depth == 0 {
		return j
	}
	for j < len(p.Sections) && p.Sections[j].Depth > p.Sections[i].Depth {
		j++
	}
	return j
}

// sectionText is a section with its subsections, each subsection under a
// "### 2.1 Heading" line.
func (p *Page) sectionText(i int) string {
	j := p.subtree(i)
	var sb strings.Builder
	sb.WriteString(p.Sections[i].Text)
	for k := i + 1; k < j; k++ {
		s := p.Sections[k]
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		fmt.Fprintf(&sb, "%s %s %s", strings.Repeat("#", min(s.Depth+1, 6)), s.Number, s.Heading)
		if s.Text != "" {
			sb.WriteString("\n\n")
			sb.WriteString(s.Text)
		}
	}
	return sb.String()
}

// fullText is the whole page with markdown headings.
func (p *Page) fullText() string {
	var sb strings.Builder
	for i, s := range p.Sections {
		if i > 0 || s.Depth > 0 {
			if sb.Len() > 0 {
				sb.WriteString("\n\n")
			}
			fmt.Fprintf(&sb, "%s %s %s", strings.Repeat("#", min(s.Depth+1, 6)), s.Number, s.Heading)
			if s.Text != "" {
				sb.WriteString("\n\n")
			}
		}
		sb.WriteString(s.Text)
	}
	return sb.String()
}

func (p *Page) header(sb *strings.Builder) {
	if p.Title != "" {
		fmt.Fprintf(sb, "Page: %s\n", p.Title)
	}
	fmt.Fprintf(sb, "URL: %s\n", p.URL)
	if u, err := url.Parse(p.URL); err == nil && u.Host != "" {
		fmt.Fprintf(sb, "Links starting with / are on %s://%s (add that in front when you give one to the user).\n", u.Scheme, u.Host)
	}
}

// Outline is what the first fetch of a page returns: the title, every
// section with its size, and the opening text. A page short enough to read in
// one go is returned whole instead.
func (p *Page) Outline() string {
	var sb strings.Builder
	p.header(&sb)
	total := p.Size()
	if total <= PartSize {
		fmt.Fprintf(&sb, "Size: %s characters, the whole page is below.\n\n", commas(total))
		text := p.fullText()
		if strings.TrimSpace(text) == "" {
			text = "(The page has no readable text. It may need JavaScript to show its content; try source: true to see the HTML.)"
		}
		sb.WriteString(text)
		return sb.String()
	}

	fmt.Fprintf(&sb, "Size: %s characters in %d sections. You have NOT read the page yet: this is only its outline and opening text.\n\n", commas(total), len(p.Sections))
	if p.NoHeadings {
		sb.WriteString("The page has no headings, so it is split into numbered parts, each shown by its first words.\n")
	}
	sb.WriteString("Sections (number, heading, size in characters including subsections):\n")
	p.listSections(&sb, 0, len(p.Sections), 0)

	intro := p.Sections[0].Text
	if !p.NoHeadings && intro != "" {
		parts := split(openingText(intro), outlineIntro)
		sb.WriteString("\nOpening text:\n\n")
		sb.WriteString(parts[0])
		if len(parts) > 1 {
			sb.WriteString("\n\n[section 0 continues]")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("\nNext: call fetch_url again with the same url and `section` set to a section number to read it (with its subsections), or `find` set to words to search the whole page. Don't answer from what you expect the page to say; read the section first. If what you need isn't in any section, say the page doesn't cover it.")
	return sb.String()
}

// openingText skips any infobox or list at the top of section 0, so the
// outline shows the page's first prose paragraph.
func openingText(intro string) string {
	paras := strings.Split(intro, "\n\n")
	for i, pa := range paras {
		if utf8.RuneCountInString(pa) >= 150 && !strings.Contains(pa, " | ") && !strings.HasPrefix(pa, "- ") && !strings.HasPrefix(pa, "```") {
			return strings.Join(paras[i:], "\n\n")
		}
	}
	return intro
}

func countDepth(ss []Section, maxDepth int) int {
	n := 0
	for _, s := range ss {
		if s.Depth <= maxDepth {
			n++
		}
	}
	return n
}

// FindSection resolves a section reference: a number from the outline, or a
// heading (exact, case-insensitive, or a unique part of one).
func (p *Page) FindSection(ref string) (int, error) {
	ref = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(ref), "."))
	for i, s := range p.Sections {
		if s.Number == ref {
			return i, nil
		}
	}
	lower := strings.ToLower(ref)
	for i, s := range p.Sections {
		if strings.ToLower(s.Heading) == lower {
			return i, nil
		}
	}
	// "2.1 History" — a number followed by its heading.
	if f := strings.Fields(ref); len(f) > 1 {
		for i, s := range p.Sections {
			if s.Number == strings.TrimSuffix(f[0], ".") {
				return i, nil
			}
		}
	}
	var matches []int
	for i, s := range p.Sections {
		if lower != "" && strings.Contains(strings.ToLower(s.Heading), lower) {
			matches = append(matches, i)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		var names []string
		for _, i := range matches {
			names = append(names, p.Sections[i].Number+" "+p.Sections[i].Heading)
			if len(names) == 10 {
				break
			}
		}
		return 0, fmt.Errorf("section %q matches several sections (%s) — use a section number", ref, strings.Join(names, "; "))
	}
	return 0, fmt.Errorf("no section %q on this page — call fetch_url without `section` to see the outline, or use `find` to search the page", ref)
}

// Section returns one part of a section, with its subsections. A section
// too long to read in one go that has subsections returns its own text and a
// list of the subsections instead, so they can be read one at a time. part
// counts from 1; 0 means 1.
func (p *Page) Section(i, part int) (string, error) {
	s := p.Sections[i]
	end := p.subtree(i)
	text := p.sectionText(i)
	listSubs := end > i+1 && utf8.RuneCountInString(text) > PartSize
	if listSubs {
		text = s.Text
	}
	parts := split(text, PartSize)
	if len(parts) == 0 {
		parts = []string{""}
	}
	if part <= 0 {
		part = 1
	}
	if part > len(parts) {
		return "", fmt.Errorf("section %s has only %d part(s)", s.Number, len(parts))
	}
	var sb strings.Builder
	p.header(&sb)
	fmt.Fprintf(&sb, "Section %s: %s", s.Number, s.Heading)
	if len(parts) > 1 {
		fmt.Fprintf(&sb, " (part %d of %d)", part, len(parts))
	}
	sb.WriteString("\n\n")
	switch {
	case strings.TrimSpace(parts[part-1]) != "":
		sb.WriteString(parts[part-1])
	case !listSubs:
		sb.WriteString("(This section has no text of its own.)")
	}
	if part < len(parts) {
		fmt.Fprintf(&sb, "\n\n[Section %s continues: call fetch_url with section %q and part %d for the next part.]", s.Number, s.Number, part+1)
		return sb.String(), nil
	}
	if listSubs {
		fmt.Fprintf(&sb, "\n\n[Section %s is too long to read at once (%s characters). That was its opening text; its subsections are below. Read the one you need by its number.]\n", s.Number, commas(utf8.RuneCountInString(p.sectionText(i))))
		p.listSections(&sb, i+1, end, s.Depth)
		return strings.TrimRight(sb.String(), "\n"), nil
	}
	if end < len(p.Sections) {
		fmt.Fprintf(&sb, "\n\n[End of section %s. The next section is %s %s.]", s.Number, p.Sections[end].Number, p.Sections[end].Heading)
	} else {
		fmt.Fprintf(&sb, "\n\n[End of section %s, the last on the page.]", s.Number)
	}
	return sb.String(), nil
}

// listSections writes the outline of sections [from, to), indented relative
// to baseDepth, leaving out the deepest levels if there are too many.
func (p *Page) listSections(sb *strings.Builder, from, to, baseDepth int) {
	ss := p.Sections[from:to]
	maxDepth := 0
	for _, s := range ss {
		maxDepth = max(maxDepth, s.Depth)
	}
	for maxDepth > baseDepth+1 && countDepth(ss, maxDepth) > maxOutline {
		maxDepth--
	}
	hidden := 0
	for k := from; k < to; k++ {
		s := p.Sections[k]
		if s.Depth > maxDepth {
			hidden++
			continue
		}
		if k == 0 && s.Text == "" {
			continue
		}
		size := 0
		for m := k; m < p.subtree(k); m++ {
			size += utf8.RuneCountInString(p.Sections[m].Text)
		}
		fmt.Fprintf(sb, "%s%s %s (%s)\n", strings.Repeat("  ", max(s.Depth-baseDepth-1, 0)), s.Number, s.Heading, commas(size))
	}
	if hidden > 0 {
		fmt.Fprintf(sb, "(%d deeper subsections not listed; they are read with their parent section.)\n", hidden)
	}
}

// maxFindResults is how many passages a find returns.
const maxFindResults = 12

// passageSize is how much of a long paragraph a find result shows around the
// match.
const passageSize = 700

// Find returns the paragraphs that contain the query, like Ctrl+F: the
// phrase first; failing that, paragraphs with every word; failing that, with
// the most of its words.
func (p *Page) Find(query string) string {
	query = strings.TrimSpace(query)
	type para struct {
		sec  int
		text string
	}
	var paras []para
	for i, s := range p.Sections {
		for _, t := range strings.Split(s.Text, "\n\n") {
			if strings.TrimSpace(t) != "" {
				paras = append(paras, para{i, t})
			}
		}
	}
	type hit struct {
		para
		score int
		at    string // the matched text, to centre the passage on
	}
	lowerQ := strings.ToLower(query)
	var hits []hit
	for _, pa := range paras {
		if strings.Contains(strings.ToLower(pa.text), lowerQ) {
			hits = append(hits, hit{pa, 0, lowerQ})
		}
	}
	how := "the exact phrase"
	words := findWords(lowerQ)
	if len(hits) == 0 && len(words) > 1 {
		how = "all of the words, not as a phrase"
		for _, pa := range paras {
			l := strings.ToLower(pa.text)
			n := 0
			for _, w := range words {
				if strings.Contains(l, w) {
					n++
				}
			}
			if n == len(words) {
				hits = append(hits, hit{pa, n, words[0]})
			}
		}
		if len(hits) == 0 {
			how = "only some of the words"
			best := 0
			for _, pa := range paras {
				l := strings.ToLower(pa.text)
				n, first := 0, ""
				for _, w := range words {
					if strings.Contains(l, w) {
						if n == 0 {
							first = w
						}
						n++
					}
				}
				if n > 0 {
					hits = append(hits, hit{pa, n, first})
					best = max(best, n)
				}
			}
			// Keep the paragraphs matching the most words.
			kept := hits[:0]
			for _, h := range hits {
				if h.score == best {
					kept = append(kept, h)
				}
			}
			hits = kept
		}
	}

	var sb strings.Builder
	p.header(&sb)
	if len(hits) == 0 {
		fmt.Fprintf(&sb, "No matches for %q anywhere on the page (%s characters searched). The page doesn't contain those words; try other words or a synonym, or read a likely section.", query, commas(p.Size()))
		return sb.String()
	}
	fmt.Fprintf(&sb, "%d passage(s) matching %q (%s)", len(hits), query, how)
	if len(hits) > maxFindResults {
		fmt.Fprintf(&sb, ", showing the first %d", maxFindResults)
		hits = hits[:maxFindResults]
	}
	sb.WriteString(":\n")
	for _, h := range hits {
		s := p.Sections[h.sec]
		fmt.Fprintf(&sb, "\n[section %s %s]\n%s\n", s.Number, s.Heading, around(h.text, h.at, passageSize))
	}
	sb.WriteString("\nNext: to read more around a match, call fetch_url with its section number.")
	return sb.String()
}

var stopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "what": true, "when": true,
	"was": true, "are": true, "how": true, "who": true, "which": true, "does": true,
	"did": true, "from": true, "this": true, "that": true, "its": true, "into": true,
}

func findWords(q string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(q, func(r rune) bool {
		return r == ' ' || r == ',' || r == '"' || r == '?' || r == '!' || r == ';' || r == ':'
	}) {
		if utf8.RuneCountInString(w) >= 2 && !stopWords[w] {
			out = append(out, w)
		}
	}
	return out
}

// around returns text cut to about size characters centred on the first
// occurrence of match (lowercase).
func around(text, match string, size int) string {
	if utf8.RuneCountInString(text) <= size {
		return text
	}
	at := strings.Index(strings.ToLower(text), match)
	if at < 0 {
		at = 0
	}
	runesBefore := utf8.RuneCountInString(text[:at])
	start := max(runesBefore-size/3, 0)
	// Move start to a rune index, then to a byte offset.
	b := 0
	for i := range text {
		if start == 0 {
			b = i
			break
		}
		start--
	}
	out := truncateRunes(text[b:], size)
	if b > 0 {
		if sp := strings.IndexByte(out, ' '); sp >= 0 && sp < 40 {
			out = out[sp+1:]
		}
		out = "…" + out
	}
	if len(out) < len(text)-b {
		if sp := strings.LastIndexByte(out, ' '); sp > len(out)-40 {
			out = out[:sp]
		}
		out += "…"
	}
	return out
}

// Source returns part of a page's raw source. part counts from 1; 0 means 1.
func Source(raw, pageURL string, part int) (string, error) {
	parts := split(raw, SourcePartSize)
	if len(parts) == 0 {
		parts = []string{""}
	}
	if part <= 0 {
		part = 1
	}
	if part > len(parts) {
		return "", fmt.Errorf("the source has only %d part(s)", len(parts))
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "URL: %s\nSource part %d of %d:\n\n", pageURL, part, len(parts))
	sb.WriteString(parts[part-1])
	if part < len(parts) {
		fmt.Fprintf(&sb, "\n\n[Source continues: call fetch_url with source true and part %d.]", part+1)
	}
	return sb.String(), nil
}

// SourcePartSize is the size of one part of raw source, in characters.
const SourcePartSize = 30000

func commas(n int) string {
	s := itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
