package formula

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// The functions toward Google Sheets' list (claude-sheets-03): statistics,
// lookups in a list, trigonometry and whole numbers, text and dates.

// listCells is a row with lists, as {Link}.{Field} reads them.
func listCells() (map[string]Value, []Field) {
	nums := List([]Value{Number(4), Number(1), Number(3), Number(1), Number(5), Blank()})
	names := List([]Value{Text("Acme"), Text("Globex"), Text("Initech")})
	amounts := List([]Value{Number(120), Number(80), Number(45)})
	return map[string]Value{"nums": nums, "names": names, "amounts": amounts, "notes": Text(" a\tb\n ")},
		[]Field{{ID: "nums", Name: "Nums", Kind: KindText}, {ID: "names", Name: "Names", Kind: KindText}, {ID: "amounts", Name: "Amounts", Kind: KindText}, {ID: "notes", Name: "Notes", Kind: KindText}}
}

func runSheets(src string) Value {
	cells, fields := listCells()
	p := Compile(append(fields, Field{ID: "f", Name: "F", IsFormula: true, Formula: src}))
	return runOn(p, cells)["f"]
}

func TestSheetsFunctionsGiveWhatASpreadsheetGives(t *testing.T) {
	numbers := map[string]float64{
		`PRODUCT(2, 3, {Nums})`: 360,
		`SUMSQ(3, 4)`:           25,
		`MODE({Nums})`:          1,
		`ROUND(STDEV(2, 4, 4, 4, 5, 5, 7, 9), 4)`:       2.1381,
		`STDEVP(2, 4, 4, 4, 5, 5, 7, 9)`:                2,
		`VARP(2, 4, 4, 4, 5, 5, 7, 9)`:                  4,
		`ROUND(VAR(1, 2, 3, 4), 4)`:                     1.6667,
		`LARGE({Nums}, 1)`:                              5,
		`LARGE({Nums}, 2)`:                              4,
		`SMALL({Nums}, 2)`:                              1,
		`PERCENTILE({Nums}, 0.5)`:                       3,
		`PERCENTILE({Amounts}, 0.25)`:                   62.5,
		`QUARTILE({Nums}, 4)`:                           5,
		`QUARTILE({Nums}, 2)`:                           3,
		`RANK(4, {Nums})`:                               2,
		`RANK(1, {Nums}, TRUE)`:                         1,
		`RANK(5, {Nums}, TRUE)`:                         5,
		`SUMPRODUCT({Amounts}, {Amounts})`:              120*120 + 80*80 + 45*45,
		`COUNTUNIQUE({Nums})`:                           4,
		`COUNTUNIQUE("a", "A", "b")`:                    2,
		`INDEX({Amounts}, 2)`:                           80,
		`MATCH("initech", {Names})`:                     3,
		`MATCH(80, {Amounts}, 0)`:                       2,
		`XLOOKUP("Globex", {Names}, {Amounts})`:         80,
		`XLOOKUP("Hooli", {Names}, {Amounts}, 0)`:       0,
		`ROUND(SIN(PI() / 2), 6)`:                       1,
		`ROUND(COS(0), 6)`:                              1,
		`ROUND(TAN(PI() / 4), 6)`:                       1,
		`ROUND(DEGREES(ASIN(1)), 6)`:                    90,
		`ROUND(DEGREES(ACOS(0)), 6)`:                    90,
		`ROUND(DEGREES(ATAN(1)), 6)`:                    45,
		`ROUND(DEGREES(ATAN2(1, 1)), 6)`:                45,
		`ROUND(RADIANS(180), 6)`:                        3.141593,
		`SINH(0) + COSH(0) + TANH(0)`:                   1,
		`LOG10(1000)`:                                   3,
		`TRUNC(-2.7)`:                                   -2,
		`TRUNC(3.14159, 2)`:                             3.14,
		`QUOTIENT(-7, 2)`:                               -3,
		`MROUND(10, 3)`:                                 9,
		`MROUND(-11, -3)`:                               -12,
		`FACT(5)`:                                       120,
		`FACT(0)`:                                       1,
		`GCD(24, 36, 60)`:                               12,
		`LCM(4, 6, 10)`:                                 60,
		`CODE("A")`:                                     65,
		`QUARTER("2026-08-15")`:                         3,
		`ISOWEEKNUM("2027-01-01")`:                      53,
		`DAYS("2026-03-01", "2026-02-01")`:              28,
		`DAYS("2026-02-01", "2026-03-01")`:              -28,
		`COUNTA(SPLIT("a, b,,c", ", "))`:                3,
		`COUNTALL(SPLIT("a, b,,c", ",", FALSE, FALSE))`: 4,
	}
	for src, want := range numbers {
		if v := runSheets(src); v.Kind != KindNumber || math.Abs(v.Num-want) > 1e-9 {
			t.Errorf("%s = %v, want %v", src, v, want)
		}
	}
	texts := map[string]string{
		`PROPER("hello wORLD o'neil 2nd")`:       "Hello World O'Neil 2Nd",
		`TEXTJOIN("-", TRUE, "a", "", {Names})`:  "a-Acme-Globex-Initech",
		`TEXTJOIN("-", FALSE, "a", "", "b")`:     "a--b",
		`ARRAYJOIN(SPLIT("a, b,,c", ", "), "|")`: "a|b|c",
		`CHAR(65) & CHAR(9731)`:                  "A☃",
		`CLEAN({Notes})`:                         " ab ",
		`INDEX({Names}, 3)`:                      "Initech",
		`XLOOKUP(45, {Amounts}, {Names})`:        "Initech",
		`DATESTR(DATE(2026, 13, 1))`:             "2027-01-01",
		`DATESTR(DATE(2026, 3, 0))`:              "2026-02-28",
		`DATESTR(EDATE("2026-01-31", 1))`:        "2026-02-28",
		`DATESTR(EDATE("2026-03-31", -1))`:       "2026-02-28",
		`DATESTR(EOMONTH("2026-01-15", 1))`:      "2026-02-28",
		`DATESTR(EOMONTH("2026-12-15", 0))`:      "2026-12-31",
		`DATESTR(EOMONTH("2026-03-15", -15))`:    "2024-12-31",
	}
	for src, want := range texts {
		if v := runSheets(src); v.Text() != want {
			t.Errorf("%s = %v, want %q", src, v, want)
		}
	}
	bools := map[string]bool{
		`EXACT("Acme", "Acme")`: true, `EXACT("Acme", "acme")`: false,
		`ISNUMBER(5)`: true, `ISNUMBER("5")`: false, `ISNUMBER(1 / 0)`: false,
		`ISTEXT("a")`: true, `ISTEXT({Names})`: true, `ISTEXT(5)`: false,
		`ISLOGICAL(TRUE)`: true, `ISLOGICAL(1)`: false,
		`ISDATE(TODAY())`: true, `ISDATE("2026-01-01")`: false,
		`ISEVEN(4)`: true, `ISEVEN(-3)`: false, `ISODD(-3.5)`: true, `ISODD(2)`: false,
	}
	for src, want := range bools {
		if v := runSheets(src); v.Kind != KindBool || v.Bool != want {
			t.Errorf("%s = %v, want %v", src, v, want)
		}
	}
}

