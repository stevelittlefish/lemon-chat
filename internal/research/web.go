package research

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stevelittlefish/lemon-chat/internal/webpage"
)

const webpageFetchTimeout = 10 * time.Second

type fetchedPage struct {
	Content string
	Title   string
	OGImage string
}

// fetchWebpage fetches a URL and returns its text, parsed by the webpage
// package (page chrome dropped, links as plain text, markdown headings,
// paragraphs separated by blank lines for truncateContent to cut on).
func (r *Researcher) fetchWebpage(ctx context.Context, pageURL string) (*fetchedPage, error) {
	callCtx, cancel := context.WithTimeout(ctx, webpageFetchTimeout)
	defer cancel()

	entry, err := webpage.Fetch(callCtx, r.cfg.FetchClient, pageURL)
	if err != nil {
		return nil, err
	}
	p := entry.Page
	return &fetchedPage{Content: p.Text(false), Title: p.Title, OGImage: p.Image}, nil
}

// truncateContent cuts content to maxChars characters, preferring the last
// paragraph break that falls after 80% of the limit. It never splits a
// character.
func truncateContent(content string, maxChars int) string {
	if utf8.RuneCountInString(content) <= maxChars {
		return content
	}
	cut := content
	n := 0
	for i := range content {
		if n == maxChars {
			cut = content[:i]
			break
		}
		n++
	}
	if idx := strings.LastIndex(cut, "\n\n"); idx > len(cut)*8/10 {
		return cut[:idx]
	}
	return cut
}

// isLowQuality reports whether an extraction summary indicates the finding
// should be discarded.
func isLowQuality(summary string) bool {
	if strings.TrimSpace(summary) == "" {
		return true
	}
	lower := strings.ToLower(summary)
	for _, marker := range lowQualityMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// fetchAndExtract fetches a URL, runs the goal-based LLM extraction over its
// content, and returns a finding — or nil if the page failed to fetch or the
// extraction was low quality.
func (r *Researcher) fetchAndExtract(ctx context.Context, pageURL, searchTitle string) *Finding {
	page, err := r.fetchWebpage(ctx, pageURL)
	if err != nil || page.Content == "" {
		return nil
	}

	title := page.Title
	if title == "" {
		title = searchTitle
	}

	content := truncateContent(page.Content, r.cfg.MaxContentChars)
	finding := r.ExtractText(ctx, pageURL, title, content)
	if finding != nil {
		finding.OGImage = page.OGImage
	}
	return finding
}

// ExtractText runs already-fetched text through the production goal-based
// extractor. Browser-imported content uses this entry point so it receives the
// same prompt-injection guard and quality filtering as ordinary webpages.
func (r *Researcher) ExtractText(ctx context.Context, pageURL, title, content string) *Finding {
	content = truncateContent(content, r.cfg.MaxContentChars)

	// Two-message structure: extraction prompt, then the page content wrapped
	// in prompt-injection guard markers.
	msgs := []chatMsg{
		{Role: "user", Content: fmt.Sprintf(extractorSystem, r.cfg.Query)},
		{Role: "user", Content: untrustedContextMessage("webpage", content)},
	}
	out, err := r.llmCallWorker(ctx, msgs, 2048, extractionTimeout)
	if err != nil {
		return nil
	}

	finding := &Finding{URL: pageURL, Title: title}
	var extracted struct {
		Rational string `json:"rational"`
		Evidence string `json:"evidence"`
		Summary  string `json:"summary"`
	}
	if parseJSONObject(out, &extracted) == nil && extracted.Summary != "" {
		finding.Rational = extracted.Rational
		finding.Evidence = extracted.Evidence
		finding.Summary = extracted.Summary
	} else {
		// Fallback: raw response as evidence, first 500 chars as summary.
		finding.Evidence = out
		if len(out) > 500 {
			finding.Summary = out[:500]
		} else {
			finding.Summary = out
		}
	}

	if isLowQuality(finding.Summary) {
		return nil
	}
	return finding
}
