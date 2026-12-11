package business

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	threadBusiness "github.com/akashc777/OneCamp/business/Thread"
	threadModels "github.com/akashc777/OneCamp/models/postgres/Thread"
	"github.com/google/uuid"
)

type pageAsk struct {
	statuses []string
	before   time.Time
	beforeID uuid.UUID
	limit    int
}

// One list of a table's comments (gsheets-collab-02): its threads on its live
// rows and their cells, newest first, a page at a time, each naming its row,
// its cell, its first words, who wrote them and how many comments it holds.
// Whoever may open the table reads it (a row is decided by its table); anyone
// else is told there's nothing there. A page is one read of the threads and
// one of the rows' names, however long.
//
// The stranger is answered as the Access Resolver answers a member who can't
// open a private table (business/DataTable day0.go tableDecision, through
// Rules.Resolve): a decision of none, with no error. ErrNotFound is only for
// a table that isn't there.
func TestATablesCommentsAreOneList(t *testing.T) {
	w := &notifyWorld{}
	w.install(t)
	reads := countReads(t)
	oldD, oldP := listDecide, listPage
	t.Cleanup(func() { listDecide, listPage = oldD, oldP })
	binned, missing := uuid.New(), uuid.New()
	decided := 0
	listDecide = func(_ context.Context, who accessBusiness.Subject, res accessBusiness.Resource) (accessBusiness.Decision, error) {
		decided++
		if res.Kind != tableAccess.KindTable {
			t.Errorf("the list decided a %s", res.Kind)
		}
		switch {
		case res.UUID == missing.String():
			return accessBusiness.Decision{}, accessBusiness.ErrNotFound
		case res.UUID == binned.String(): // as the resolver answers a table in the trash: none now, view before
			return accessBusiness.Decision{Deleted: true, Level: accessBusiness.LevelNone, Was: accessBusiness.LevelView, Unlocked: accessBusiness.LevelNone}, nil
		case res.UUID != table.String():
			t.Errorf("the list decided table %s", res.UUID)
		case who.UserUUID == bo:
			return accessBusiness.Decision{Level: accessBusiness.LevelView, Was: accessBusiness.LevelView, Unlocked: accessBusiness.LevelView}, nil
		}
		return accessBusiness.Decision{Level: accessBusiness.LevelNone, Was: accessBusiness.LevelNone, Unlocked: accessBusiness.LevelNone}, nil
	}
	at := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	var asked []pageAsk
	listPage = func(_ context.Context, tb uuid.UUID, statuses []string, before time.Time, beforeID uuid.UUID, limit int) ([]threadModels.TableThread, error) {
		if tb != table {
			t.Errorf("read the threads of table %s", tb)
		}
		asked = append(asked, pageAsk{statuses, before, beforeID, limit})
		var out []threadModels.TableThread
		for i, id := range ids {
			out = append(out, threadModels.TableThread{ID: id, Row: uuid.MustParse(row), Field: []string{"status", "", "amount"}[i],
				Status: "open", Body: "<p>Signed <b>today</b></p>", Author: uuid.MustParse(maya), Comments: 3 - i, CreatedAt: at.Add(-time.Duration(i) * time.Hour)})
		}
		return out, nil
	}
	ctx := context.Background()
	page, err := ListTable(ctx, accessBusiness.Subject{UserUUID: bo}, table.String(), ListQuery{Status: "open", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || strings.Join(asked[0].statuses, ",") != "open" || asked[0].limit != 3 || !asked[0].before.IsZero() {
		t.Fatalf("the page was read as %+v; want once, open threads, one more than asked", asked)
	}
	if len(page.Items) != 2 || page.Next == "" {
		t.Fatalf("a page of 2 with more after: %d items, next %q", len(page.Items), page.Next)
	}
	first := page.Items[0]
	if first.ThreadID != ids[0].String() || first.RowID != row || first.Row != "Acme" || first.Field != "status" || first.Text != "Signed today" ||
		first.Author != maya || first.AuthorName != "Maya" || first.Comments != 3 || first.Status != "open" || !first.At.Equal(at) {
		t.Errorf("the first item reads %+v", first)
	}
	if page.Items[1].Field != "" {
		t.Errorf("a thread on the whole row names cell %q", page.Items[1].Field)
	}
	if reads.titles != 1 {
		t.Errorf("the page named its rows in %d reads", reads.titles)
	}
	// The next page starts after the last item.
	asked = nil
	if _, err := ListTable(ctx, accessBusiness.Subject{UserUUID: bo}, table.String(), ListQuery{Status: "open", Limit: 2, Before: page.Next}); err != nil ||
		len(asked) != 1 || !asked[0].before.Equal(page.Items[1].At) || asked[0].beforeID != ids[1] {
		t.Errorf("the next page was read as %+v, %v", asked, err)
	}
	// Both kinds by default; at most 100 a page, 50 unless asked.
	for _, c := range []struct {
		q     ListQuery
		want  string
		limit int
	}{{ListQuery{}, "open,resolved", 51}, {ListQuery{Status: "resolved", Limit: 1000}, "resolved", 101}} {
		asked = nil
		if _, err := ListTable(ctx, accessBusiness.Subject{UserUUID: bo}, table.String(), c.q); err != nil || len(asked) != 1 ||
			strings.Join(asked[0].statuses, ",") != c.want || asked[0].limit != c.limit {
			t.Errorf("%+v read as %+v, %v", c.q, asked, err)
		}
	}
	asked, decided = nil, 0
	if _, err := ListTable(ctx, accessBusiness.Subject{UserUUID: bo}, table.String(), ListQuery{Status: "maybe"}); !errors.Is(err, ErrBadList) || len(asked) != 0 {
		t.Errorf("a status that isn't one: %v, read %d", err, len(asked))
	}
	if _, err := ListTable(ctx, accessBusiness.Subject{UserUUID: bo}, table.String(), ListQuery{Before: "not-a-cursor"}); !errors.Is(err, ErrBadList) || len(asked) != 0 {
		t.Errorf("a cursor that isn't one: %v, read %d", err, len(asked))
	}
	// A member who can't open the private table (none, no error), the table
	// in the trash, and a table that isn't there: each "isn't there", and no
	// page is read.
	for _, c := range []struct {
		who, table, why string
	}{
		{sam, table.String(), "a member who can't open the private table"},
		{bo, binned.String(), "a table in the trash"},
		{bo, missing.String(), "a table that isn't there"},
	} {
		asked, decided = nil, 0
		page, err := ListTable(ctx, accessBusiness.Subject{UserUUID: c.who}, c.table, ListQuery{})
		if !errors.Is(err, threadBusiness.ErrNotFound) || len(asked) != 0 || len(page.Items) != 0 || decided != 1 {
			t.Errorf("%s: %v, %d items, read %d, decided %d; want it isn't there, nothing read", c.why, err, len(page.Items), len(asked), decided)
		}
	}
	decided = 0
	if _, err := ListTable(ctx, accessBusiness.Subject{UserUUID: bo}, "88888888-8888-4888-8888-88888888888A", ListQuery{}); !errors.Is(err, threadBusiness.ErrNotFound) || decided != 0 {
		t.Errorf("an id the server wouldn't write: %v, decided %d", err, decided)
	}
}
