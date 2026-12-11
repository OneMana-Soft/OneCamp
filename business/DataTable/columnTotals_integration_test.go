//go:build integration

package business

// Formulas that reach other rows (claude-sheets-03), end to end against
// Postgres 12 with every migration: a row's share of its column, totals of
// the rows meeting a condition, counts, the first date, a formula column's
// total, all answered by Row Query's summaries once a read (never once a
// row); lookups (a number, a formula's value, a select's label, a date, and
// a key no row has) answered by the same queries; a sort by a share; the
// preview; a total of a total refused; and a read for no member given no
// totals.
// Run: go test -tags=integration ./business/DataTable/ -run 'TestColumnTotals' -v

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	query "github.com/akashc777/OneCamp/business/QuerySpec"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestColumnTotals(t *testing.T) {
	env := integration.SetupEnv(t)
	// One connection, and a deadline: a read that held a connection while it
	// waited for another, or a total's read that asked for the totals again
	// (it did, without end, for 70 minutes: TestATotalsReadWorksOutNoTotals),
	// fails here in minutes instead of holding the run.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	postgresInit.DBConn.SqlDB.SetMaxOpenConns(1)
	owner := uuid.New()
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `
		INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'totals@example.test', 'totals', 'Totals', NOW(), NOW())`, owner); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	actor := Actor{UserID: owner, IsAdmin: true}
	table, err := CreateTable(ctx, TableInput{Name: "Deals", Visibility: "workspace"}, actor)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}
	field := func(name, typ string, cfg map[string]interface{}) *model.Field {
		t.Helper()
		f, err := CreateField(ctx, table.Id, FieldInput{Name: name, Type: typ, Config: cfg}, actor)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return f
	}
	formulaField := func(name, src string) *model.Field {
		return field(name, model.FieldFormula, map[string]interface{}{"formula": src})
	}
	price := field("Price", model.FieldNumber, nil)
	status := field("Status", model.FieldSelect, map[string]interface{}{"options": []map[string]interface{}{{"label": "Done"}, {"label": "Open"}}})
	due := field("Due", model.FieldDate, nil)
	won := field("Won", model.FieldCheckbox, nil)
	share := formulaField("Share", `{Price} / SUM(ALL({Price}))`)
	doneTotal := formulaField("Done total", `SUMIF(ALL({Status}), "Done", ALL({Price}))`)
	doneCount := formulaField("Done count", `COUNTIF(ALL({Status}), "Done")`)
	big := formulaField("Big", `COUNTIF(ALL({Price}), ">100")`)
	first := formulaField("First due", `MIN(ALL({Due}))`)
	rowsCount := formulaField("Rows", `COUNTALL(ALL({Status}))`)
	wonCount := formulaField("Won count", `COUNTIF(ALL({Won}), TRUE)`)
	double := formulaField("Double", `{Price} * 2`)
	doubleTotal := formulaField("Double total", `SUM(ALL({Double}))`)
	// A total of a formula's column under a condition: Row Query works the
	// Doubles out and adds up only the rows the condition keeps.
	openDouble := formulaField("Open double total", `SUMIF(ALL({Status}), "Open", ALL({Double}))`)
	// Lookups: the first Done row's Price shares the Done totals' query, as
	// the first Won row's Due shares the Won count's; a key in another case,
	// a number key and a key no row has ask one query each.
	lookPrice := formulaField("Done price", `LOOKUP("Done", ALL({Status}), ALL({Price}))`)
	lookDouble := formulaField("Done double", `LOOKUP("done", ALL({Status}), ALL({Double}))`)
	lookStatus := formulaField("Status at 300", `LOOKUP(300, ALL({Price}), ALL({Status}))`)
	lookDue := formulaField("Won due", `LOOKUP(TRUE, ALL({Won}), ALL({Due}))`)
	lookNone := formulaField("Lost price", `LOOKUP("Lost", ALL({Status}), ALL({Price}))`)
	if _, err := CreateField(ctx, table.Id, FieldInput{Name: "Bad key", Type: model.FieldFormula, Config: map[string]interface{}{"formula": `LOOKUP({Status}, ALL({Status}), ALL({Price}))`}}, actor); err == nil ||
		!strings.Contains(err.Error(), "link the rows") {
		t.Errorf("a key from the row's own cell: %v", err)
	}

	// A total of a column whose formula reads a total is refused, in words.
	if _, err := CreateField(ctx, table.Id, FieldInput{Name: "Nested", Type: model.FieldFormula, Config: map[string]interface{}{"formula": `SUM(ALL({Share}))`}}, actor); err == nil ||
		!strings.Contains(err.Error(), "reads a total itself") {
		t.Errorf("a total of a total: %v", err)
	}

	for _, r := range []struct {
		price  float64
		status string
		due    string
		won    bool
	}{{50, "Done", "2026-03-01", true}, {150, "Done", "2026-01-15", false}, {300, "Open", "2026-02-01", false}} {
		if _, err := CreateRow(ctx, table.Id, RowInput{Values: map[string]interface{}{
			price.Id.String(): r.price, status.Id.String(): r.status, due.Id.String(): r.due, won.Id.String(): r.won,
		}}, actor); err != nil {
			t.Fatalf("create row: %v", err)
		}
	}

	// Each total is asked once for the read: once for those with no
	// condition and once for each condition (Done, Open, >100, Won, and the
	// lookups' done, 300 and Lost), whatever the rows.
	queries := 0
	was := runTotals
	runTotals = func(ctx context.Context, who accessBusiness.Subject, spec query.Spec, page query.Page) (query.Result, error) {
		queries++
		res, err := was(ctx, who, spec, page)
		// Row Query read a first window's summaries only when it counted it
		// too, and a total asked for no count: every total was unread.
		if err == nil && len(spec.Summaries) > 0 && len(res.Summaries) == 0 {
			t.Errorf("a totals query (%d summaries) came back without them", len(spec.Summaries))
		}
		return res, err
	}
	defer func() { runTotals = was }()
	bundle, err := GetBundle(ctx, table.Id, actor)
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	if queries != 8 {
		t.Errorf("a read of %d rows asked %d totals queries, want 8", len(bundle.Rows), queries)
	}
	byPrice := map[float64]map[string]interface{}{}
	for _, r := range bundle.Rows {
		v := parseRowValues(r.Values)
		p, _ := v[price.Id.String()].(float64)
		byPrice[p] = v
	}
	row := byPrice[50]
	for f, want := range map[*model.Field]interface{}{
		share: 0.1, doneTotal: float64(200), doneCount: float64(2), big: float64(2),
		rowsCount: float64(3), wonCount: float64(1), doubleTotal: float64(1000), double: float64(100), openDouble: float64(600),
		lookPrice: float64(50), lookDouble: float64(100), lookStatus: "Open",
	} {
		if row[f.Id.String()] != want {
			t.Errorf("%s = %v, want %v", f.Name, row[f.Id.String()], want)
		}
	}
	if got, _ := row[first.Id.String()].(string); !strings.HasPrefix(got, "2026-01-15") {
		t.Errorf("First due = %v, want 2026-01-15", row[first.Id.String()])
	}
	if got, _ := byPrice[300][lookDue.Id.String()].(string); !strings.HasPrefix(got, "2026-03-01") {
		t.Errorf("Won due = %v, want the first Won row's 2026-03-01", byPrice[300][lookDue.Id.String()])
	}
	if cell, _ := row[lookNone.Id.String()].(map[string]interface{}); cell == nil || cell["error"] != `No row's {Status} is "Lost"` {
		t.Errorf("Lost price = %v, want an error saying no row has it", row[lookNone.Id.String()])
	}
	if byPrice[300][share.Id.String()] != 0.6 {
		t.Errorf("the 300 row's share = %v, want 0.6", byPrice[300][share.Id.String()])
	}

	// A sort by a share: Row Query works the shares out, each reading its
	// totals once for that read.
	w, err := QueryRows(ctx, table.Id, actor, query.Spec{Sorts: []query.Sort{{Field: "field:" + share.Id.String(), Desc: true}}}, query.Page{Size: 10}, false)
	if err != nil {
		t.Fatalf("sort by share: %v", err)
	}
	var order []float64
	for _, r := range w.Rows {
		p, _ := parseRowValues(r.Values)[price.Id.String()].(float64)
		order = append(order, p)
	}
	if len(order) != 3 || order[0] != 300 || order[2] != 50 {
		t.Errorf("sorted by share: %v, want 300, 150, 50", order)
	}

	// The preview shows a share being written.
	pv, err := PreviewFormula(ctx, table.Id, uuid.Nil, `ROUND({Price} / SUM(ALL({Price})) * 100)`, actor)
	if err != nil || pv.Error != "" || len(pv.Values) != 3 {
		t.Fatalf("preview: %+v %v", pv, err)
	}
	seen := map[float64]bool{}
	for _, v := range pv.Values {
		n, _ := v.(float64)
		seen[n] = true
	}
	if !seen[10] || !seen[30] || !seen[60] {
		t.Errorf("preview values %v, want 10, 30 and 60", pv.Values)
	}

	// A read for no member gets no totals: what a total counts depends on
	// who reads it.
	stored, err := model.ListRows(ctx, table.Id, 10, 0)
	if err != nil {
		t.Fatalf("rows: %v", err)
	}
	guest, err := readWithComputed(asGuest(ctx), table.Id, stored)
	if err != nil || len(guest) == 0 {
		t.Fatalf("guest read: %v", err)
	}
	cell, _ := parseRowValues(guest[0].Values)[share.Id.String()].(map[string]interface{})
	if why, _ := cell["error"].(string); !strings.Contains(why, "members") {
		t.Errorf("a guest's share = %v, want no total", parseRowValues(guest[0].Values)[share.Id.String()])
	}
	cell, _ = parseRowValues(guest[0].Values)[lookPrice.Id.String()].(map[string]interface{})
	if why, _ := cell["error"].(string); !strings.Contains(why, "members") {
		t.Errorf("a guest's lookup = %v, want none", parseRowValues(guest[0].Values)[lookPrice.Id.String()])
	}
}

