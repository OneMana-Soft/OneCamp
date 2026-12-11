package business

import (
	"context"
	"errors"
	"time"

	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
)

// A message's link card (chat P4, design C26) shows the page's picture as a
// 72 px thumbnail and its site's icon. Neither is ever loaded from the site
// by a reader's browser: this server reads each once, through safefetch, keeps
// it a day and serves it (GET /unfurl/picture), so the site never learns who
// read the message, and a picture can't be swapped for something else after
// the card was made.

// KindThumb is a card's thumbnail: its page's picture, bounded small.
const KindThumb = "thumb"

const (
	// thumbMaxBytes bounds a thumbnail: a 72 px picture needs far less, so a
	// larger one is never kept (keptBytes.go).
	thumbMaxBytes = 256 << 10
	// cardIconMaxBytes bounds a card's icon: a favicon is a few KB.
	cardIconMaxBytes = 64 << 10
	// pictureTimeout is how long a card's picture may take to arrive.
	pictureTimeout = 5 * time.Second
)

// ErrNoPicture is a card with no picture of that kind that could be read.
var ErrNoPicture = errors.New("unfurl: no picture for this link")

// cachedPicture is a card's picture as the cache keeps it.
type cachedPicture struct {
	Type string `json:"type,omitempty"`
	Body []byte `json:"body,omitempty"`
	// Failed is a picture that couldn't be read: asked again after failureTTL.
	Failed bool `json:"failed,omitempty"`
}

// Seams for tests: the picture cache.
var (
	getPicture = func(ctx context.Context, key, kind string, p *cachedPicture) bool {
		ok, err := redisStore.GetJSON(ctx, registry.UnfurlPicture, []string{key, kind}, p)
		return ok && err == nil
	}
	setPicture = func(ctx context.Context, key, kind string, p cachedPicture, ttl time.Duration) {
		_ = redisStore.SetJSONWithTTL(ctx, registry.UnfurlPicture, []string{key, kind}, p, ttl)
	}
)

// CardPicture answers the thumbnail (KindThumb) or icon (KindIcon) of the
// card for rawURL, a page's link. It is only ever a picture this server read
// from that page's own card, never a picture address a client names, so it
// can't be used to fetch anything else. The card comes from Unfurl (its
// cache, or a fetch counted by budget), the picture from its own cache or a
// fetch counted by budget too. Its bytes are a PNG, JPEG, GIF, WebP, BMP, ICO
// or AVIF as they say themselves (never SVG or HTML, whatever the site
// claims). ErrNoPicture is a card without one that could be read, or one
// past what the workspace may keep today (reservePicture), which is neither
// fetched nor kept.
func CardPicture(ctx context.Context, rawURL, kind string, budget func() error) (Picture, error) {
	if kind != KindThumb && kind != KindIcon {
		return Picture{}, ErrBadKind
	}
	u, err := Canonical(rawURL)
	if err != nil {
		return Picture{}, err
	}
	key := cacheKey(u)
	var cached cachedPicture
	if getPicture(ctx, key, kind, &cached) {
		if cached.Failed || len(cached.Body) == 0 {
			return Picture{}, ErrNoPicture
		}
		return Picture{Body: cached.Body, ContentType: cached.Type}, nil
	}
	card, err := Unfurl(ctx, rawURL, budget)
	if err != nil {
		return Picture{}, err
	}
	src, max := card.ImageURL, int64(thumbMaxBytes)
	if kind == KindIcon {
		src, max = card.IconURL, cardIconMaxBytes
	}
	if !card.Fetched || src == "" {
		setPicture(ctx, key, kind, cachedPicture{Failed: true}, failureTTL)
		return Picture{}, ErrNoPicture
	}
	hour, ok := reservePicture(ctx, max)
	if !ok {
		return Picture{}, ErrNoPicture
	}
	// A reader who leaves mid-fetch cancels the request's context, and Redis
	// refuses a cancelled context's commands: the give-back and a fetched
	// picture's keeping ride a context that isn't cancelled, so what is
	// counted is what is kept.
	keep := context.WithoutCancel(ctx)
	var kept int64
	defer func() { settlePicture(keep, hour, max, kept) }()
	if err := budget(); err != nil {
		return Picture{}, err
	}
	p, err := fetchPicture(ctx, src, kind, max, pictureTimeout)
	if err != nil {
		var notStored *NotStoredError
		if errors.As(err, &notStored) || errors.Is(err, ErrInvalidURL) {
			setPicture(ctx, key, kind, cachedPicture{Failed: true}, failureTTL)
			return Picture{}, ErrNoPicture
		}
		return Picture{}, err
	}
	setPicture(keep, key, kind, cachedPicture{Type: p.ContentType, Body: p.Body}, registry.UnfurlPicture.TTL)
	kept = int64(len(p.Body))
	return p, nil
}
