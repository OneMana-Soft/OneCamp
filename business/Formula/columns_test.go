package formula

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A table of deals, as formulas reading other rows see it.
var dealFields = []Field{
	{ID: "price", Name: "Price", Kind: KindNumber},
	{ID: "status", Name: "Status", Kind: KindText},
	{ID: "due", Name: "Due", Kind: KindDate},
	{ID: "won", Name: "Won", Kind: KindBool},
}

func withFormulas(src ...string) []Field {
	fields := append([]Field{}, dealFields...)
	for i, s := range src {
		id := string(rune('a' + i))
		fields = append(fields, Field{ID: id, Name: strings.ToUpper(id), IsFormula: true, Formula: s})
	}
	return fields
}

func TestAColumnsTotalIsReadOnceAsARef(t *testing.T) {
	p := Compile(withFormulas(`{Price} / SUM(ALL({Price}))`, `SUM(ALL({Price})) + COUNTALL(ALL({Status}))`))
	got := []string{}
	for _, tot := range p.Totals() {
		got = append(got, tot.Fn+" "+tot.Field)
	}
	if strings.Join(got, ",") != "COUNTALL status,SUM price" {
		t.Fatalf("totals = %v, want each once, sorted", got)
	}
	asked := map[string]int{}
	out := p.Run(func(id string) (Value, int) {
		asked[id]++
		switch {
		case id == "price":
			return Number(25), 0
		case strings.HasPrefix(id, "*SUM:price"):
			return Number(100), 0
		case strings.HasPrefix(id, "*COUNTALL:status"):
			return Number(4), 0
		}
		return Blank(), 0
	}, now, ist)
	if out["a"].Num != 0.25 || out["b"].Num != 104 {
		t.Fatalf("a = %v, b = %v; want a share of 0.25 and 104", out["a"], out["b"])
	}
	if asked["*SUM:price"] != 1 {
		t.Fatalf("the total was asked for %d times in a row, want once", asked["*SUM:price"])
	}
}

func TestConditionalTotalsAreWrittenAsSpreadsheetsWriteThem(t *testing.T) {
	cases := map[string]string{
		`SUMIF(ALL({Status}), "Done", ALL({Price}))`:       `*SUM:price?status|=|tDone`,
		`SUMIF(ALL({Price}), ">100")`:                      `*SUM:price?price|>|n100`,
		`AVERAGEIF(ALL({Status}), "<>Lost", ALL({Price}))`: `*AVERAGE:price?status|<>|tLost`,
		`COUNTIF(ALL({Status}), "")`:                       `*COUNTALL:status?status|=|t`,
		`COUNTIF(ALL({Price}), -5)`:                        `*COUNTALL:price?price|=|n-5`,
		`COUNTIF(ALL({Won}), TRUE)`:                        `*COUNTALL:won?won|=|btrue`,
		`COUNTIF(ALL({Due}), ">=2026-01-01")`:              `*COUNTALL:due?due|>=|t2026-01-01`,
	}
	for src, ref := range cases {
		p := Compile(withFormulas(src))
		if err := p.Err("a"); err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		if tots := p.Totals(); len(tots) != 1 || tots[0].Ref != ref {
			t.Errorf("%s: totals %+v, want %s", src, tots, ref)
			continue
		}
		back, ok := TotalOf(ref)
		if !ok || back.If == nil || back.Ref != ref || back.If.Field == "" {
			t.Errorf("%s: %s reads back as %+v", src, ref, back)
		}
	}
}

func TestALLIsOnlyEverAColumnATotalTakes(t *testing.T) {
	cases := map[string]string{
		`ALL({Price})`:                                 "a total adds up",
		`ALL({Price}) + 1`:                             "a total adds up",
		`IF(TRUE, ALL({Price}))`:                       "a total adds up",
		`SUM(ALL({Price}), 5)`:                         "a total adds up",
		`ROUND(ALL({Price}))`:                          "a total adds up",
		`SUM(ALL("Price"))`:                            "ALL takes a field in braces",
		`SUM(ALL({Price}, {Status}))`:                  "ALL takes one field",
		`SUM(ALL({Nope}))`:                             "Nope",
		`SUMIF({Price}, ">5")`:                         "SUMIF totals a column",
		`SUMIF(ALL({Status}), {Status}, ALL({Price}))`: "A condition is a value written in the formula",
		`SUMIF(ALL({Status}), "Done", {Price})`:        "third value is the column",
		`COUNTIF(ALL({Status}), "Done", ALL({Price}))`: "COUNTIF is written",
		`SUMIF(ALL({Price}), ">")`:                     "compares with nothing",
		`SUM(ALL({Status}))`:                           "SUM adds up numbers, and {Status} isn't one",
		`MAX(ALL({Won}))`:                              "is neither",
		`COUNT(ALL({Status}))`:                         "COUNTA counts its filled cells",
	}
	for src, want := range cases {
		_, err := Check(src, dealFields, "a")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error saying %q", src, err, want)
		}
	}
}

