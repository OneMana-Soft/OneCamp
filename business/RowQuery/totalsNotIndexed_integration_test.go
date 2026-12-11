//go:build integration

package business_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	dataTable "github.com/akashc777/OneCamp/business/DataTable"
	query "github.com/akashc777/OneCamp/business/QuerySpec"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// A table whose rows came in before its cell index has them (a fill, an
// import, a server from before the index) is answered by Row Query's
// worked-out path until its sweep indexes it. There a total of a formula's
// column under a condition, SUMIF(ALL({Stage}), "Won", ALL({Amount})), and the
// summary bar of a view that keeps the same rows add up the same plain
// column the index would. (A measurement read 0 for both on a table it took
// for one not yet indexed: it was whole, its rows written past the index;
// see below.)
func TestATotalAndTheSummaryBarAddUpAPlainColumnOnATableNotYetIndexed(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	integration.StatementsGetAMinute(t)
	integration.SetupDgraph(t)
	me := uuid.New()
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'not-indexed@example.test', 'notindexed', 'Not Indexed', NOW(), NOW())`, me); err != nil {
		t.Fatal(err)
	}
	owner := dataTable.Actor{UserID: me}
	tb, err := dataTable.CreateTable(ctx, dataTable.TableInput{Name: "Lines", Visibility: "workspace"}, owner)
	if err != nil {
		t.Fatal(err)
	}
	add := func(name, typ string, cfg map[string]interface{}) *model.Field {
		t.Helper()
		f, err := dataTable.CreateField(ctx, tb.Id, dataTable.FieldInput{Name: name, Type: typ, Config: cfg}, owner)
		if err != nil {
			t.Fatalf("field %s: %v", name, err)
		}
		return f
	}
	amount := add("Amount", model.FieldNumber, nil)
	stages := []string{"Lead", "Won", "Lost"}
	opts := []interface{}{}
	for _, s := range stages {
		opts = append(opts, map[string]interface{}{"label": s})
	}
	stage := add("Stage", model.FieldSelect, map[string]interface{}{"options": opts})
	add("Double", model.FieldFormula, map[string]interface{}{"formula": "{Amount} * 2"})
	wonAmount := add("Won amount", model.FieldFormula, map[string]interface{}{"formula": `SUMIF(ALL({Stage}), "Won", ALL({Amount}))`})
	doubleTotal := add("Double total", model.FieldFormula, map[string]interface{}{"formula": "SUM(ALL({Double}))"})

	// 30 rows, as a fill writes them (an option by its label), and no index:
	// the Won rows' amounts add up to 1,550, the doubles to 9,300.
	ids := make([]uuid.UUID, 30)
	for i := range ids {
		ids[i] = uuid.New()
	}
	fill(ctx, t, tb.Id, me, ids, func(i int) map[string]interface{} {
		return map[string]interface{}{amount.Id.String(): float64((i + 1) * 10), stage.Id.String(): stages[i%len(stages)]}
	})
	// CreateTable indexes a new table at once (indexSoon): this one was whole
	// while it was empty, and fill writes past the index. A table whose index
	// is whole is read from its entries, and these rows have none: the sum of
	// what no entry holds is 0. That is what CS03-6's 10,000-row table was,
	// not a table still being indexed. Taking the mark away (as a field's
	// change does) makes it one, which is answered by working its rows out.
	if err := model.MarkCellIndexStale(ctx, tb.Id); err != nil {
		t.Fatal(err)
	}
	if st, err := model.ReadQueryState(ctx, tb.Id); err != nil || st.Whole {
		t.Fatalf("the table's index is whole (%v, %v): the read would not be worked out", st.Whole, err)
	}

	// The cells: each row's total, as a window reads them.
	w, err := dataTable.QueryRows(ctx, tb.Id, owner, query.Spec{}, query.Page{Size: 5}, true)
	if err != nil || len(w.Rows) == 0 {
		t.Fatalf("window: %v (%d rows)", err, len(w.Rows))
	}
	var cells map[string]interface{}
	if err := json.Unmarshal([]byte(w.Rows[0].Values), &cells); err != nil {
		t.Fatal(err)
	}
	if got := cells[wonAmount.Id.String()]; got != float64(1550) {
		t.Errorf("Won amount = %v, want 1550", got)
	}
	if got := cells[doubleTotal.Id.String()]; got != float64(9300) {
		t.Errorf("Double total = %v, want 9300", got)
	}

	// The summary bar of a view that keeps the Won rows: the same 1,550.
	won := &query.Filter{Field: "field:" + stage.Id.String(), Operator: query.OperatorIs, Values: []query.Value{{Text: "Won"}}}
	bar, err := dataTable.QueryRows(ctx, tb.Id, owner, query.Spec{
		Filter:    won,
		Summaries: []query.SummaryRequest{{Field: "field:" + amount.Id.String(), Fns: []string{"sum"}}},
	}, query.Page{Size: 5}, true)
	if err != nil {
		t.Fatalf("summary bar: %v", err)
	}
	if got := string(bar.Summaries["field:"+amount.Id.String()]["sum"]); got != "1550" {
		t.Errorf("the summary bar's Won amount = %q, want 1550", got)
	}
	if bar.Total == nil || *bar.Total != 10 {
		t.Errorf("the summary bar counts %v Won rows, want 10", bar.Total)
	}
}
