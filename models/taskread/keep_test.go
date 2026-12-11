package taskread

import (
	"context"
	"testing"

	"github.com/akashc777/OneCamp/models/taskread/generation"
)

// A reading request works an answer out once however often it asks; a write,
// or a ctx Install gave no place, asks afresh each time (writes read fresh).
func TestKeepAnswersOncePerReadingRequestOnly(t *testing.T) {
	for _, c := range []struct {
		name string
		ctx  context.Context
		want int
	}{
		{"a reading request", generation.Cacheable(Install(context.Background())), 1},
		{"a write", Install(context.Background()), 3},
		{"no place", generation.Cacheable(context.Background()), 3},
	} {
		fills := 0
		for i := 0; i < 3; i++ {
			got, err := Keep(c.ctx, "rows:ana", func() ([]int, error) { fills++; return []int{fills}, nil })
			if err != nil || len(got) != 1 {
				t.Fatalf("%s: %v %v", c.name, got, err)
			}
		}
		if fills != c.want {
			t.Errorf("%s: filled %d times, want %d", c.name, fills, c.want)
		}
	}
	// Another key in the same request is its own answer.
	ctx := generation.Cacheable(Install(context.Background()))
	a, _ := Keep(ctx, "rows:ana", func() (string, error) { return "ana's", nil })
	b, _ := Keep(ctx, "rows:ben", func() (string, error) { return "ben's", nil })
	if a != "ana's" || b != "ben's" {
		t.Errorf("two keys in one request: %q %q", a, b)
	}
}

// A kept answer is filled again once this process has committed a change to
// the rows since its fill (generation.Bump): a request never decides by rows
// older than a change it, or anyone in this process, made.
func TestKeepRefillsAfterAChangeInTheRequest(t *testing.T) {
	ctx := generation.Cacheable(Install(context.Background()))
	fills := 0
	ask := func() int {
		got, err := Keep(ctx, "rows:ana", func() (int, error) { fills++; return fills, nil })
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if a, b := ask(), ask(); a != 1 || b != 1 {
		t.Fatalf("before a change: %d %d, want the first fill both times", a, b)
	}
	generation.Bump(context.Background(), "keep_test")
	if a, b := ask(), ask(); a != 2 || b != 2 || fills != 2 {
		t.Errorf("after a change: %d %d (%d fills), want one fill again, then kept", a, b, fills)
	}
}

// A key asked for as another type is an error, never a zero answer: callers
// fail closed.
func TestKeepAnswersAnotherTypeWithAnError(t *testing.T) {
	ctx := generation.Cacheable(Install(context.Background()))
	if _, err := Keep(ctx, "rows:ana", func() ([]int, error) { return []int{1}, nil }); err != nil {
		t.Fatal(err)
	}
	if got, err := Keep(ctx, "rows:ana", func() (string, error) { return "never asked", nil }); err == nil {
		t.Errorf("asked as a string, a kept []int answered %q with no error", got)
	}
	var none error
	if got, err := Keep(ctx, "nil", func() (error, error) { return none, nil }); err != nil || got != nil {
		t.Errorf("a nil answer kept: %v %v", got, err)
	}
	if got, err := Keep(ctx, "nil", func() (error, error) { return none, nil }); err != nil || got != nil {
		t.Errorf("a nil answer asked again: %v %v", got, err)
	}
}
