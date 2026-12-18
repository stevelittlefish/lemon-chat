package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/stevelittlefish/lemon-chat/internal/htmltext"
	"github.com/stevelittlefish/lemon-chat/internal/netguard"
	"github.com/stevelittlefish/lemon-chat/internal/searx"
	"github.com/stevelittlefish/lemon-chat/internal/webpage"
)

const webToolRequestTimeout = 30 * time.Second

// fetchedPages keeps pages fetch_url has read, per conversation, so reading
// a section or searching a page doesn't download it again.
var fetchedPages = webpage.NewCache(time.Hour, 64<<20)

// maxFetchBody is the most of a response fetch_url reads.
const maxFetchBody = 5 << 20

// looseString accepts a JSON string or number (models send section "3" as
// either).
type looseString string

func (l *looseString) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*l = looseString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("expected a string or number")
	}
	*l = looseString(n.String())
	return nil
}

// fetch_url reads a page in pieces: the first call returns its outline, then
// the model reads sections or searches it (like Ctrl+F). Nothing goes
// through a model: an earlier version had the chat model rewrite the first
// 50,000 characters, which was slow, dropped the rest without saying so and
// made up link targets.
func executeFetchURL(argsJSON string, tctx ToolContext) (string, error) {
	var args struct {
		URL     string      `json:"url"`
		Section looseString `json:"section"`
		Part    looseString `json:"part"`
		Find    string      `json:"find"`
		Source  bool        `json:"source"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("invalid args: %w", err)
	}
	pageURL := strings.TrimSpace(args.URL)
	if pageURL == "" {
		return "", fmt.Errorf("url is required")
	}
	part := 0
	if p := strings.TrimSpace(string(args.Part)); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 {
			return "", fmt.Errorf("part must be a number from 1")
		}
		part = n
	}

	// A link copied from a page's text can be written from the site root
	// ("/wiki/X"); it belongs to the page read last.
	if strings.HasPrefix(pageURL, "/") && !strings.HasPrefix(pageURL, "//") {
		if latest := fetchedPages.Latest(tctx.ConversationID); latest != nil {
			if base, err := url.Parse(latest.Page.URL); err == nil {
				if u, err := base.Parse(pageURL); err == nil {
					pageURL = u.String()
				}
			}
		}
	}

	entry := fetchedPages.Get(tctx.ConversationID, pageURL)
	cached := entry != nil
	if entry == nil {
		var err error
		entry, err = fetchPage(pageURL, tctx.FetchClient)
		if err != nil {
			return "", err
		}
		fetchedPages.Put(tctx.ConversationID, pageURL, entry)
	}
	page := entry.Page

	switch {
	case args.Source:
		log.Printf("Fetching URL source url=%q part=%d cached=%v", pageURL, part, cached)
		return webpage.Source(entry.Raw, page.URL, part)
	case strings.TrimSpace(args.Find) != "":
		log.Printf("Fetching URL find url=%q find=%q cached=%v", pageURL, args.Find, cached)
		return page.Find(args.Find), nil
	case strings.TrimSpace(string(args.Section)) != "":
		log.Printf("Fetching URL section url=%q section=%q part=%d cached=%v", pageURL, args.Section, part, cached)
		i, err := page.FindSection(string(args.Section))
		if err != nil {
			return "", err
		}
		return page.Section(i, part)
	}
	log.Printf("Fetching URL outline url=%q cached=%v size=%d sections=%d", pageURL, cached, page.Size(), len(page.Sections))
	return page.Outline(), nil
}

// fetchPage downloads a page and splits it into sections.
func fetchPage(pageURL string, client *http.Client) (*webpage.Entry, error) {
	fetchCtx, cancel := context.WithTimeout(context.Background(), webToolRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, "GET", pageURL, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid URL %q: %w", pageURL, err)
	}
	req.Header.Set("User-Agent", netguard.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,*/*;q=0.5")

	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if errors.Is(err, netguard.ErrBlocked) {
		return nil, fmt.Errorf("refused to fetch %q: it points at a private or local network address, which fetch_url is not allowed to reach — tell the user", pageURL)
	}
	if err != nil {
		return nil, fmt.Errorf("could not fetch %q: %w — tell the user the page could not be retrieved and suggest checking the URL", pageURL, err)
	}
	defer resp.Body.Close()

	if resp.Header.Get("Cf-Mitigated") == "challenge" {
		return nil, fmt.Errorf("%q is behind a bot check (Cloudflare) that only a real web browser can pass, so fetch_url can't read it — tell the user, and try another page if one covers the same thing", pageURL)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("server returned HTTP %d for %q — tell the user the page could not be retrieved (HTTP %d)", resp.StatusCode, pageURL, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBody))
	if err != nil {
		return nil, fmt.Errorf("could not read response from %q: %w", pageURL, err)
	}
	finalURL := pageURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	ctype := resp.Header.Get("Content-Type")
	if ctype == "" {
		ctype = http.DetectContentType(body)
	}
	mediaType, _, _ := mime.ParseMediaType(ctype)
	raw := strings.ToValidUTF8(string(body), "\uFFFD")

	var page *webpage.Page
	switch {
	case mediaType == "text/html" || mediaType == "application/xhtml+xml":
		page = webpage.Parse(raw, finalURL)
	case strings.HasPrefix(mediaType, "text/") || mediaType == "application/json" ||
		strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "xml") ||
		mediaType == "application/javascript":
		page = webpage.PlainText(raw, finalURL)
	default:
		return nil, fmt.Errorf("%q is a %s file, which fetch_url can't read — tell the user", pageURL, mediaType)
	}
	return &webpage.Entry{Page: page, Raw: raw}, nil
}

func executeSearXNG(argsJSON string, tctx ToolContext) (string, error) {
	var args struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
		Page       int    `json:"page"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("invalid args: %w", err)
	}
	if args.Query == "" {
		return "", fmt.Errorf("query is required")
	}
	if tctx.SearXNGURL == "" {
		return "", fmt.Errorf("searxng is not configured (add [searxng] url to lemon.toml)")
	}
	n := args.MaxResults
	if n <= 0 {
		n = 10
	}
	if n > 40 {
		n = 40
	}
	page := args.Page
	if page <= 0 {
		page = 1
	}

	log.Printf("Searching web query=%q max_results=%d page=%d", args.Query, n, page)

	results, err := searx.Search(context.Background(), tctx.SearXNGURL, args.Query, page)
	if err != nil {
		return "", fmt.Errorf("%w — tell the user the web search service is currently unavailable; they may want to check that SearXNG is running at %q and has the JSON output format enabled", err, tctx.SearXNGURL)
	}

	if len(results) == 0 {
		return "No results found for: " + args.Query, nil
	}

	if len(results) > n {
		results = results[:n]
	}

	var sb strings.Builder
	for i, r := range results {
		fmt.Fprintf(&sb, "%d. **%s** — %s\n", i+1, r.Title, r.URL)
		if r.Content != "" {
			fmt.Fprintf(&sb, "   %s\n", r.Content)
		}
		sb.WriteString("\n")
	}
	return strings.TrimSpace(sb.String()), nil
}

