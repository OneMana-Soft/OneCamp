package business

import (
	"strings"
	"testing"
)

// Taking a card away changes only that link's data-preview, and nothing else
// in the message, byte for byte: not the other links, not the same address
// written as text, not the odd spacing, entities, comments or casing.
func TestMarkOffChangesOnlyThatLinksAttribute(t *testing.T) {
	src := `<p>See <A HREF="https://example.com/launch?utm_source=x#plan" target=_blank rel="noopener">the plan</A>` +
		` &amp; <a href='https://other.example/'>other</a> and https://example.com/launch as text,` +
		`<!-- <a href="https://example.com/launch"> --> <code>&lt;a href="https://example.com/launch"&gt;</code>` +
		`<br/><a  class="x"   href="https://EXAMPLE.com/launch" data-preview="on">again</a>` +
		`<a href="javascript:alert(1)">js</a><img src="https://example.com/launch"></p>`
	got, changed := MarkOff(src, "https://example.com/launch")
	if !changed {
		t.Fatal("nothing marked")
	}
	want := `<p>See <A data-preview="off" HREF="https://example.com/launch?utm_source=x#plan" target=_blank rel="noopener">the plan</A>` +
		` &amp; <a href='https://other.example/'>other</a> and https://example.com/launch as text,` +
		`<!-- <a href="https://example.com/launch"> --> <code>&lt;a href="https://example.com/launch"&gt;</code>` +
		`<br/><a data-preview="off"  class="x"   href="https://EXAMPLE.com/launch" data-preview="on">again</a>` +
		`<a href="javascript:alert(1)">js</a><img src="https://example.com/launch"></p>`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if strings.Replace(strings.Replace(got, offAttr, "", 1), offAttr, "", 1) != src {
		t.Error("taking the two attributes back out must give the message as it was")
	}
}

// Marking twice changes nothing the second time; a link to another page, a
// message without links, a bad target and a tag cut off at the end are left
// exactly as they were.
func TestMarkOffIsIdempotentAndLeavesTheRestAlone(t *testing.T) {
	once, _ := MarkOff(`<a href="https://example.com/a">a</a>`, "https://example.com/a")
	if twice, changed := MarkOff(once, "https://example.com/a#x"); changed || twice != once {
		t.Errorf("marked again: %v %q", changed, twice)
	}
	for _, c := range []struct{ src, target string }{
		{`<a href="https://example.com/b">b</a>`, "https://example.com/a"},
		{`plain words https://example.com/a`, "https://example.com/a"},
		{`<a href="https://example.com/a">a</a>`, "javascript:alert(1)"},
		{`<a href="https://example.com/a">a</a>`, ""},
	} {
		if got, changed := MarkOff(c.src, c.target); changed || got != c.src {
			t.Errorf("MarkOff(%q, %q) = %q, %v; want it unchanged", c.src, c.target, got, changed)
		}
	}
	cut := `<a href="https://example.com/a">a</a> and <a href="https://exa`
	got, changed := MarkOff(cut, "https://example.com/a")
	if !changed || got != `<a data-preview="off" href="https://example.com/a">a</a> and <a href="https://exa` {
		t.Errorf("a message ending in a cut-off tag: %q", got)
	}
}

// An edit keeps a card that was taken off away: every link to a page that
// was marked off before is marked again in the edit's HTML, whatever its
// words now say, and a link to another page (one there before, or new in the
// edit) gets no mark. Nothing else in the edit's HTML changes.
func TestCarryOffKeepsALinkThatWasOffOffByItsPage(t *testing.T) {
	before := `<p>See <a data-preview="off" href="https://example.com/launch" target="_blank">launch</a> and <a href="https://other.example/">other</a></p>`
	after := `<p>Now <a href="https://example.com/launch?utm_source=x#top" target="_blank">the launch</a>, <a href="https://other.example/">other</a> and <a href="https://new.example/">new</a> <a href="https://example.com/launch">again</a></p>`
	want := `<p>Now <a data-preview="off" href="https://example.com/launch?utm_source=x#top" target="_blank">the launch</a>, <a href="https://other.example/">other</a> and <a href="https://new.example/">new</a> <a data-preview="off" href="https://example.com/launch">again</a></p>`
	if got := CarryOff(before, after); got != want {
		t.Errorf("CarryOff:\n got %s\nwant %s", got, want)
	}
	for _, c := range []struct{ name, before string }{
		{"nothing was off", `<p><a href="https://example.com/launch">launch</a></p>`},
		{"the first of two data-preview isn't off", `<p><a data-preview="on" data-preview="off" href="https://example.com/launch">launch</a></p>`},
		{"another page was off", `<p><a data-preview="off" href="https://gone.example/">gone</a></p>`},
		{"no message before", ``},
	} {
		if got := CarryOff(c.before, after); got != after {
			t.Errorf("%s: %s; want the edit's HTML as it is", c.name, got)
		}
	}
	if got := CarryOff(before, `<p>No links now</p>`); got != `<p>No links now</p>` {
		t.Errorf("the off link edited away: %s", got)
	}
	if got := CarryOff(want, want); got != want {
		t.Errorf("carried twice: %s", got)
	}
}
