package Calendar

// The move (store audit D3): an event's docs, boards and tasks were rows of
// calendar_event_files, a second link system beside EntityLink; they are
// links on the event's CalEvent node now (store.go putFiles). An install
// moves its live rows once, as a server starts (cmd/server main.go): a page
// of rows at a time, each a link on its event's node, keyed (event, kind,
// ref). A link already there is kept as it is, a row taken off stays behind,
// and nothing is announced or told to anyone: the events' files are what they
// were. The table stays, for the old migrations an upgrade runs.

import (
	"context"
	"fmt"

	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	repairBusiness "github.com/akashc777/OneCamp/business/Repair"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
)

// EventFilesMoved is what one move did.
type EventFilesMoved struct {
	Read  int // live rows read
	Moved int // links put on that weren't there
}

func (r EventFilesMoved) String() string {
	return fmt.Sprintf("%d live event file rows read, %d moved onto their events' nodes as links", r.Read, r.Moved)
}

// eventFilesMovePage is the rows one page of the move reads and writes. A
// seam for tests (SetEventFilesMovePageForTest), so a few rows cross pages.
var eventFilesMovePage = 100

// EventFilesMove moves an install's event files once (MoveEventFiles).
var EventFilesMove = repairBusiness.Once[EventFilesMoved]{
	Key: "calendar_event_files_moved_v1", Name: "calendar.event-files-move", Tries: 12, Repair: MoveEventFiles,
}

// liveFilesAfter is the move's read of a page. A seam for tests.
var liveFilesAfter = models.LiveFilesAfter

// MoveEventFiles puts every live calendar_event_files row on its event's node
// as a link, at the time it was put on: pages of eventFilesMovePage rows in
// (event, kind, ref) order, one read and one upsert a page. Idempotent: a
// second run puts nothing new on.
func MoveEventFiles(ctx context.Context) (rep EventFilesMoved, err error) {
	var after *models.EventFile
	for {
		rows, err := liveFilesAfter(ctx, after, eventFilesMovePage)
		if err != nil || len(rows) == 0 {
			return rep, err
		}
		rep.Read += len(rows)
		links := make([]entityLinkBusiness.Link, 0, len(rows))
		for _, f := range rows {
			links = append(links, entityLinkBusiness.Link{Source: f.EventID.String(), Kind: f.Kind, ID: f.Ref.String(), At: f.AddedAt})
		}
		moved, err := entityLinkBusiness.PutLinks(ctx, entityLinkBusiness.SourceEvent, links, false)
		if err != nil {
			return rep, err
		}
		rep.Moved += len(moved)
		if len(rows) < eventFilesMovePage {
			return rep, nil
		}
		after = &rows[len(rows)-1]
	}
}
