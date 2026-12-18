package webpage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/stevelittlefish/lemon-chat/internal/netguard"
)

// MaxBody is the most of a response Fetch reads.
const MaxBody = 5 << 20

// ErrChallenge is returned when a page sits behind a bot check (Cloudflare's
// "Just a moment…") that only a real browser can pass.
var ErrChallenge = errors.New("page is behind a bot check that needs a real browser")

// HTTPError is returned for an error status.
type HTTPError struct{ Status int }

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.Status) }

// UnsupportedTypeError is returned for a response that isn't HTML or text.
type UnsupportedTypeError struct{ MediaType string }

func (e *UnsupportedTypeError) Error() string {
	return fmt.Sprintf("can't read %s content", e.MediaType)
}

// Fetch downloads a page with client (nil uses http.DefaultClient) and parses
// it: HTML into sections, other text into chunks. The context sets the
// timeout. Errors from the client (netguard.ErrBlocked among them) are
// returned wrapped.
func Fetch(ctx context.Context, client *http.Client, pageURL string) (*Entry, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", pageURL, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	req.Header.Set("User-Agent", netguard.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,*/*;q=0.5")

	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.Header.Get("Cf-Mitigated") == "challenge" {
		return nil, ErrChallenge
	}
	if resp.StatusCode >= 400 {
		return nil, &HTTPError{Status: resp.StatusCode}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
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
	raw := strings.ToValidUTF8(string(body), "�")

	var page *Page
	switch {
	case mediaType == "text/html" || mediaType == "application/xhtml+xml":
		page = Parse(raw, finalURL)
	case strings.HasPrefix(mediaType, "text/") || mediaType == "application/json" ||
		strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "xml") ||
		mediaType == "application/javascript":
		page = PlainText(raw, finalURL)
	default:
		return nil, &UnsupportedTypeError{MediaType: mediaType}
	}
	return &Entry{Page: page, Raw: raw}, nil
}