func TestATotalsKindFollowsItsColumn(t *testing.T) {
	for src, want := range map[string]Kind{
		`MIN(ALL({Due}))`:      KindDate,
		`MAX(ALL({Due}))`:      KindDate,
		`MAX(ALL({Price}))`:    KindNumber,
		`MEDIAN(ALL({Price}))`: KindNumber,
		`COUNTA(ALL({Due}))`:   KindNumber,
	} {
		if k, err := Check(src, dealFields, "a"); err != nil || k != want {
			t.Errorf("%s: %v %v, want %v", src, k, err, want)
		}
	}
}

func TestTotalsCantLoop(t *testing.T) {
	// Its own column.
	if _, err := Check(`{Price} / SUM(ALL({A}))`, withFormulas(`1`), "a"); !errors.Is(err, errOwnColumn) {
		t.Errorf("own column: %v", err)
	}
	if _, err := Check(`COUNTIF(ALL({A}), "x")`, withFormulas(`1`), "a"); !errors.Is(err, errOwnColumn) {
		t.Errorf("own column by a condition: %v", err)
	}
	// Through another formula's column.
	p := Compile(withFormulas(`SUM(ALL({B}))`, `{A} + 1`))
	if !errors.Is(p.Err("a"), ErrCycle) || !errors.Is(p.Err("b"), ErrCycle) {
		t.Errorf("a loop through a total: a %v, b %v", p.Err("a"), p.Err("b"))
	}
	if len(p.Totals()) != 0 {
		t.Errorf("a loop's totals are asked for: %+v", p.Totals())
	}
	// A total of a column that reads a total, directly or through a formula.
	p = Compile(withFormulas(`{Price} / SUM(ALL({Price}))`, `SUM(ALL({A}))`, `{A} * 2`, `MAX(ALL({C}))`, `SUMIF(ALL({C}), ">1", ALL({Price}))`))
	for _, id := range []string{"b", "d", "e"} {
		if !errors.Is(p.Err(id), errTotalOfTotal) {
			t.Errorf("%s: %v, want a total of a total refused", id, p.Err(id))
		}
	}
	if p.Err("a") != nil || p.Err("c") != nil {
		t.Errorf("a %v, c %v: reading a total is fine", p.Err("a"), p.Err("c"))
	}
	// A total of a plain formula's column is fine.
	p = Compile(withFormulas(`{Price} * 2`, `{Price} / SUM(ALL({A}))`))
	if p.Err("b") != nil || len(p.Totals()) != 1 || p.Totals()[0].Field != "a" {
		t.Errorf("a total of a formula: %v %+v", p.Err("b"), p.Totals())
	}
}

func TestAFormulaReadingATotalIsNeverKept(t *testing.T) {
	p := Compile(withFormulas(`{Price} / SUM(ALL({Price}))`, `{A} * 100`, `{Price} * 2`))
	steady := func(string) bool { return true }
	if p.Steady("a", steady) || p.Steady("b", steady) {
		t.Fatal("a formula reading a total, or one reading that, is kept")
	}
	if !p.Steady("c", steady) {
		t.Fatal("a formula of its own row's cells isn't kept")
	}
}

func TestAHiddenColumnTaintsItsTotals(t *testing.T) {
	p := Compile(withFormulas(`SUM(ALL({Price}))`, `COUNTIF(ALL({Status}), "Done")`, `SUMIF(ALL({Status}), "Done", ALL({Price}))`))
	got := p.Tainted(map[string]bool{"status": true})
	if got["a"] || !got["b"] || !got["c"] {
		t.Fatalf("tainted = %v, want b and c (they read Status), not a", got)
	}
}

func TestATotalCostsARowNothing(t *testing.T) {
	// Reading a total is reading a cell: a step, whatever the column holds.
	p := Compile(withFormulas(`{Price} / SUM(ALL({Price}))`))
	p.Run(func(id string) (Value, int) { return Number(4), 0 }, time.Now(), time.UTC)
	if p.budget.spent > 10 {
		t.Fatalf("a share is charged %d steps, want a handful", p.budget.spent)
	}
}

func TestMedian(t *testing.T) {
	for src, want := range map[string]float64{
		`MEDIAN(3, 1, 2)`:    2,
		`MEDIAN(4, 1, 3, 2)`: 2.5,
	} {
		if v := eval(t, src); v.Num != want {
			t.Errorf("%s = %v, want %v", src, v, want)
		}
	}
	if v := eval(t, `MEDIAN("x")`); v.Kind != KindError {
		t.Errorf(`MEDIAN("x") = %v, want an error`, v)
	}
}