func TestSheetsFunctionsSayWhatIsWrong(t *testing.T) {
	cases := map[string]string{
		`MODE(1, 2, 3)`:                        "more than once",
		`STDEV(5)`:                             "at least two numbers",
		`VARP()`:                               "takes at least 1",
		`LARGE({Nums}, 6)`:                     "from 1 to 5",
		`SMALL({Nums}, 1.5)`:                   "whole number",
		`PERCENTILE({Nums}, 2)`:                "from 0 to 1",
		`QUARTILE({Nums}, 5)`:                  "0, 1, 2, 3 or 4",
		`RANK(9, {Nums})`:                      "hasn't got 9",
		`SUMPRODUCT({Amounts}, {Nums})`:        "as many items",
		`SUMPRODUCT({Names}, {Amounts})`:       "needs a number",
		`INDEX({Names}, 4)`:                    "from 1 to 3",
		`MATCH("Hooli", {Names})`:              `no item equal to "Hooli"`,
		`MATCH(1, {Nums}, 1)`:                  "third value is 0",
		`XLOOKUP("Hooli", {Names}, {Amounts})`: `no key equal to "Hooli"`,
		`XLOOKUP("Acme", {Names}, {Nums})`:     "as long as each other",
		`LOG10(0)`:                             "above 0",
		`ATAN2(0, 0)`:                          "(0, 0)",
		`QUOTIENT(1, 0)`:                       "Divided by zero",
		`MROUND(10, -3)`:                       "same sign",
		`FACT(171)`:                            "0 to 170",
		`GCD(-4, 6)`:                           "from 0 to 2^53",
		`LCM(9007199254740992, 3)`:             "past 2^53",
		`ASIN(2)`:                              "isn't a number",
		`CHAR(0)`:                              "character's number",
		`CODE("")`:                             "needs a character",
		`SPLIT("a,b", "")`:                     "something to split at",
		`DATE(0, 1, 1)`:                        "year from 1 to 9999",
		`EDATE("soon", 1)`:                     "needs a date",
		`EOMONTH("2026-01-01", 1e9)`:           "at most 120,000 months",
		`DAYS("2026-01-01", "x")`:              "needs a date",
	}
	_, fields := listCells()
	for src, want := range cases {
		v := runSheets(src)
		err := ""
		if v.Kind == KindError {
			err = v.Str
		} else if _, cerr := Check(src, fields, "f"); cerr != nil {
			err = cerr.Error()
		}
		if !strings.Contains(err, want) {
			t.Errorf("%s = %v (%s), want an error saying %q", src, v, err, want)
		}
	}
	// LOOKUP's other name reads a whole column's as LOOKUP does.
	p := Compile(withFormulas(`XLOOKUP("Acme", ALL({Status}), ALL({Price}))`))
	if tots := p.Totals(); p.Err("a") != nil || len(tots) != 1 || tots[0].Ref != `*LOOKUP:price?status|=|tAcme` {
		t.Errorf("XLOOKUP of columns: %v %+v", p.Err("a"), tots)
	}
}

