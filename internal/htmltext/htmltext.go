// Package htmltext strips HTML snippets (search result snippets, titles) to
// plain text. Whole pages are parsed by the webpage package instead.
package htmltext

import (
	"regexp"
	"strings"
)

var (
	reScript = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	reStyle  = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	reTag    = regexp.MustCompile(`<[^>]+>`)
	reSpace  = regexp.MustCompile(`\s+`)
)

// Strip removes scripts, styles, and all tags, collapsing every run of
// whitespace to a single space. Suitable for short snippets and titles where
// layout does not matter.
func Strip(s string) string {
	s = reScript.ReplaceAllString(s, " ")
	s = reStyle.ReplaceAllString(s, " ")
	s = reTag.ReplaceAllString(s, " ")
	s = reSpace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}