func TestLookupFindsARowByAKeyWrittenInTheFormula(t *testing.T) {
	cases := map[string]string{
		`LOOKUP("Acme", ALL({Status}), ALL({Price}))`: `*LOOKUP:price?status|=|tAcme`,
		`LOOKUP(">100", ALL({Status}), ALL({Due}))`:   `*LOOKUP:due?status|=|t>100`,
		`LOOKUP(-5, ALL({Price}), ALL({Status}))`:     `*LOOKUP:status?price|=|n-5`,
		`LOOKUP(TRUE, ALL({Won}), ALL({Price}))`:      `*LOOKUP:price?won|=|btrue`,
	}
	for src, ref := range cases {
		p := Compile(withFormulas(src))
		if err := p.Err("a"); err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		if tots := p.Totals(); len(tots) != 1 || tots[0].Ref != ref {
			t.Errorf("%s: totals %+v, want %s", src, tots, ref)
			continue
		}
		if back, ok := TotalOf(ref); !ok || back.Fn != lookupName || back.If == nil || back.If.Op != "=" {
			t.Errorf("%s: %s reads back as %+v", src, ref, back)
		}
	}
	// It gives what its column holds.
	for src, want := range map[string]Kind{
		`LOOKUP("Acme", ALL({Status}), ALL({Price}))`: KindNumber,
		`LOOKUP("Acme", ALL({Status}), ALL({Due}))`:   KindDate,
		`LOOKUP("Acme", ALL({Status}), ALL({Won}))`:   KindBool,
		`LOOKUP(5, ALL({Price}), ALL({Status}))`:      KindText,
	} {
		if k, err := Check(src, dealFields, "a"); err != nil || k != want {
			t.Errorf("%s: %v %v, want %v", src, k, err, want)
		}
	}
	// A row's value found is read like a cell.
	p := Compile(withFormulas(`LOOKUP("Acme", ALL({Status}), ALL({Price})) * 2`))
	out := p.Run(func(id string) (Value, int) {
		if id == `*LOOKUP:price?status|=|tAcme` {
			return Number(21), 0
		}
		return Blank(), 0
	}, now, ist)
	if out["a"].Num != 42 {
		t.Fatalf("a = %v, want 42", out["a"])
	}
}

func TestLookupIsWrittenOneWay(t *testing.T) {
	cases := map[string]string{
		`LOOKUP({Status}, ALL({Status}), ALL({Price}))`:  "link the rows",
		`LOOKUP("Acme", ALL({Status}))`:                  "LOOKUP is written",
		`LOOKUP("Acme", {Status}, ALL({Price}))`:         "LOOKUP is written",
		`LOOKUP("Acme", ALL({Status}), {Price})`:         "LOOKUP is written",
		`LOOKUP("Acme", {Status}, {Price})`:              "LOOKUP is written",
		`LOOKUP("Acme", ALL({Status}), ALL({Price}), 1)`: "LOOKUP is written",
	}
	for src, want := range cases {
		_, err := Check(src, dealFields, "a")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error saying %q", src, err, want)
		}
	}
	// Its own column, as the key or the answer.
	for _, src := range []string{`LOOKUP("x", ALL({A}), ALL({Price}))`, `LOOKUP("x", ALL({Status}), ALL({A}))`} {
		if _, err := Check(src, withFormulas(`1`), "a"); !errors.Is(err, errOwnColumn) {
			t.Errorf("%s: %v, want its own column refused", src, err)
		}
	}
	// A loop through a lookup, and a lookup of a column reading a total.
	p := Compile(withFormulas(`LOOKUP("x", ALL({Status}), ALL({B}))`, `{A} + 1`))
	if !errors.Is(p.Err("a"), ErrCycle) || !errors.Is(p.Err("b"), ErrCycle) {
		t.Errorf("a loop through a lookup: a %v, b %v", p.Err("a"), p.Err("b"))
	}
	p = Compile(withFormulas(`{Price} / SUM(ALL({Price}))`, `LOOKUP("x", ALL({Status}), ALL({A}))`, `LOOKUP("x", ALL({A}), ALL({Price}))`))
	if !errors.Is(p.Err("b"), errTotalOfTotal) || !errors.Is(p.Err("c"), errTotalOfTotal) {
		t.Errorf("a lookup of a column reading a total: b %v, c %v", p.Err("b"), p.Err("c"))
	}
	// Never kept, and tainted by its key's column and its answer's.
	p = Compile(withFormulas(`LOOKUP("x", ALL({Status}), ALL({Price}))`))
	if p.Steady("a", func(string) bool { return true }) {
		t.Error("a lookup is kept")
	}
	if !p.Tainted(map[string]bool{"status": true})["a"] || !p.Tainted(map[string]bool{"price": true})["a"] {
		t.Error("a hidden key or answer column doesn't taint a lookup")
	}
	if !ReadsColumns(`LOOKUP("x", ALL({Status}), ALL({Price}))`) {
		t.Error("a task's formula could look up rows")
	}
}
