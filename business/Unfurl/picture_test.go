package business

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/helpers/safefetch"
	"github.com/akashc777/OneCamp/models/redis/registry"
)

// The bytes of a 1x1 PNG, and an SVG that says it's a PNG.
var (
	onePixelPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\x00\x01\x00\x00\x05\x00\x01\r\n-\xb4\x00\x00\x00\x00IEND\xaeB`\x82")
	svgAsPNG    = []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>alert(2)</script></svg>`)
)

const pictured = `<html><head><title>Launch</title>
<meta property="og:image" content="https://cdn.example.com/launch.png">
<link rel="icon" href="https://example.com/favicon.png"></head></html>`

// pictureFakes swap the picture cache and the hourly counts of the bytes
// kept, and record every fetch's bounds. A fetch reads at most its MaxBytes,
// as safefetch does, and says when there was more.
type pictureFakes struct {
	*fakes
	pictures map[string]cachedPicture
	ttls     map[string]time.Duration
	options  map[string]safefetch.Options
	kept     map[int64]int64
	now      time.Time
}

func usePictureFakes(t *testing.T) *pictureFakes {
	f := &pictureFakes{fakes: useFakes(t), pictures: map[string]cachedPicture{}, ttls: map[string]time.Duration{}, options: map[string]safefetch.Options{},
		kept: map[int64]int64{}, now: time.Date(2026, 12, 7, 10, 30, 0, 0, time.UTC)}
	inner, oldGet, oldSet := fetch, getPicture, setPicture
	oldNow, oldAdd, oldIn := keptNow, addKept, keptIn
	fetch = func(ctx context.Context, raw string, o safefetch.Options) (*safefetch.Response, error) {
		f.options[raw] = o
		r, err := inner(ctx, raw, o)
		if r != nil && o.MaxBytes > 0 && int64(len(r.Body)) > o.MaxBytes {
			cut := *r
			cut.Body, cut.Truncated = r.Body[:o.MaxBytes], true
			return &cut, err
		}
		return r, err
	}
	keptNow = func() time.Time { return f.now }
	addKept = func(_ context.Context, hour, n int64) error { f.kept[hour] += n; return nil }
	keptIn = func(_ context.Context, hours []int64) (int64, error) {
		var total int64
		for _, h := range hours {
			total += f.kept[h]
		}
		return total, nil
	}
	getPicture = func(_ context.Context, key, kind string, p *cachedPicture) bool {
		got, ok := f.pictures[key+"|"+kind]
		*p = got
		return ok
	}
	setPicture = func(_ context.Context, key, kind string, p cachedPicture, ttl time.Duration) {
		f.pictures[key+"|"+kind], f.ttls[key+"|"+kind] = p, ttl
	}
	t.Cleanup(func() {
		fetch, getPicture, setPicture = inner, oldGet, oldSet
		keptNow, addKept, keptIn = oldNow, oldAdd, oldIn
	})
	return f
}

// hour is the fakes' clock's hour, as the kept counts are keyed.
func (f *pictureFakes) hour() int64 { return f.now.Unix() / 3600 }

// keptToday is what the last day's counts hold, as reservePicture sums them.
func (f *pictureFakes) keptToday() int64 {
	var total int64
	for h := f.hour() - keptHours + 1; h <= f.hour(); h++ {
		total += f.kept[h]
	}
	return total
}

func picture(raw string, body []byte, claims string) *safefetch.Response {
	return &safefetch.Response{URL: mustURL(raw), Status: 200, ContentType: claims, Body: body}
}

// A message's card shows the picture its page names, read once by this
// server and kept a day; the next reader's ask costs nothing and fetches
// nothing.
func TestACardsPictureIsReadOnceFromItsOwnCardAndKept(t *testing.T) {
	f := usePictureFakes(t)
	f.pages["https://example.com/launch"] = htmlPage("https://example.com/launch", pictured)
	f.pages["https://cdn.example.com/launch.png"] = picture("https://cdn.example.com/launch.png", onePixelPNG, "image/png")
	asked := 0
	budget := func() error { asked++; return nil }
	p, err := CardPicture(context.Background(), "https://example.com/launch?utm_source=x", KindThumb, budget)
	if err != nil || p.ContentType != "image/png" || string(p.Body) != string(onePixelPNG) {
		t.Fatalf("got %q %v", p.ContentType, err)
	}
	if _, err := CardPicture(context.Background(), "https://example.com/launch", KindThumb, budget); err != nil {
		t.Fatal(err)
	}
	if len(f.fetched) != 2 || asked != 2 {
		t.Errorf("fetched %v, budget asked %d; want the page and its picture once each", f.fetched, asked)
	}
	for k, ttl := range f.ttls {
		if ttl != registry.UnfurlPicture.TTL {
			t.Errorf("%s kept %v; want a day", k, ttl)
		}
	}
}