// sheetsCosts is each family's heavy case and the steps its work takes at
// least, measured as TestNewFunctionsAreCharged's are (a step is about 50 ns):
// BenchmarkSheetsFunctions prints the ns a step each takes.
func sheetsCosts() (map[string]Value, []Field, map[string]int) {
	long := strings.Repeat("The quick brown fox jumps over the lazy dog 12345.\t", 80) // 4 KB
	var nums, words []Value
	for i := 0; i < 5000; i++ {
		nums = append(nums, Number(float64((i*7919)%1000)))
		words = append(words, Text(fmt.Sprintf("Item %d", i%900)))
	}
	// A list whose text joined stays under maxText.
	few := List(words[:800])
	cells := map[string]Value{"notes": Text(long), "nums": List(nums), "words": List(words), "few": few}
	fields := []Field{{ID: "notes", Name: "Notes", Kind: KindText}, {ID: "nums", Name: "Nums", Kind: KindText}, {ID: "words", Name: "Words", Kind: KindText}, {ID: "few", Name: "Few", Kind: KindText}}
	floors := map[string]int{
		// Statistics: a step a number, a sort n log n.
		`STDEV({Nums})`:              len(nums),
		`MODE({Nums})`:               40 * len(nums),
		`PERCENTILE({Nums}, 0.9)`:    len(nums) * 13,
		`RANK(500, {Nums})`:          len(nums),
		`SUMPRODUCT({Nums}, {Nums})`: 2 * len(nums),
		`COUNTUNIQUE({Words})`:       40 * len(words),
		`GCD({Nums})`:                4 * len(nums),
		// Lookups in a list: a step an item, and the text compared.
		`MATCH("Item 899", {Words})`:           900,
		`XLOOKUP("Item 899", {Words}, {Nums})`: 2 * 900,
		// Text: the bytes gone through or changed.
		`PROPER({Notes})`:             len(long) / slowBytesPerStep,
		`CLEAN({Notes})`:              len(long) / slowBytesPerStep,
		`SPLIT({Notes}, " ")`:         len(long)/slowBytesPerStep + 20*700, // 720 parts
		`TEXTJOIN(", ", TRUE, {Few})`: 800 + len(few.Str)/bytesPerStep,
		`EXACT({Notes}, {Notes})`:     len(long) / bytesPerStep,
		// Dates: a date function's fixed cost.
		`EOMONTH(NOW(), 3) - EDATE(NOW(), 1) + DAYS(NOW(), "2026-01-01")`: 3 * dateCost,
	}
	return cells, fields, floors
}

func TestSheetsFunctionsAreCharged(t *testing.T) {
	cells, fields, floors := sheetsCosts()
	for src, floor := range floors {
		p := Compile(append(append([]Field{}, fields...), Field{ID: "f", Name: "F", IsFormula: true, Formula: src}))
		if v := runOn(p, cells)["f"]; v.Kind == KindError {
			t.Errorf("%s: %v", src, v)
		}
		if p.budget.spent < floor {
			t.Errorf("%s is charged %d steps, under the %d its work takes", src, p.budget.spent, floor)
		}
	}
}

// BenchmarkSheetsFunctions measures each heavy case's ns a step: run with
// -bench Sheets -benchtime 200x; each should be near 50 ns or under.
func BenchmarkSheetsFunctions(b *testing.B) {
	cells, fields, floors := sheetsCosts()
	for src := range floors {
		b.Run(src, func(b *testing.B) {
			p := Compile(append(append([]Field{}, fields...), Field{ID: "f", Name: "F", IsFormula: true, Formula: src}))
			start, steps := time.Now(), 0
			for i := 0; i < b.N; i++ {
				p.budget = NewBudget()
				runOn(p, cells)
				steps += p.budget.spent
			}
			b.ReportMetric(float64(time.Since(start).Nanoseconds())/float64(steps), "ns/step")
		})
	}
}
