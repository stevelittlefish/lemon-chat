package webpage

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const testDoc = `<!DOCTYPE html>
<html><head><title>Test page</title><script>var junk = 1;</script><style>.x{}</style></head>
<body>
<header><a href="/">Site home</a></header>
<nav><a href="/menu">Menu link</a></nav>
<main>
<h1>Test page</h1>
<p>Opening paragraph with a <a href="/wiki/Other">relative link</a>, an
<a href="https://other.example/x">external link</a>, a <a href="#later">jump</a>
and a <a href="javascript:void(0)">script link</a>.<sup class="reference">[1]</sup></p>
<div class="navbox">Navbox junk</div>
<div aria-hidden="true">Hidden junk</div>
<div style="display: none">Invisible junk</div>
<h2>First</h2>
<p>First text.</p>
<ul><li>one</li><li>two<ol><li>nested</li></ol></li></ul>
<h4>Skipped level</h4>
<p>Deep text.</p>
<h2><span class="mw-editsection">edit</span></h2>
<h2>Second</h2>
<table><tr><th>Name</th><th>Value</th></tr><tr><td></td><td>only value</td></tr></table>
<pre>line one
  line two</pre>
<p>Inline <code>x := 1</code> code.</p>
<h3>Empty</h3>
</main>
<footer>Footer junk</footer>
</body></html>`

func TestParse(t *testing.T) {
	p := Parse(testDoc, "https://example.com/page")
	if p.Title != "Test page" {
		t.Errorf("title = %q", p.Title)
	}
	var nums []string
	for _, s := range p.Sections {
		nums = append(nums, s.Number+" "+s.Heading)
	}
	want := []string{"0 Start of page", "1 First", "1.1 Skipped level", "2 Second"}
	if strings.Join(nums, "|") != strings.Join(want, "|") {
		t.Errorf("sections = %q, want %q", nums, want)
	}
	all := p.fullText()
	for _, junk := range []string{"junk", "Site home", "Menu link", "[1]", "edit"} {
		if strings.Contains(all, junk) {
			t.Errorf("page text contains %q:\n%s", junk, all)
		}
	}
	for _, want := range []string{
		"[relative link](/wiki/Other)",
		"[external link](https://other.example/x)",
		"[jump](/page#later)",
		"a script link.",
		"- one\n- two\n  1. nested",
		"Name | Value\nonly value",
		"```\nline one\n  line two\n```",
		"Inline `x := 1` code.",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("page text lacks %q:\n%s", want, all)
		}
	}
}

func TestParseNoHeadingsChunks(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("<html><body>")
	for i := 0; i < 400; i++ {
		sb.WriteString("<p>Paragraph número ")
		sb.WriteString(itoa(i))
		sb.WriteString(" with some words to fill the page up nicely.</p>")
	}
	sb.WriteString("</body></html>")
	p := Parse(sb.String(), "https://example.com/")
	if !p.NoHeadings || len(p.Sections) < 3 {
		t.Fatalf("NoHeadings=%v sections=%d", p.NoHeadings, len(p.Sections))
	}
	for _, s := range p.Sections {
		if n := utf8.RuneCountInString(s.Text); n > PartSize {
			t.Errorf("chunk %s is %d characters", s.Number, n)
		}
		if !strings.HasPrefix(s.Text, "Paragraph") {
			t.Errorf("chunk %s doesn't start at a paragraph: %q", s.Number, s.Text[:30])
		}
	}
	if !strings.Contains(p.Outline(), "no headings") {
		t.Error("outline doesn't say the page has no headings")
	}
}

func TestSplitKeepsCharacters(t *testing.T) {
	text := strings.Repeat("é", 25)
	for _, part := range split(text, 10) {
		if !utf8.ValidString(part) {
			t.Fatalf("split cut a character: %q", part)
		}
	}
	if got := strings.Join(split(text, 10), ""); got != text {
		t.Errorf("split lost text: %q", got)
	}
}

// longPage has a short section 0, a long section with subsections and a
// long leaf section.
func longPage() *Page {
	para := strings.Repeat("Filler words for the section. ", 40) // 1,200 characters
	return &Page{URL: "https://example.com/long", Title: "Long", Sections: []Section{
		{Number: "0", Heading: "Start of page", Text: strings.Repeat("Intro sentence goes here. ", 10)},
		{Number: "1", Heading: "History", Depth: 1, Text: "History opening."},
		{Number: "1.1", Heading: "Early days", Depth: 2, Text: strings.Repeat(para+"\n\n", 4)},
		{Number: "1.2", Heading: "Later", Depth: 2, Text: strings.Repeat(para+"\n\n", 4) + "The walrus operator arrived."},
		{Number: "2", Heading: "Reference", Depth: 1, Text: strings.Repeat(para+"\n\n", 10)},
	}}
}

