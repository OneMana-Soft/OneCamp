package businness

import (
	"errors"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// What only a doc's editors may have (its versions, viewers and insights, a
// restore) is refused in words to someone who can open the doc, and to
// someone who can't it is the doc that isn't there: a 403 there would tell
// them the doc exists (ERRCODES-2, CODE-REVIEWER-905 item 1).
func TestOnlyADocsEditorsHaveItsHistoryAndTheRestAreAnsweredByWhatTheyCanOpen(t *testing.T) {
	yes := true
	owner := &dgraphStruct.DgraphUser{Uid: "0x1", Uuid: "owner-uuid"}
	me := "0x2"
	for _, c := range []struct {
		name string
		doc  *dgraphStruct.DgraphDoc
		want error
	}{
		{"a private doc never shared with them", &dgraphStruct.DgraphDoc{IsPrivate: &yes, CreatedBy: owner}, ErrNotFound},
		{"a private doc shared with them to read", &dgraphStruct.DgraphDoc{IsPrivate: &yes, CreatedBy: owner, HasReadAccess: 1}, ErrNotAnEditor},
		{"a private doc shared with them to comment", &dgraphStruct.DgraphDoc{IsPrivate: &yes, CreatedBy: owner, HasCommentAccess: 1}, ErrNotAnEditor},
		{"a private doc shared with them to edit", &dgraphStruct.DgraphDoc{IsPrivate: &yes, CreatedBy: owner, HasEditAccess: 1}, nil},
		{"their own private doc", &dgraphStruct.DgraphDoc{IsPrivate: &yes, CreatedBy: &dgraphStruct.DgraphUser{Uid: me}}, nil},
	} {
		got := editorsOnly(c.doc, me)
		if got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		var refusal *helpers.Refusal
		if c.want == ErrNotAnEditor && (!errors.As(got, &refusal) || refusal.Status != 403 || refusal.Code != "doc_editors_only") {
			t.Errorf("%s: %v, want the 403 refusal doc_editors_only", c.name, got)
		}
		if c.want == ErrNotFound && !errors.Is(got, helpers.ErrNotFound) {
			t.Errorf("%s: %v, want the doc that isn't there (helpers.ErrNotFound)", c.name, got)
		}
	}
}
