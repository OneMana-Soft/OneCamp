package business

import (
	"reflect"
	"testing"

	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
)

// A page cut for a narrower reader is counted from the hits it holds alone:
// each kind's count and the total are its own hits', and it says there is no
// page after it, so nothing in it tells the reader how much it can't see.
func TestACountedPageCountsOnlyTheHitsItHolds(t *testing.T) {
	hit := func(kind string) *openSearchStruct.GlobalSearchOpenSearchResp {
		return &openSearchStruct.GlobalSearchOpenSearchResp{Type: kind}
	}
	hits := []*openSearchStruct.GlobalSearchOpenSearchResp{
		hit(openSearchStruct.POST_TYPE), hit(openSearchStruct.COMMENT_TYPE), hit(openSearchStruct.CHANNEL_TYPE),
		hit(openSearchStruct.TASK_TYPE),
	}
	got := CountedPage(hits)
	want := map[string]int{KindMessage: 2, KindChannel: 1, KindTask: 1}
	if !reflect.DeepEqual(got.Totals, want) || got.Total != len(hits) || got.HasMore || got.Next != "" || len(got.Page) != len(hits) {
		t.Errorf("a page of a post, a comment, a channel and a task: totals %v, total %d, more %v, next %q, %d hits; want %v, %d, no more, no next",
			got.Totals, got.Total, got.HasMore, got.Next, len(got.Page), want, len(hits))
	}

	if empty := CountedPage(nil); len(empty.Totals) != 0 || empty.Total != 0 || empty.HasMore || empty.Next != "" || len(empty.Page) != 0 {
		t.Errorf("a page with no hits: %+v, want no counts and no more", empty)
	}
}
