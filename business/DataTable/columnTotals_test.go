package business

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	query "github.com/akashc777/OneCamp/business/QuerySpec"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// A total of a formula's column (SUM(ALL({Double}))) is a query Row Query
// answers by working the table's rows out as the reader reads them
// (rowQueryWorked.go), and working a row out reads the table's totals: each
// such read asked Row Query for the totals again, never ending (435,836
// frames deep when TestColumnTotals' 70 minutes ran out). The rows a total's
// query works out work out no totals of their own: no column a total adds
// up or filters by reads one (errTotalOfTotal), so they need none. Here the
// totals query is Row Query's worked path as it runs: it works the table's
// rows out again, as the reader, and adds up what it finds.
func TestATotalsReadWorksOutNoTotals(t *testing.T) {
	table, price := uuid.New(), uuid.New()
	fields := []*model.Field{{Id: price, TableId: table, Name: "Price", Type: model.FieldNumber, Config: "{}"}}
	formulaField := func(name, src string) uuid.UUID {
		cfg, _ := json.Marshal(map[string]string{"formula": src})
		id := uuid.New()
		fields = append(fields, &model.Field{Id: id, TableId: table, Name: name, Type: model.FieldFormula, Config: string(cfg)})
		return id
	}
	double := formulaField("Double", `{Price} * 2`)
	share := formulaField("Share", `{Price} / SUM(ALL({Price}))`)
	doubleTotal := formulaField("Double total", `SUM(ALL({Double}))`)
	values := map[string]interface{}{price.String(): 10}

	asked := 0
	defer func(was func(context.Context, accessBusiness.Subject, query.Spec, query.Page) (query.Result, error)) {
		runTotals = was
	}(runTotals)
	runTotals = func(ctx context.Context, _ accessBusiness.Subject, spec query.Spec, _ query.Page) (query.Result, error) {
		asked++
		if asked > 3 {
			return query.Result{}, errors.New("a total's query asked for the totals again") // the old code never stopped
		}
		rows := rowsOf(3, values)
		withComputed(ctx, fields, rows)
		sums := map[string]map[string]json.RawMessage{}
		for _, s := range spec.Summaries {
			sum := 0.0
			for _, r := range rows {
				var cells map[string]interface{}
				_ = json.Unmarshal([]byte(r.Values), &cells)
				n, ok := cells[s.Field[len("field:"):]].(float64)
				if !ok {
					return query.Result{}, fmt.Errorf("%s is %v in a total's read, not a number", s.Field, cells[s.Field[len("field:"):]])
				}
				sum += n
			}
			sums[s.Field] = map[string]json.RawMessage{"sum": json.RawMessage(fmt.Sprint(sum))}
		}
		return query.Result{Summaries: sums}, nil
	}

	rows := rowsOf(3, values)
	withComputed(asViewer(context.Background(), Actor{UserID: uuid.New()}), fields, rows)
	if asked != 1 {
		t.Fatalf("the totals were asked for %d times, want once (both share one query)", asked)
	}
	for _, r := range rows {
		var cells map[string]interface{}
		if err := json.Unmarshal([]byte(r.Values), &cells); err != nil {
			t.Fatal(err)
		}
		if got := cells[doubleTotal.String()]; got != 60.0 {
			t.Errorf("Double total is %v, want 60", got)
		}
		if got, ok := cells[share.String()].(float64); !ok || math.Abs(got-1.0/3) > 1e-9 {
			t.Errorf("Share is %v, want 1/3", cells[share.String()])
		}
		if got := cells[double.String()]; got != 20.0 {
			t.Errorf("Double is %v, want 20", got)
		}
	}
}