// A grid reads a table in windows: the first works the totals out, and a
// later one (after a cursor, or at a place) reads those its reader's last
// read worked out (totalsKept.go), so a scroll doesn't add the whole table up
// again each window. A write's own answer works them out again, so the next
// window reads the write; another person, or totals a minute old, never.
func TestALaterWindowReadsTheTotalsItsReadersLastReadWorkedOut(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	postgresInit.DBConn.SqlDB.SetMaxOpenConns(1)
	owner, other := uuid.New(), uuid.New()
	for i, id := range []uuid.UUID{owner, other} {
		if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `
			INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, 'Window', NOW(), NOW())`, id, fmt.Sprintf("window%d@example.test", i), fmt.Sprintf("window%d", i)); err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	actor := Actor{UserID: owner, IsAdmin: true}
	table, err := CreateTable(ctx, TableInput{Name: "Windows", Visibility: "workspace"}, actor)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}
	field := func(name, typ string, cfg map[string]interface{}) *model.Field {
		t.Helper()
		f, err := CreateField(ctx, table.Id, FieldInput{Name: name, Type: typ, Config: cfg}, actor)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return f
	}
	price := field("Price", model.FieldNumber, nil)
	share := field("Share", model.FieldFormula, map[string]interface{}{"formula": `{Price} / SUM(ALL({Price}))`})
	field("Over 15", model.FieldFormula, map[string]interface{}{"formula": `COUNTIF(ALL({Price}), ">15")`})
	for _, p := range []float64{10, 20, 30, 40} {
		if _, err := CreateRow(ctx, table.Id, RowInput{Values: map[string]interface{}{price.Id.String(): p}}, actor); err != nil {
			t.Fatalf("create row: %v", err)
		}
	}

	queries := 0
	was := runTotals
	runTotals = func(ctx context.Context, who accessBusiness.Subject, spec query.Spec, page query.Page) (query.Result, error) {
		queries++
		return was(ctx, who, spec, page)
	}
	defer func() { runTotals = was }()
	byPrice := query.Spec{Sorts: []query.Sort{{Field: "field:" + price.Id.String()}}}
	window := func(name string, who Actor, page query.Page, asks int) map[float64]interface{} {
		t.Helper()
		before := queries
		w, err := QueryRows(ctx, table.Id, who, byPrice, page, page.After == "" && page.At == 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := queries - before; got != asks {
			t.Errorf("%s asked %d totals queries, want %d", name, got, asks)
		}
		shares := map[float64]interface{}{}
		for _, r := range w.Rows {
			v := parseRowValues(r.Values)
			p, _ := v[price.Id.String()].(float64)
			shares[p] = v[share.Id.String()]
		}
		return shares
	}
	want := func(name string, got map[float64]interface{}, shares map[float64]float64) {
		t.Helper()
		for p, s := range shares {
			if got[p] != s {
				t.Errorf("%s: the %v row's share = %v, want %v", name, p, got[p], s)
			}
		}
	}

	// The first window: once with no condition, once for ">15".
	first := window("the first window", actor, query.Page{Size: 2}, 2)
	want("the first window", first, map[float64]float64{10: 0.1, 20: 0.2})
	w, err := QueryRows(ctx, table.Id, actor, byPrice, query.Page{Size: 2}, false)
	if err != nil || w.Next == "" {
		t.Fatalf("a first window's cursor: %v", err)
	}
	queries = 0
	want("after the cursor", window("a window after the cursor", actor, query.Page{Size: 2, After: w.Next}, 0), map[float64]float64{30: 0.3, 40: 0.4})
	want("at a place", window("a window at a place", actor, query.Page{Size: 2, At: 2}, 0), map[float64]float64{30: 0.3, 40: 0.4})

	// A write's answer works them out again, and the next window reads them.
	stored, err := model.ListRows(ctx, table.Id, 10, 0)
	if err != nil {
		t.Fatalf("rows: %v", err)
	}
	var forty uuid.UUID
	for _, r := range stored {
		if p, _ := parseRowValues(r.Values)[price.Id.String()].(float64); p == 40 {
			forty = r.Id
		}
	}
	before := queries
	if _, err := PatchRow(ctx, table.Id, forty, map[string]interface{}{price.Id.String(): 140}, actor); err != nil {
		t.Fatalf("patch: %v", err)
	}
	if queries == before {
		t.Errorf("a write's answer read the totals kept from before it")
	}
	want("after a write", window("a window after a write", actor, query.Page{Size: 2, At: 2}, 0), map[float64]float64{30: 0.15, 140: 0.7})

	// Another person's later window works out their own.
	want("another person's", window("another person's later window", Actor{UserID: other}, query.Page{Size: 2, At: 2}, 2), map[float64]float64{30: 0.15, 140: 0.7})

	// Totals a minute old are worked out again.
	keptNow = func() time.Time { return time.Now().Add(totalsKeptFor) }
	defer func() { keptNow = time.Now }()
	window("a later window a minute on", actor, query.Page{Size: 2, At: 2}, 2)
}