// Never a picture address the client names: the link given is a page's, and
// only the picture its card names is fetched. A link that is itself a
// picture has no card to read one from.
func TestOnlyThePictureTheCardNamesIsEverFetched(t *testing.T) {
	f := usePictureFakes(t)
	f.pages["https://cdn.example.com/launch.png"] = picture("https://cdn.example.com/launch.png", onePixelPNG, "image/png")
	if _, err := CardPicture(context.Background(), "https://cdn.example.com/launch.png", KindThumb, func() error { return nil }); !errors.Is(err, ErrNoPicture) {
		t.Fatalf("a picture's own address: %v; want ErrNoPicture", err)
	}
	if len(f.fetched) != 1 || f.fetched[0] != "https://cdn.example.com/launch.png" {
		t.Errorf("fetched %v; want only the page read for its card", f.fetched)
	}
	// A page with a card: the picture fetched is the one its card names, never
	// the address the client gave.
	f.fetched = nil
	f.pages["https://example.com/launch"] = htmlPage("https://example.com/launch", pictured)
	if p, err := CardPicture(context.Background(), "https://example.com/launch", KindThumb, func() error { return nil }); err != nil || string(p.Body) != string(onePixelPNG) {
		t.Fatalf("a page's card picture: %q %v; want the card's picture", p.Body, err)
	}
	if got, want := fmt.Sprint(f.fetched), "[https://example.com/launch https://cdn.example.com/launch.png]"; got != want {
		t.Errorf("fetched %s; want %s: the page, then its card's picture", got, want)
	}
	// Its icon too: the one its card names, from the card already read.
	f.pages["https://example.com/favicon.png"] = picture("https://example.com/favicon.png", onePixelPNG, "image/png")
	if _, err := CardPicture(context.Background(), "https://example.com/launch", KindIcon, func() error { return nil }); err != nil {
		t.Fatalf("a page's card icon: %v", err)
	}
	if got, want := fmt.Sprint(f.fetched), "[https://example.com/launch https://cdn.example.com/launch.png https://example.com/favicon.png]"; got != want {
		t.Errorf("fetched %s; want %s: then its card's icon", got, want)
	}
	for _, bad := range []string{"image", "svg", ""} {
		if _, err := CardPicture(context.Background(), "https://example.com/launch", bad, func() error { return nil }); !errors.Is(err, ErrBadKind) {
			t.Errorf("kind %q: %v; want ErrBadKind", bad, err)
		}
	}
}

// Images only, by the bytes: an SVG (it can carry a script) or HTML that
// says it's a PNG is no picture, and that is remembered briefly; so is a
// card without one.
func TestASVGOrPageDressedAsAPictureIsRefusedByItsBytes(t *testing.T) {
	f := usePictureFakes(t)
	f.pages["https://example.com/launch"] = htmlPage("https://example.com/launch", pictured)
	f.pages["https://cdn.example.com/launch.png"] = picture("https://cdn.example.com/launch.png", svgAsPNG, "image/png")
	f.pages["https://example.com/favicon.png"] = picture("https://example.com/favicon.png", []byte("<html><body>hi</body></html>"), "image/png")
	for _, kind := range []string{KindThumb, KindIcon} {
		if _, err := CardPicture(context.Background(), "https://example.com/launch", kind, func() error { return nil }); !errors.Is(err, ErrNoPicture) {
			t.Errorf("%s: %v; want ErrNoPicture", kind, err)
		}
	}
	for k, p := range f.pictures {
		if !p.Failed || len(p.Body) != 0 || f.ttls[k] != failureTTL {
			t.Errorf("%s kept %+v for %v; want a failure for %v", k, p, f.ttls[k], failureTTL)
		}
	}
	f.pages["https://example.com/plain"] = htmlPage("https://example.com/plain", `<title>No picture</title>`)
	if _, err := CardPicture(context.Background(), "https://example.com/plain", KindThumb, func() error { return nil }); !errors.Is(err, ErrNoPicture) {
		t.Errorf("a card without a picture: %v; want ErrNoPicture", err)
	}
}

