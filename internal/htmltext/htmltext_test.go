package htmltext

import "testing"

func TestStripCollapsesWhitespace(t *testing.T) {
	in := "<p>Hello   <b>world</b></p>\n\n<p>line\ntwo</p>"
	got := Strip(in)
	want := "Hello world line two"
	if got != want {
		t.Errorf("Strip = %q, want %q", got, want)
	}
}

func TestStripRemovesScriptAndStyle(t *testing.T) {
	in := `<style>.a{color:red}</style><script>alert(1)</script>Visible`
	if got := Strip(in); got != "Visible" {
		t.Errorf("Strip = %q, want %q", got, "Visible")
	}
}

func TestStripDoesNotUnescapeEntities(t *testing.T) {
	// Snippet stripping leaves entities as-is (matches prior behaviour).
	if got := Strip("Tom &amp; Jerry"); got != "Tom &amp; Jerry" {
		t.Errorf("Strip = %q, want %q", got, "Tom &amp; Jerry")
	}
}
