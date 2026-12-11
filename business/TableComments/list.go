package business

// One list of a table's comments (gsheets-collab-02): its threads on its live
// rows and their cells, newest first, a page at a time, each naming its row,
// its cell, its first words, who wrote them and how many comments it holds,
// for the table's Comments panel. Whoever may open the table reads it, as a
// row is decided by its table (business/DataTable rowAccess.go); anyone else
// is told there's nothing there. A page is one read of the threads
// (models/postgres/Thread TableThreadsPage), one of the rows' names and one
// of the writers', however long.

import (
	"context"
	"errors"
	"strings"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	threadBusiness "github.com/akashc777/OneCamp/business/Thread"
	"github.com/akashc777/OneCamp/helpers"
	threadModels "github.com/akashc777/OneCamp/models/postgres/Thread"
	"github.com/google/uuid"
)

// ErrBadList is a list asked for by a status or a cursor that isn't one.
var ErrBadList = errors.New("table comments: that isn't a list there is")

// ListQuery is what a list is asked for: open or resolved threads ("" for
// both), after a page's Next, and how many.
type ListQuery struct {
	Status string
	Before string
	Limit  int
}

// Listed is one thread in a table's list.
type Listed struct {
	ThreadID   string    `json:"thread_id"`
	RowID      string    `json:"row_id"`
	Row        string    `json:"row"`
	Field      string    `json:"field,omitempty"`
	Status     string    `json:"status"`
	TaskUUID   string    `json:"task_uuid,omitempty"`
	Text       string    `json:"text"`
	Author     string    `json:"author_uuid"`
	AuthorName string    `json:"author_name"`
	Comments   int       `json:"comments"`
	At         time.Time `json:"at"`
}

// Page is a page of the list, and where the next starts ("" at the end).
type Page struct {
	Items []Listed `json:"items"`
	Next  string   `json:"next,omitempty"`
}

// How many threads a page holds: ListDefault unless asked, never more than
// ListMost (the controller reads the size with helpers.SizeParam).
const (
	ListDefault = 50
	ListMost    = 100
)

// Seams for tests: the table's rule and where a page is read.
var (
	listDecide = func(ctx context.Context, who accessBusiness.Subject, res accessBusiness.Resource) (accessBusiness.Decision, error) {
		return accessBusiness.Rules.Resolve(ctx, who, res)
	}
	listPage = threadModels.TableThreadsPage
)

// ListTable is a page of a table's comments for who.
func ListTable(ctx context.Context, who accessBusiness.Subject, tableID string, q ListQuery) (Page, error) {
	if !canonical(tableID) {
		return Page{}, threadBusiness.ErrNotFound
	}
	statuses, ok := map[string][]string{"": {"open", "resolved"}, "open": {"open"}, "resolved": {"resolved"}}[q.Status]
	if !ok {
		return Page{}, ErrBadList
	}
	before, beforeID, err := helpers.ParseTimeCursor(q.Before)
	if err != nil {
		return Page{}, ErrBadList
	}
	limit := q.Limit
	if limit <= 0 {
		limit = ListDefault
	}
	limit = min(limit, ListMost)
	d, err := listDecide(ctx, who, accessBusiness.Resource{Kind: tableAccess.KindTable, UUID: tableID})
	switch {
	case errors.Is(err, accessBusiness.ErrNotFound):
		return Page{}, threadBusiness.ErrNotFound
	case err != nil:
		return Page{}, err
	case d.Deleted || d.Level < accessBusiness.LevelView:
		return Page{}, threadBusiness.ErrNotFound
	}
	got, err := listPage(ctx, uuid.MustParse(tableID), statuses, before, beforeID, limit+1)
	if err != nil {
		return Page{}, err
	}
	page := Page{Items: []Listed{}}
	if len(got) > limit {
		got = got[:limit]
		last := got[limit-1]
		page.Next = helpers.TimeCursor(last.CreatedAt, last.ID)
	}
	if len(got) == 0 {
		return page, nil
	}
	rows := make([]uuid.UUID, 0, len(got))
	var writers []string
	seenRow, seenWriter := map[uuid.UUID]bool{}, map[string]bool{}
	for _, t := range got {
		if !seenRow[t.Row] {
			seenRow[t.Row] = true
			rows = append(rows, t.Row)
		}
		if w := t.Author.String(); !seenWriter[w] {
			seenWriter[w] = true
			writers = append(writers, w)
		}
	}
	titles, err := notifyTitles(ctx, rows)
	if err != nil {
		return Page{}, err
	}
	names, err := notifyPeople(ctx, writers)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/TableComments ListTable: the writers couldn't be named: %+v", err)
	}
	for _, t := range got {
		rt, ok := titles[t.Row]
		if !ok || rt.Deleted {
			continue // gone since the threads were read
		}
		item := Listed{
			ThreadID: t.ID.String(), RowID: t.Row.String(), Row: rt.Title, Field: t.Field, Status: t.Status, TaskUUID: t.TaskUUID,
			Text:   helpers.TruncateRunes(strings.TrimSpace(helpers.HTMLToPlainText(t.Body)), 200),
			Author: t.Author.String(), Comments: t.Comments, At: t.CreatedAt,
		}
		if u := names[item.Author]; u != nil {
			item.AuthorName = u.DisplayName()
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}