func TestOutline(t *testing.T) {
	out := longPage().Outline()
	for _, want := range []string{"1 History (", "  1.1 Early days (", "2 Reference (", "Intro sentence", "NOT read"} {
		if !strings.Contains(out, want) {
			t.Errorf("outline lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "walrus") {
		t.Error("outline contains section text")
	}

	short := Parse(testDoc, "https://example.com/page").Outline()
	if !strings.Contains(short, "whole page is below") || !strings.Contains(short, "## 1 First") || !strings.Contains(short, "First text.") {
		t.Errorf("short page not returned whole:\n%s", short)
	}
}

func TestSectionListsSubsectionsWhenTooLong(t *testing.T) {
	p := longPage()
	out, err := p.Section(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "History opening.") || !strings.Contains(out, "1.1 Early days (") || strings.Contains(out, "Filler") {
		t.Errorf("long section with subsections:\n%s", out)
	}

	out, err = p.Section(3, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "walrus") || !strings.Contains(out, "next section is 2 Reference") {
		t.Errorf("leaf section:\n%s", out)
	}
}

func TestSectionParts(t *testing.T) {
	p := longPage()
	first, err := p.Section(4, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first, "(part 1 of 2)") || !strings.Contains(first, `section "2" and part 2`) {
		t.Errorf("part 1:\n%s", first[len(first)-200:])
	}
	second, err := p.Section(4, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(second, "(part 2 of 2)") || !strings.Contains(second, "the last on the page") {
		t.Errorf("part 2 ending:\n%s", second[len(second)-200:])
	}
	if _, err := p.Section(4, 3); err == nil {
		t.Error("part 3 of 2 didn't fail")
	}
}

func TestFindSection(t *testing.T) {
	p := longPage()
	for ref, want := range map[string]int{"1.2": 3, "2.": 4, "history": 1, "early": 2, "1.1 Early days": 2} {
		i, err := p.FindSection(ref)
		if err != nil || i != want {
			t.Errorf("FindSection(%q) = %d, %v; want %d", ref, i, err, want)
		}
	}
	if _, err := p.FindSection("e"); err == nil || !strings.Contains(err.Error(), "several") {
		t.Errorf("ambiguous ref: %v", err)
	}
	if _, err := p.FindSection("Nope"); err == nil {
		t.Error("missing section didn't fail")
	}
}

func TestFind(t *testing.T) {
	p := longPage()
	out := p.Find("Walrus Operator")
	if !strings.Contains(out, "exact phrase") || !strings.Contains(out, "[section 1.2 Later]") || !strings.Contains(out, "walrus operator arrived") {
		t.Errorf("phrase find:\n%s", out)
	}
	out = p.Find("operator walrus")
	if !strings.Contains(out, "all of the words") || !strings.Contains(out, "1.2 Later") {
		t.Errorf("word find:\n%s", out)
	}
	out = p.Find("walrus penguin")
	if !strings.Contains(out, "only some of the words") {
		t.Errorf("partial find:\n%s", out)
	}
	if out := p.Find("penguin"); !strings.Contains(out, "No matches") {
		t.Errorf("missing word:\n%s", out)
	}
	// A match deep in a long paragraph is shown around the match.
	out = p.Find("filler")
	if !strings.Contains(out, "showing the first") {
		t.Errorf("many matches not capped:\n%s", out)
	}
}

func TestSource(t *testing.T) {
	raw := strings.Repeat("<p>source line</p>\n", 3000)
	out, err := Source(raw, "https://example.com/", 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Source part 2 of 2") {
		t.Errorf("source part header: %q", out[:80])
	}
}

func TestCache(t *testing.T) {
	now := time.Unix(1000, 0)
	c := NewCache(time.Hour, 100)
	c.now = func() time.Time { return now }
	mk := func(u string, n int) *Entry {
		return &Entry{Page: &Page{URL: u}, Raw: strings.Repeat("x", n)}
	}
	c.Put(1, "http://a/", mk("http://a/final", 40))
	if c.Get(1, "http://a/") == nil || c.Get(1, "http://a/final") == nil {
		t.Fatal("not found by requested or final URL")
	}
	if c.Get(2, "http://a/") != nil {
		t.Error("found in another conversation")
	}

	now = now.Add(time.Minute)
	c.Put(1, "http://b/", mk("http://b/", 40))
	if c.Latest(1).Page.URL != "http://b/" {
		t.Error("Latest isn't the last page used")
	}
	// Over the size limit: the least recently used page goes.
	now = now.Add(time.Minute)
	c.Get(1, "http://a/")
	c.Put(1, "http://c/", mk("http://c/", 40))
	if c.Get(1, "http://b/") != nil || c.Get(1, "http://a/") == nil {
		t.Error("evicted the wrong page")
	}
	// Unused for over an hour: expired.
	now = now.Add(2 * time.Hour)
	if c.Get(1, "http://c/") != nil {
		t.Error("page didn't expire")
	}
}

func TestTextWithoutLinks(t *testing.T) {
	p := Parse(`<html><body><main><p>See <a href="/a(1)">the [first] one</a> and <a href="https://x.example/">x</a>.</p></main></body></html>`, "https://example.com/")
	if got := p.Text(false); got != "See the [first] one and x." {
		t.Errorf("Text(false) = %q", got)
	}
	if got := p.Text(true); !strings.Contains(got, "[the [first\\] one](/a%281%29)") {
		t.Errorf("Text(true) = %q", got)
	}
}
