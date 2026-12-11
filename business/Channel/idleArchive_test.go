package business

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// What the idle read found is archived unless it is kept by id, is #general
// by name, or is archived already.
func TestOnlyUnkeptLiveChannelsAreArchivedForBeingQuiet(t *testing.T) {
	gone := time.Now()
	kept := map[string]bool{"c-kept": true}
	cases := []struct {
		name string
		ch   *dgraphStruct.DgraphChannel
		want bool
	}{
		{"a quiet channel", &dgraphStruct.DgraphChannel{Uuid: "c1", Name: "launch"}, true},
		{"one kept by an admin or as a default", &dgraphStruct.DgraphChannel{Uuid: "c-kept", Name: "help"}, false},
		{"#general by name", &dgraphStruct.DgraphChannel{Uuid: "c2", Name: "General"}, false},
		{"one archived already", &dgraphStruct.DgraphChannel{Uuid: "c3", Name: "old", DeletedAt: &gone}, false},
		{"no uuid", &dgraphStruct.DgraphChannel{Name: "x"}, false},
		{"nothing", nil, false},
	}
	for _, c := range cases {
		if got := idleArchivable(c.ch, kept); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A preview counts what the pass would archive, at most a pass's hundred
// (More when there are more), and names only the public ones, at most twenty,
// in name order: a private channel, or one whose privacy didn't load, is
// counted and never named.
func TestAPreviewCountsWhatThePassWouldArchiveAndNamesOnlyPublicOnes(t *testing.T) {
	public, private := false, true
	idle := []*dgraphStruct.DgraphChannel{
		{Uuid: "c-kept", Name: "kept", IsPrivate: &public},
		{Uuid: "c-general", Name: "general", IsPrivate: &public},
		{Uuid: "c-secret", Name: "secret", IsPrivate: &private},
		{Uuid: "c-unknown", Name: "unknown"},
		{Uuid: "c-beta", Name: "beta", IsPrivate: &public},
		{Uuid: "c-alpha", Name: "alpha", IsPrivate: &public},
	}
	got := idlePreviewOf(90, idle, map[string]bool{"c-kept": true})
	if got.Days != 90 || got.Count != 4 || got.More || strings.Join(got.Named, ",") != "alpha,beta" {
		t.Errorf("the preview: %+v, want 90 days, 4 counted, alpha and beta named", got)
	}

	many := func(n int) []*dgraphStruct.DgraphChannel {
		var out []*dgraphStruct.DgraphChannel
		for i := n; i > 0; i-- {
			out = append(out, &dgraphStruct.DgraphChannel{Uuid: fmt.Sprintf("c%03d", i), Name: fmt.Sprintf("ch-%03d", i), IsPrivate: &public})
		}
		return out
	}
	if got := idlePreviewOf(30, many(idleArchiveBatch), nil); got.Count != idleArchiveBatch || got.More {
		t.Errorf("a pass's worth: %d counted, more %v; want %d and no more", got.Count, got.More, idleArchiveBatch)
	}
	got = idlePreviewOf(30, many(idleArchiveBatch+1), nil)
	if got.Count != idleArchiveBatch || !got.More || len(got.Named) != MaxIdlePreviewNamed || !sort.StringsAreSorted(got.Named) {
		t.Errorf("past a pass's worth: %d counted, more %v, %d named (sorted %v)", got.Count, got.More, len(got.Named), sort.StringsAreSorted(got.Named))
	}
	if empty := idlePreviewOf(30, nil, nil); empty.Count != 0 || empty.Named == nil {
		t.Errorf("nothing idle: %+v, want 0 and an empty list", empty)
	}
}
