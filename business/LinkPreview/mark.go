// Package business (LinkPreview) is the message side of link previews (chat
// P4, PROGRAM.md D-M14): a link to another site in a message shows a small
// card read by this server (business/Unfurl), and the message's sender, or
// an admin as with deletes, can take a card away.
//
// A card taken away is marked on the link itself: its <a> gains
// data-preview="off" in the message's own HTML. So the choice travels with
// the message everywhere it is read (a page, a thread, a pin, a forward, a
// live update) with no second store and no field for every list to select,
// and the web app's link finder skips a marked link.
package business

import (
	"bytes"
	"strings"

	unfurlBusiness "github.com/akashc777/OneCamp/business/Unfurl"
	"golang.org/x/net/html"
)

// offAttr is what a hidden link carries. It is put first in the tag, so it
// wins over any data-preview the link already had (the first of two equal
// attributes is the one HTML reads).
const offAttr = ` data-preview="off"`

// samePage is a link's identity for a card: its canonical address without
// its fragment, as business/Unfurl keys a card. ok is false for anything that
// isn't an http or https link.
func samePage(raw string) (string, bool) {
	u, err := unfurlBusiness.Canonical(raw)
	if err != nil {
		return "", false
	}
	u.Fragment, u.RawFragment = "", ""
	return u.String(), true
}

// MarkOff answers src with every link to target's page marked
// data-preview="off", and whether any link changed. Nothing else in src
// changes, byte for byte: the tokenizer's raw text of every other token is
// written back as it was, and a marked tag only gains the attribute after its
// "<a". A link already marked off is left alone. Pure.
func MarkOff(src, target string) (string, bool) {
	want, ok := samePage(target)
	if !ok || !strings.Contains(strings.ToLower(src), "<a") {
		return src, false
	}
	var out bytes.Buffer
	out.Grow(len(src) + len(offAttr))
	changed := false
	z := html.NewTokenizer(strings.NewReader(src))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			// What is left, a tag cut off at the end among it, as it was.
			out.Write(z.Raw())
			break
		}
		// Raw is only good until the next call on z: copy it first.
		raw := append([]byte(nil), z.Raw()...)
		if (tt == html.StartTagToken || tt == html.SelfClosingTagToken) && len(raw) > 2 {
			if name, hasAttr := z.TagName(); string(name) == "a" && hasAttr && linksTo(z, want) {
				out.Write(raw[:2])
				out.WriteString(offAttr)
				out.Write(raw[2:])
				changed = true
				continue
			}
		}
		out.Write(raw)
	}
	if !changed {
		return src, false
	}
	return out.String(), true
}

// linksTo reads the tag's attributes and reports whether its href is want's
// page and it isn't already marked off.
func linksTo(z *html.Tokenizer, want string) bool {
	match, off := false, false
	for {
		key, val, more := z.TagAttr()
		switch string(key) {
		case "href":
			if got, ok := samePage(string(val)); ok && got == want {
				match = true
			}
		case "data-preview":
			if strings.EqualFold(strings.TrimSpace(string(val)), "off") {
				off = true
			}
		}
		if !more {
			break
		}
	}
	return match && !off
}

// CarryOff answers after, a message's HTML as an edit saves it, with
// data-preview="off" on every link to a page that had its card taken off in
// before, the HTML the edit replaces: an editor doesn't keep the attribute,
// and the card would come back with every edit. A link is matched by its
// href's page, as MarkOff marks it, so a link that was off stays off whatever
// its words now say, and a link to any other page, new in the edit, gets no
// mark. Nothing else in after changes. Pure.
func CarryOff(before, after string) string {
	for _, page := range offPages(before) {
		after, _ = MarkOff(after, page)
	}
	return after
}

// offPages is the pages of src's links marked data-preview="off", each once,
// in the order they come. Pure.
func offPages(src string) []string {
	if !strings.Contains(src, "data-preview") {
		return nil
	}
	var pages []string
	seen := map[string]bool{}
	z := html.NewTokenizer(strings.NewReader(src))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return pages
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		if name, hasAttr := z.TagName(); string(name) != "a" || !hasAttr {
			continue
		}
		// The first of two equal attributes is the one HTML reads.
		page, off, hrefSeen, previewSeen := "", false, false, false
		for more := true; more; {
			var key, val []byte
			key, val, more = z.TagAttr()
			switch {
			case string(key) == "href" && !hrefSeen:
				hrefSeen = true
				page, _ = samePage(string(val))
			case string(key) == "data-preview" && !previewSeen:
				previewSeen = true
				off = strings.EqualFold(strings.TrimSpace(string(val)), "off")
			}
		}
		if off && page != "" && !seen[page] {
			seen[page] = true
			pages = append(pages, page)
		}
	}
}
