package businness

// The move of docs' body mentions into the graph (store audit D1): before,
// Postgres kept who each doc's body mentions (resource_mentions) and which
// docs' mentions had been kept (resource_mention_syncs). Now the doc's Mention
// node does (domain/Doc bodyMentions.go). Once per install, at start, the move
// gives each doc Postgres kept mentions for a Mention node naming those
// people, or nobody, as the record that they were kept, so the doc's next
// save tells only whom it adds. A doc that already has a node keeps it. It
// reads the tables and writes nothing to them; a later migration drops them.

import (
	"context"
	"fmt"

	repairBusiness "github.com/akashc777/OneCamp/business/Repair"
	domain "github.com/akashc777/OneCamp/domain/Doc"
)

// mentionMovePage is how many docs one step of the move reads and writes:
// one Postgres read and one graph upsert per page.
const mentionMovePage = 50

// MentionMoveReport is what the move did.
type MentionMoveReport struct {
	Docs int // docs Postgres kept mentions for
	Made int // Mention nodes the move made (the rest had one)
}

// String is the report in words.
func (r MentionMoveReport) String() string {
	return fmt.Sprintf("%d docs read, %d Mention nodes made", r.Docs, r.Made)
}

// MentionMove is the move, run once per install as a server starts
// (cmd/server).
var MentionMove = repairBusiness.Once[MentionMoveReport]{
	Key:    "docs_body_mentions_moved_to_graph",
	Name:   "docs.body-mentions-move",
	Tries:  8,
	Repair: moveBodyMentions,
}

// Seams for tests: the move's reads and writes. A save before the move has
// run reads its own doc's rows (docMentions.go readOldMentions), so nothing
// waits on the move's record.
var (
	oldDocMentionsAfter = domain.OldDocMentionsAfter
	moveDocMentions     = domain.MoveDocMentions
)

// moveBodyMentions moves a page of docs at a time, in uuid order. It is
// idempotent: a doc with a node is passed over, so a run that stopped part way
// starts again from the first page and makes only what is missing.
func moveBodyMentions(ctx context.Context) (rep MentionMoveReport, err error) {
	after := ""
	for {
		page, err := oldDocMentionsAfter(ctx, after, mentionMovePage)
		if err != nil {
			return rep, err
		}
		if len(page) == 0 {
			return rep, nil
		}
		made, err := moveDocMentions(ctx, page)
		rep.Made += made
		if err != nil {
			return rep, err
		}
		rep.Docs += len(page)
		after = page[len(page)-1].Doc
	}
}
