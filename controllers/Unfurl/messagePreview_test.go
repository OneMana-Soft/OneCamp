package controllers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	business "github.com/akashc777/OneCamp/business/Unfurl"
)

// fakeMessagePreviews swaps a message card's picture and the workspace's
// switch, and puts them back after the test.
func fakeMessagePreviews(t *testing.T, on bool) {
	t.Helper()
	fakeBusiness(t)
	oldPicture, oldOn := cardPicture, linkPreviewsOn
	t.Cleanup(func() { cardPicture, linkPreviewsOn = oldPicture, oldOn })
	linkPreviewsOn = func(context.Context) bool { return on }
}

// With link previews in messages switched off (chat.link_previews), a
// message's card fetches nothing at all and says why; a doc's bookmark,
// which the switch doesn't govern, is still previewed.
func TestPreviewsSwitchedOffFetchNothingForAMessage(t *testing.T) {
	fakeMessagePreviews(t, false)
	asked := 0
	unfurlCard = func(context.Context, string, func() error) (business.Card, error) {
		asked++
		return business.Card{URL: "https://example.com/", Fetched: true, Title: "Example"}, nil
	}
	pictured := 0
	cardPicture = func(context.Context, string, string, func() error) (business.Picture, error) {
		pictured++
		return business.Picture{}, nil
	}
	rec := httptest.NewRecorder()
	Unfurl(rec, signedIn(httptest.NewRequest(http.MethodGet, "/unfurl?in=message&url=https://example.com/", nil)))
	card, _ := decode(t, rec)["data"].(map[string]any)
	if rec.Code != http.StatusOK || card["reason"] != business.ReasonOff || card["fetched"] != false {
		t.Errorf("a message's card with previews off: %d %v; want 200, not fetched, reason off", rec.Code, card)
	}
	rec = httptest.NewRecorder()
	Picture(rec, signedIn(httptest.NewRequest(http.MethodGet, "/unfurl/picture?kind=thumb&url=https://example.com/", nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("a picture with previews off: %d; want 404", rec.Code)
	}
	if asked != 0 || pictured != 0 {
		t.Fatalf("asked the business %d and %d times; with previews off nothing is fetched", asked, pictured)
	}
	rec = httptest.NewRecorder()
	Unfurl(rec, signedIn(httptest.NewRequest(http.MethodGet, "/unfurl?url=https://example.com/", nil)))
	if asked != 1 || rec.Code != http.StatusOK {
		t.Errorf("a doc's bookmark: %d, asked %d; the switch is the messages' only", rec.Code, asked)
	}
}

// A picture is served as nothing but a picture: its sniffed type, nosniff,
// a sandboxing Content-Security-Policy, kept a day by the browser, and only
// for someone signed in, counted against their picture budget.
func TestAPictureIsServedAsOnlyAPicture(t *testing.T) {
	fakeMessagePreviews(t, true)
	var gotURL, gotKind string
	cardPicture = func(_ context.Context, raw, kind string, budget func() error) (business.Picture, error) {
		gotURL, gotKind = raw, kind
		if budget == nil {
			t.Error("the person's budget must reach the business")
		}
		return business.Picture{Body: []byte("\x89PNG\r\n\x1a\n"), ContentType: "image/png"}, nil
	}
	rec := httptest.NewRecorder()
	Picture(rec, httptest.NewRequest(http.MethodGet, "/unfurl/picture?kind=thumb&url=https://example.com/", nil))
	if rec.Code != http.StatusUnauthorized || gotURL != "" {
		t.Fatalf("nobody signed in: %d; want 401 and nothing asked", rec.Code)
	}
	rec = httptest.NewRecorder()
	Picture(rec, signedIn(httptest.NewRequest(http.MethodGet, "/unfurl/picture?kind=thumb&url=https://example.com/a", nil)))
	h := rec.Header()
	if rec.Code != http.StatusOK || gotURL != "https://example.com/a" || gotKind != "thumb" {
		t.Fatalf("got %d for %q %q", rec.Code, gotURL, gotKind)
	}
	want := map[string]string{
		"Content-Type":            "image/png",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
		"Cache-Control":           "private, max-age=86400",
	}
	for k, v := range want {
		if h.Get(k) != v {
			t.Errorf("%s: %q; want %q", k, h.Get(k), v)
		}
	}
	if rec.Body.String() != "\x89PNG\r\n\x1a\n" {
		t.Errorf("body %q", rec.Body.String())
	}
}

// What can go wrong says so without a fault: a bad link or kind is 400, a
// card with no picture 404 (asked again in ten minutes), a spent budget 429
// with when to try again.
func TestAPictureThatCantBeServedSaysWhy(t *testing.T) {
	fakeMessagePreviews(t, true)
	for err, code := range map[error]int{
		business.ErrInvalidURL:    http.StatusBadRequest,
		business.ErrBadKind:       http.StatusBadRequest,
		business.ErrNoPicture:     http.StatusNotFound,
		errLimited{retryAfter: 9}: http.StatusTooManyRequests,
	} {
		err := err
		cardPicture = func(context.Context, string, string, func() error) (business.Picture, error) {
			return business.Picture{}, err
		}
		rec := httptest.NewRecorder()
		Picture(rec, signedIn(httptest.NewRequest(http.MethodGet, "/unfurl/picture?kind=icon&url=https://example.com/", nil)))
		if rec.Code != code {
			t.Errorf("%v: %d; want %d", err, rec.Code, code)
		}
		if rec.Header().Get("Content-Type") == "image/png" {
			t.Errorf("%v: answered as a picture", err)
		}
	}
	cardPicture = func(context.Context, string, string, func() error) (business.Picture, error) {
		return business.Picture{}, errors.New("redis down")
	}
	rec := httptest.NewRecorder()
	Picture(rec, signedIn(httptest.NewRequest(http.MethodGet, "/unfurl/picture?kind=icon&url=https://example.com/", nil)))
	if rec.Code < 500 {
		t.Errorf("a fault: %d; want a retry-later", rec.Code)
	}
}
