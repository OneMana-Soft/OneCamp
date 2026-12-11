package business

// What card pictures may keep in Redis is bounded (chat P4). The workspace's
// Redis also holds everyone's sessions, and the compose files run it with no
// memory limit, so a picture is kept only when it is small (a thumbnail up to
// thumbMaxBytes, an icon up to cardIconMaxBytes), and all the pictures the
// workspace keeps in any 24 hours together only up to PictureBytesPerDay.
// Past that a card shows no picture, and nothing is fetched for it, until
// the oldest have aged out: the card itself is served as ever, and its
// reader sees no error.

import (
	"context"
	"strconv"
	"time"

	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
)

// PictureBytesPerDay bounds the bytes of the card pictures one workspace
// keeps in any 24 hours.
const PictureBytesPerDay = 100 << 20

// keptHours is how many hourly counts a day's total sums: the hour being
// counted and the 24 before it. A picture is kept a day, so every picture
// still kept was counted in one of them.
const keptHours = 25

// Seams for tests: the clock, and the hourly counts (registry.UnfurlKeptBytes).
var (
	keptNow = time.Now
	addKept = func(ctx context.Context, hour, n int64) error {
		_, err := redisStore.IncrByWithTTL(ctx, registry.UnfurlKeptBytes, []string{strconv.FormatInt(hour, 10)}, n)
		return err
	}
	keptIn = func(ctx context.Context, hours []int64) (int64, error) {
		keys := make([]redisStore.CounterKey, len(hours))
		for i, h := range hours {
			keys[i] = redisStore.CounterKey{Spec: registry.UnfurlKeptBytes, Args: []string{strconv.FormatInt(h, 10)}}
		}
		vals, _, err := redisStore.GetInt64Many(ctx, keys)
		var total int64
		for _, v := range vals {
			total += v
		}
		return total, err
	}
)

// reservePicture holds n bytes of the workspace's day of kept pictures for a
// picture about to be read, and answers the hour they were counted in; false,
// holding nothing, when they would pass PictureBytesPerDay or the count can't
// be read. The count rises before it is read, so two readers at once can't
// both take the day's last bytes.
func reservePicture(ctx context.Context, n int64) (int64, bool) {
	hour := keptNow().Unix() / 3600
	if err := addKept(ctx, hour, n); err != nil {
		return hour, false
	}
	hours := make([]int64, keptHours)
	for i := range hours {
		hours[i] = hour - int64(i)
	}
	total, err := keptIn(ctx, hours)
	if err != nil || total > PictureBytesPerDay {
		// Given back even when the request was cancelled meanwhile.
		_ = addKept(context.WithoutCancel(ctx), hour, -n)
		return hour, false
	}
	return hour, true
}

// settlePicture gives back what a reserved picture didn't keep: the
// difference when it was smaller, all of it when nothing was kept.
func settlePicture(ctx context.Context, hour, reserved, kept int64) {
	if back := reserved - kept; back > 0 {
		_ = addKept(ctx, hour, -back)
	}
}