// A refused budget fetches nothing more.
func TestARefusedBudgetFetchesNoPicture(t *testing.T) {
	f := usePictureFakes(t)
	f.pages["https://example.com/launch"] = htmlPage("https://example.com/launch", pictured)
	stop := errors.New("limited")
	calls := 0
	_, err := CardPicture(context.Background(), "https://example.com/launch", KindThumb, func() error {
		calls++
		if calls == 2 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || len(f.fetched) != 1 {
		t.Errorf("got %v after %v; want the refusal and only the page fetched", err, f.fetched)
	}
	if len(f.pictures) != 0 {
		t.Errorf("a refusal was kept: %v", f.pictures)
	}
}

// Every fetch a preview makes keeps to the web's ports at every redirect,
// follows at most three redirects, and reads a small body in a short time:
// the page, its oEmbed answer, and its pictures alike.
func TestEveryPreviewFetchIsBounded(t *testing.T) {
	f := usePictureFakes(t)
	f.pages["https://example.com/launch"] = htmlPage("https://example.com/launch", pictured)
	f.pages["https://cdn.example.com/launch.png"] = picture("https://cdn.example.com/launch.png", onePixelPNG, "image/png")
	f.pages["https://example.com/favicon.png"] = picture("https://example.com/favicon.png", onePixelPNG, "image/png")
	for _, kind := range []string{KindThumb, KindIcon} {
		if _, err := CardPicture(context.Background(), "https://example.com/launch", kind, func() error { return nil }); err != nil {
			t.Fatal(kind, err)
		}
	}
	_, _ = Unfurl(context.Background(), "https://www.youtube.com/watch?v=abc", func() error { return nil })
	if len(f.options) < 4 {
		t.Fatalf("saw %d fetches; want the page, both pictures and an oEmbed ask", len(f.options))
	}
	for raw, o := range f.options {
		if !o.WebPortsOnly || o.MaxRedirects != 3 || o.MaxBytes <= 0 || o.MaxBytes > pageMaxBytes || o.Timeout <= 0 || o.Timeout > safefetch.DefaultTimeout {
			t.Errorf("%s fetched with %+v; want web ports only, 3 redirects, at most %d bytes in at most %v", raw, o, pageMaxBytes, safefetch.DefaultTimeout)
		}
	}
	if o := f.options["https://cdn.example.com/launch.png"]; o.MaxBytes != thumbMaxBytes {
		t.Errorf("a thumbnail reads up to %d bytes; want %d", o.MaxBytes, thumbMaxBytes)
	}
	if o := f.options["https://example.com/favicon.png"]; o.MaxBytes != cardIconMaxBytes {
		t.Errorf("an icon reads up to %d bytes; want %d", o.MaxBytes, cardIconMaxBytes)
	}
}

// Fetches are limited per person and for the workspace together: a person
// within their own minute is still refused once the workspace's is spent,
// and a person past theirs never counts against the workspace.
func TestFetchesAreLimitedPerPersonAndForTheWorkspace(t *testing.T) {
	old := allowWindow
	t.Cleanup(func() { allowWindow = old })
	counts := map[string]int{}
	allowWindow = func(_ context.Context, action, who string, limit int) (bool, int) {
		counts[action+"|"+who]++
		return counts[action+"|"+who] <= limit, 42
	}
	for i := 0; i < FetchesPerMinute; i++ {
		if ok, _ := AllowFetch(context.Background(), "preview", "sam"); !ok {
			t.Fatalf("fetch %d refused within the person's %d", i+1, FetchesPerMinute)
		}
	}
	if ok, retry := AllowFetch(context.Background(), "preview", "sam"); ok || retry != 42 {
		t.Fatalf("past the person's minute: %v %d; want refused with when", ok, retry)
	}
	if counts["preview|workspace"] != FetchesPerMinute {
		t.Errorf("the workspace counted %d; a refused person's fetch must not count", counts["preview|workspace"])
	}
	counts["preview|workspace"] = WorkspaceFetchesPerMinute
	if ok, _ := AllowFetch(context.Background(), "preview", "kim"); ok {
		t.Error("the workspace's minute was spent, but a new person's fetch went ahead")
	}
	if WorkspaceFetchesPerMinute <= FetchesPerMinute {
		t.Errorf("the workspace's %d must allow more than one person's %d", WorkspaceFetchesPerMinute, FetchesPerMinute)
	}
}

// sized is a PNG of exactly n bytes: the PNG's own, then padding.
func sized(n int) []byte {
	b := make([]byte, n)
	copy(b, onePixelPNG)
	return b
}

// A card's thumbnail is kept only up to 256 KB and its icon only up to
// 64 KB: one byte more is no picture (remembered briefly as one that
// couldn't be read), and nothing of it is kept or counted.
func TestACardsPicturesAreKeptOnlyUpToTheirCaps(t *testing.T) {
	if thumbMaxBytes != 256<<10 || cardIconMaxBytes != 64<<10 {
		t.Fatalf("caps %d and %d; want a 256 KB thumbnail and a 64 KB icon", thumbMaxBytes, cardIconMaxBytes)
	}
	for _, c := range []struct {
		kind, src string
		size      int
		kept      bool
	}{
		{KindThumb, "https://cdn.example.com/launch.png", thumbMaxBytes, true},
		{KindThumb, "https://cdn.example.com/launch.png", thumbMaxBytes + 1, false},
		{KindIcon, "https://example.com/favicon.png", cardIconMaxBytes, true},
		{KindIcon, "https://example.com/favicon.png", cardIconMaxBytes + 1, false},
	} {
		f := usePictureFakes(t)
		f.pages["https://example.com/launch"] = htmlPage("https://example.com/launch", pictured)
		f.pages[c.src] = picture(c.src, sized(c.size), "image/png")
		p, err := CardPicture(context.Background(), "https://example.com/launch", c.kind, func() error { return nil })
		if c.kept {
			if err != nil || len(p.Body) != c.size {
				t.Errorf("%s of %d bytes: %d bytes, %v; want it served", c.kind, c.size, len(p.Body), err)
			}
			if f.keptToday() != int64(c.size) {
				t.Errorf("%s of %d bytes: the day counts %d; want its bytes", c.kind, c.size, f.keptToday())
			}
			continue
		}
		if !errors.Is(err, ErrNoPicture) {
			t.Errorf("%s of %d bytes: %v; want ErrNoPicture", c.kind, c.size, err)
		}
		for k, kept := range f.pictures {
			if !kept.Failed || len(kept.Body) != 0 {
				t.Errorf("%s of %d bytes: kept %d bytes under %s; want none", c.kind, c.size, len(kept.Body), k)
			}
		}
		if f.keptToday() != 0 {
			t.Errorf("%s of %d bytes: the day counts %d; want nothing", c.kind, c.size, f.keptToday())
		}
	}
}

// The workspace keeps at most PictureBytesPerDay of card pictures in any 24
// hours, counted by what each kept. Past that a card's picture is
// ErrNoPicture (the card shows none, its reader sees no error): it is not
// fetched, nothing is kept or counted, and no fetch is spent on it; once the
// day that filled it has passed, pictures are kept again.
func TestAWorkspacesDayOfKeptPicturesIsBounded(t *testing.T) {
	f := usePictureFakes(t)
	f.pages["https://example.com/launch"] = htmlPage("https://example.com/launch", pictured)
	f.pages["https://cdn.example.com/launch.png"] = picture("https://cdn.example.com/launch.png", onePixelPNG, "image/png")
	f.pages["https://example.com/next"] = htmlPage("https://example.com/next", strings.Replace(pictured, "launch.png", "next.png", 1))
	f.pages["https://cdn.example.com/next.png"] = picture("https://cdn.example.com/next.png", onePixelPNG, "image/png")
	// Three hours ago the workspace kept all but one thumbnail's worth.
	filled := f.hour() - 3
	f.kept[filled] = PictureBytesPerDay - thumbMaxBytes
	asked := 0
	budget := func() error { asked++; return nil }

	// The last thumbnail's worth: kept, and counted as the bytes it kept.
	if p, err := CardPicture(context.Background(), "https://example.com/launch", KindThumb, budget); err != nil || len(p.Body) != len(onePixelPNG) {
		t.Fatalf("within the day: %d bytes, %v; want the picture", len(p.Body), err)
	}
	if got, want := f.kept[f.hour()], int64(len(onePixelPNG)); got != want {
		t.Fatalf("this hour counts %d; want the %d bytes kept", got, want)
	}
	// Kept already: served from the cache, at no cost to the day.
	if _, err := CardPicture(context.Background(), "https://example.com/launch", KindThumb, budget); err != nil || f.kept[f.hour()] != int64(len(onePixelPNG)) {
		t.Fatalf("a kept picture again: %v, the hour counts %d; want it free", err, f.kept[f.hour()])
	}

	// Another card's thumbnail would pass the day: no picture, nothing
	// fetched for it, kept or counted, and no fetch spent on it.
	f.fetched, asked = nil, 0
	if _, err := CardPicture(context.Background(), "https://example.com/next", KindThumb, budget); !errors.Is(err, ErrNoPicture) {
		t.Fatalf("past the day: %v; want ErrNoPicture", err)
	}
	if fmt.Sprint(f.fetched) != "[https://example.com/next]" || asked != 1 {
		t.Errorf("past the day fetched %v with %d fetches spent; want the card's page alone", f.fetched, asked)
	}
	for k, p := range f.pictures {
		if strings.HasSuffix(k, "|"+KindThumb) && k != cacheKey(mustURL("https://example.com/launch"))+"|"+KindThumb {
			t.Errorf("past the day kept %+v under %s; want nothing", p, k)
		}
	}
	if got, want := f.kept[f.hour()], int64(len(onePixelPNG)); got != want {
		t.Errorf("past the day the hour counts %d; want still %d", got, want)
	}

	// 24 hours after the hour that filled it, it still counts; an hour
	// later it has aged out (its pictures with it), and pictures are kept
	// again.
	f.now = f.now.Add(time.Duration(filled+24-f.hour()) * time.Hour)
	if _, err := CardPicture(context.Background(), "https://example.com/next", KindThumb, budget); !errors.Is(err, ErrNoPicture) {
		t.Fatalf("24 hours on: %v; want still ErrNoPicture", err)
	}
	f.now = f.now.Add(time.Hour)
	if _, err := CardPicture(context.Background(), "https://example.com/next", KindThumb, budget); err != nil {
		t.Fatalf("25 hours on: %v; want the picture", err)
	}
	if PictureBytesPerDay != 100<<20 {
		t.Errorf("the day's bound is %d; want 100 MB", PictureBytesPerDay)
	}
}

// refuseCancelled makes the day's counts and the picture cache refuse a
// cancelled context, as go-redis does (its pool checks the context before
// every command).
func (f *pictureFakes) refuseCancelled() {
	addKept = func(ctx context.Context, hour, n int64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		f.kept[hour] += n
		return nil
	}
	setPicture = func(ctx context.Context, key, kind string, p cachedPicture, ttl time.Duration) {
		if ctx.Err() == nil {
			f.pictures[key+"|"+kind], f.ttls[key+"|"+kind] = p, ttl
		}
	}
}

// A reader who leaves (closes the tab, leaves the channel) cancels the
// request. What was reserved for the picture is given back all the same, so
// the day never counts bytes that weren't kept: when the reader left during
// the fetch, while the day's count was read, or after the bytes arrived (then
// the picture is kept and counted as its own bytes).
func TestAReaderWhoLeavesMidFetchLeavesNothingCounted(t *testing.T) {
	const page, src = "https://example.com/launch", "https://cdn.example.com/launch.png"
	for _, c := range []struct {
		name  string
		leave func(f *pictureFakes, cancel context.CancelFunc)
		kept  int64
	}{
		{"during the picture's fetch", func(f *pictureFakes, cancel context.CancelFunc) {
			prev := fetch
			fetch = func(c context.Context, raw string, o safefetch.Options) (*safefetch.Response, error) {
				if raw == src {
					cancel()
					return nil, context.Canceled
				}
				return prev(c, raw, o)
			}
		}, 0},
		{"while the day's count was read", func(f *pictureFakes, cancel context.CancelFunc) {
			keptIn = func(context.Context, []int64) (int64, error) {
				cancel()
				return 0, context.Canceled
			}
		}, 0},
		{"after the bytes arrived", func(f *pictureFakes, cancel context.CancelFunc) {
			prev := fetch
			fetch = func(c context.Context, raw string, o safefetch.Options) (*safefetch.Response, error) {
				r, err := prev(c, raw, o)
				if raw == src {
					cancel()
				}
				return r, err
			}
		}, 1000},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := usePictureFakes(t)
			f.refuseCancelled()
			f.pages[page] = htmlPage(page, pictured)
			f.pages[src] = picture(src, sized(1000), "image/png")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.leave(f, cancel)
			p, err := CardPicture(ctx, page, KindThumb, func() error { return nil })
			if got := f.keptToday(); got != c.kept {
				t.Errorf("the day counts %d bytes; want %d (what was kept)", got, c.kept)
			}
			var held int64
			for _, kept := range f.pictures {
				held += int64(len(kept.Body))
			}
			if held != c.kept {
				t.Errorf("%d bytes kept (%v, %d served); want %d", held, err, len(p.Body), c.kept)
			}
		})
	}
}