func executeWikipediaSearch(argsJSON string, _ ToolContext) (string, error) {
	var args struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
		Lang       string `json:"lang"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("invalid args: %w", err)
	}
	if args.Query == "" {
		return "", fmt.Errorf("query is required")
	}
	lang := args.Lang
	if lang == "" {
		lang = "en"
	}
	n := args.MaxResults
	if n <= 0 {
		n = 5
	}
	if n > 10 {
		n = 10
	}

	log.Printf("Searching Wikipedia query=%q lang=%q", args.Query, lang)

	searchURL := fmt.Sprintf("https://%s.wikipedia.org/w/api.php?action=query&list=search&srsearch=%s&format=json&srlimit=%d",
		lang, url.QueryEscape(args.Query), n)

	fetchCtx, cancel := context.WithTimeout(context.Background(), webToolRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, "GET", searchURL, nil)
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", "lemon-chat/1.0")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach Wikipedia: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
	if err != nil {
		return "", fmt.Errorf("could not read response: %w", err)
	}

	var data struct {
		Query struct {
			Search []struct {
				Title   string `json:"title"`
				Snippet string `json:"snippet"`
			} `json:"search"`
		} `json:"query"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return "", fmt.Errorf("could not parse Wikipedia response: %w", err)
	}

	if len(data.Query.Search) == 0 {
		return "No results found for: " + args.Query, nil
	}

	var sb strings.Builder
	for i, r := range data.Query.Search {
		snippet := strings.TrimSpace(htmltext.Strip(r.Snippet))
		fmt.Fprintf(&sb, "%d. **%s** — %s\n", i+1, r.Title, snippet)
	}
	return strings.TrimSpace(sb.String()), nil
}

func executeWikipediaGetPage(argsJSON string, _ ToolContext) (string, error) {
	var args struct {
		Title   string `json:"title"`
		Section string `json:"section"`
		Lang    string `json:"lang"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("invalid args: %w", err)
	}
	if args.Title == "" {
		return "", fmt.Errorf("title is required")
	}
	lang := args.Lang
	if lang == "" {
		lang = "en"
	}

	log.Printf("Fetching Wikipedia page title=%q section=%q lang=%q", args.Title, args.Section, lang)

	fetchCtx, cancel := context.WithTimeout(context.Background(), webToolRequestTimeout)
	defer cancel()

	doGet := func(u string) ([]byte, int, error) {
		req, err := http.NewRequestWithContext(fetchCtx, "GET", u, nil)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("User-Agent", "lemon-chat/1.0")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 5*1024*1024))
		return body, resp.StatusCode, err
	}

	// Fetch TOC (needed for both the intro and section cases).
	tocURL := fmt.Sprintf("https://%s.wikipedia.org/w/api.php?action=parse&page=%s&prop=sections&format=json",
		lang, url.QueryEscape(args.Title))
	tocBody, tocStatus, err := doGet(tocURL)
	if err != nil {
		return "", fmt.Errorf("could not reach Wikipedia: %w", err)
	}
	if tocStatus != http.StatusOK {
		return "", fmt.Errorf("Wikipedia returned HTTP %d for %q", tocStatus, args.Title)
	}

	var tocData struct {
		Parse struct {
			Sections []struct {
				Number string `json:"number"`
				Line   string `json:"line"`
				Index  string `json:"index"`
			} `json:"sections"`
		} `json:"parse"`
		Error struct {
			Info string `json:"info"`
		} `json:"error"`
	}
	if err := json.Unmarshal(tocBody, &tocData); err != nil {
		return "", fmt.Errorf("could not parse Wikipedia response: %w", err)
	}
	if tocData.Error.Info != "" {
		return "", fmt.Errorf("Wikipedia error for %q: %s — try wikipedia_search to find the correct article title", args.Title, tocData.Error.Info)
	}

	if args.Section == "" {
		// Fetch intro via the REST summary endpoint.
		summaryURL := fmt.Sprintf("https://%s.wikipedia.org/api/rest_v1/page/summary/%s",
			lang, url.PathEscape(args.Title))
		summaryBody, summaryStatus, err := doGet(summaryURL)
		if err != nil {
			return "", fmt.Errorf("could not reach Wikipedia: %w", err)
		}
		if summaryStatus == http.StatusNotFound {
			return "", fmt.Errorf("Wikipedia article %q not found — try wikipedia_search to find the correct article title", args.Title)
		}
		if summaryStatus != http.StatusOK {
			return "", fmt.Errorf("Wikipedia returned HTTP %d for %q", summaryStatus, args.Title)
		}

		var summary struct {
			Extract string `json:"extract"`
		}
		if err := json.Unmarshal(summaryBody, &summary); err != nil {
			return "", fmt.Errorf("could not parse Wikipedia summary: %w", err)
		}

		var sb strings.Builder
		sb.WriteString(summary.Extract)
		if len(tocData.Parse.Sections) > 0 {
			sb.WriteString("\n\nSections:\n")
			for _, s := range tocData.Parse.Sections {
				title := strings.TrimSpace(htmltext.Strip(s.Line))
				fmt.Fprintf(&sb, "%s. %s\n", s.Number, title)
			}
		}
		return strings.TrimSpace(sb.String()), nil
	}

	// Section requested — find its index.
	sectionLower := strings.ToLower(args.Section)
	sectionIndex := ""
	for _, s := range tocData.Parse.Sections {
		title := strings.TrimSpace(htmltext.Strip(s.Line))
		if strings.ToLower(title) == sectionLower {
			sectionIndex = s.Index
			break
		}
	}
	if sectionIndex == "" {
		var names []string
		for _, s := range tocData.Parse.Sections {
			names = append(names, strings.TrimSpace(htmltext.Strip(s.Line)))
		}
		return "", fmt.Errorf("section %q not found in %q — available sections: %s", args.Section, args.Title, strings.Join(names, ", "))
	}

	contentURL := fmt.Sprintf("https://%s.wikipedia.org/w/api.php?action=parse&page=%s&prop=text&section=%s&format=json",
		lang, url.QueryEscape(args.Title), sectionIndex)
	contentBody, contentStatus, err := doGet(contentURL)
	if err != nil {
		return "", fmt.Errorf("could not reach Wikipedia: %w", err)
	}
	if contentStatus != http.StatusOK {
		return "", fmt.Errorf("Wikipedia returned HTTP %d fetching section %q", contentStatus, args.Section)
	}

	var contentData struct {
		Parse struct {
			Text map[string]string `json:"text"`
		} `json:"parse"`
	}
	if err := json.Unmarshal(contentBody, &contentData); err != nil {
		return "", fmt.Errorf("could not parse Wikipedia section response: %w", err)
	}
	html := contentData.Parse.Text["*"]
	if html == "" {
		return fmt.Sprintf("Section %q appears to be empty.", args.Section), nil
	}
	return strings.TrimSpace(htmltext.Strip(html)), nil
}
