package formula

// Formulas that reach other rows (claude-sheets-03, gsheets-formulas-01).
// ALL({Field}) is a field's whole column: every row the reader's own read of
// the table keeps, never a page of them. Only a total takes one, so a
// formula never holds a column's values, only what they add up to:
//
//	{Price} / SUM(ALL({Price}))               a row's share of the column
//	SUMIF(ALL({Status}), "Done", ALL({Price})) the column over the rows that meet a condition
//	COUNTIF(ALL({Status}), "Done")             how many rows meet it
//	LOOKUP("Acme", ALL({Name}), ALL({Price}))  the Price of the first row, in the table's order, whose Name is "Acme"
//
// The parser folds each total into a ref of its own (Total), which a Run's
// cell is asked for like a field's: the caller answers every one of a read's
// totals at once, before its rows (business/DataTable columnTotals.go, from
// Row Query's summaries, as the reader), so a total costs a row nothing. A
// LOOKUP is a Total too (Fn LOOKUP, its key a condition), answered by the
// same query as a total over the same condition: its first row.
//
// Bounds: a formula can't add up its own column, a loop through totals is a
// loop (ErrCycle), and a total can't add up a column whose formula reads a
// total itself (errTotalOfTotal), so a read answers its totals in one go,
// never a total per total. A formula reading a total is never kept (Steady):
// one changed row would change every row's value.

import (
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// allName is the form that reads a whole column.
const allName = "ALL"

// lookupName finds a row by a column's value and reads another of its
// columns: a Total whose condition is its key.
const lookupName = "LOOKUP"

// totalPrefix starts a Total's ref, which no field's id does.
const totalPrefix = "*"

// The totals a column can give, by the function that asks for it.
var totalFns = map[string]bool{
	"SUM": true, "AVERAGE": true, "MEDIAN": true, "MIN": true, "MAX": true,
	"COUNT": true, "COUNTA": true, "COUNTALL": true,
}

// conditional is each function that totals the rows meeting a condition,
// and the total it gives of them.
var conditional = map[string]string{"SUMIF": "SUM", "AVERAGEIF": "AVERAGE", "COUNTIF": "COUNTALL"}

// Total is one total a formula reads: Fn of Field's column (SUM, AVERAGE,
// MEDIAN, MIN, MAX, COUNT, COUNTA or COUNTALL), over the rows meeting If, or
// every row when If is nil. A LOOKUP's Fn is LOOKUP: Field's cell in the
// first row meeting If, its key.
type Total struct {
	Ref   string
	Fn    string
	Field string
	If    *Condition
}

// Condition is a conditional total's: Field compared with Value by Op ("=",
// "<>", ">", ">=", "<" or "<="), as a spreadsheet's criteria are written
// ("Done", ">100", "<>Lost"). Value is a number, a text or a yes/no; a text
// "" with "=" is an empty cell, with "<>" a filled one.
type Condition struct {
	Field string
	Op    string
	Value Value
}

var (
	errAllAlone    = "ALL({Field}) is a whole column, which a total adds up: SUM, AVERAGE, MEDIAN, MIN, MAX, COUNT, COUNTA or COUNTALL of it, like {Price} / SUM(ALL({Price}))"
	errLookupUsage = `LOOKUP is written LOOKUP("Acme", ALL({Name}), ALL({Price})): the Price of the first row whose Name is "Acme"`
	errLookupKey   = errors.New(`LOOKUP's key is a value written in the formula, like "Acme" or 5; to read another row by this row's own cell, link the rows and read {Link}.{Field}`)
	//lint:ignore ST1005 the person reads this error as a sentence, so it starts with a capital
	errOwnColumn = errors.New("A formula can't add up its own column")
	//lint:ignore ST1005 the person reads this error as a sentence, so it starts with a capital
	errTotalOfTotal = errors.New("A total can't add up a column whose formula reads a total itself")
)

// ref names t to a Run's cell: *Fn:Field, then ?Field|Op|kind+value for a
// condition. Equal totals have equal refs, so a read answers each once.
func (t Total) ref() string {
	s := totalPrefix + t.Fn + ":" + t.Field
	if c := t.If; c != nil {
		v := "t" + c.Value.Str
		switch c.Value.Kind {
		case KindNumber:
			v = "n" + strconv.FormatFloat(c.Value.Num, 'g', -1, 64)
		case KindBool:
			v = "b" + strconv.FormatBool(c.Value.Bool)
		}
		s += "?" + c.Field + "|" + c.Op + "|" + v
	}
	return s
}

// TotalOf is the Total a ref names, as a Program's formulas read it; ok is
// false for a field's id or a {Link}.{Field}.
func TotalOf(ref string) (t Total, ok bool) {
	rest, ok := strings.CutPrefix(ref, totalPrefix)
	if !ok {
		return Total{}, false
	}
	head, cond, hasCond := strings.Cut(rest, "?")
	fn, field, ok := strings.Cut(head, ":")
	if !ok {
		return Total{}, false
	}
	t = Total{Ref: ref, Fn: fn, Field: field}
	if hasCond {
		parts := strings.SplitN(cond, "|", 3)
		if len(parts) != 3 || parts[2] == "" {
			return Total{}, false
		}
		c := &Condition{Field: parts[0], Op: parts[1]}
		switch v := parts[2][1:]; parts[2][0] {
		case 'n':
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return Total{}, false
			}
			c.Value = Number(f)
		case 'b':
			c.Value = Bool(v == "true")
		default:
			c.Value = Text(v)
		}
		t.If = c
	}
	return t, true
}

// fieldsOfRef is the fields of the table a ref reads: a field's id itself,
// a {Link}.{Field}'s link, and a total's column and condition's field.
func fieldsOfRef(ref string) []string {
	if t, ok := TotalOf(ref); ok {
		if t.If != nil && t.If.Field != t.Field {
			return []string{t.Field, t.If.Field}
		}
		return []string{t.Field}
	}
	if link, _, ok := SplitLinkedRef(ref); ok {
		return []string{link}
	}
	return []string{ref}
}

// colRef is ALL({Field}) as the parser reads it, before the total taking it
// folds it into a Total. One left anywhere else is refused (parse).
type colRef struct {
	id  string
	pos int
}

func (n *colRef) eval(*env) Value             { return Error(errAllAlone) }
func (n *colRef) kind(func(string) Kind) Kind { return KindText }

// all reads ALL({Field}), its name token t already read.
func (p *parser) all(t token) (node, error) {
	p.next() // (
	ft := p.next()
	if ft.kind != tField {
		return nil, syntaxErr(ft.pos, "ALL takes a field in braces, like ALL({Price})")
	}
	id, err := p.field(ft.text)
	if err != nil {
		return nil, syntaxErr(ft.pos, "%s", err.Error())
	}
	if id == RollupValues {
		return nil, syntaxErr(ft.pos, "A rollup's values are a list already: SUM(values) adds them up")
	}
	if p.peek().kind == tDot {
		return nil, syntaxErr(p.peek().pos, "ALL reads a column of this table; {Link}.{Field} is a list already, so SUM({Link}.{Field}) adds it up")
	}
	if c := p.next(); c.kind != tRParen {
		return nil, syntaxErr(c.pos, "ALL takes one field, like ALL({Price})")
	}
	return &colRef{id: id, pos: t.pos}, nil
}

// total folds a call of name to columns into a Total's ref; done is false
// for a call that takes no column, which is an ordinary call.
func (p *parser) total(name string, t token, args []node) (n node, done bool, err error) {
	if name == lookupName || (name == "XLOOKUP" && slices.ContainsFunc(args, func(a node) bool { _, ok := a.(*colRef); return ok })) {
		return p.lookup(t, args) // XLOOKUP of columns is LOOKUP's other name
	}
	at := -1
	for i, a := range args {
		if _, ok := a.(*colRef); ok {
			at = i
			break
		}
	}
	of, conditionalFn := conditional[name]
	if at < 0 {
		if conditionalFn {
			return nil, true, syntaxErr(t.pos, `%s totals a column's rows that meet a condition, like %s(ALL({Status}), "Done"%s)`, name, name, map[bool]string{true: ", ALL({Price})"}[name != "COUNTIF"])
		}
		return nil, false, nil
	}
	var tot Total
	switch {
	case totalFns[name] && len(args) == 1:
		tot = Total{Fn: name, Field: args[0].(*colRef).id}
	case conditionalFn:
		rng, ok := args[0].(*colRef)
		if !ok || len(args) < 2 || len(args) > 3 || (name == "COUNTIF" && len(args) != 2) {
			return nil, true, syntaxErr(t.pos, `%s is written %s(ALL({Status}), "Done"%s)`, name, name, map[bool]string{true: ", ALL({Price})"}[name != "COUNTIF"])
		}
		cond, err := criterion(rng.id, args[1])
		if err != nil {
			return nil, true, syntaxErr(t.pos, "%s", err.Error())
		}
		sum := rng
		if len(args) == 3 {
			if sum, ok = args[2].(*colRef); !ok {
				return nil, true, syntaxErr(t.pos, "%s's third value is the column it adds up, like ALL({Price})", name)
			}
		}
		tot = Total{Fn: of, Field: sum.id, If: cond}
	default:
		return nil, true, syntaxErr(args[at].(*colRef).pos, "%s", errAllAlone)
	}
	tot.Ref = tot.ref()
	p.refs[tot.Ref] = true
	return &fieldRef{id: tot.Ref}, true, nil
}

// lookup folds LOOKUP(key, ALL({Name}), ALL({Price})) into a Total: the
// Price of the first row whose Name is key. The key is written in the
// formula, so a read answers it once for every row; a key read from each
// row's own cell would be a read per row, which a link answers instead.
func (p *parser) lookup(t token, args []node) (node, bool, error) {
	if len(args) != 3 {
		return nil, true, syntaxErr(t.pos, "%s", errLookupUsage)
	}
	in, ok := args[1].(*colRef)
	out, ok2 := args[2].(*colRef)
	if !ok || !ok2 {
		return nil, true, syntaxErr(t.pos, "%s", errLookupUsage)
	}
	key, err := lookupKey(args[0])
	if err != nil {
		return nil, true, syntaxErr(t.pos, "%s", err.Error())
	}
	tot := Total{Fn: lookupName, Field: out.id, If: &Condition{Field: in.id, Op: "=", Value: key}}
	tot.Ref = tot.ref()
	p.refs[tot.Ref] = true
	return &fieldRef{id: tot.Ref}, true, nil
}

// lookupKey is a LOOKUP's key: a number, a yes/no or a text, as written ("" is
// an empty cell; ">100" is the text itself, never a comparison).
func lookupKey(n node) (Value, error) {
	switch n := n.(type) {
	case *numLit:
		return Number(n.v), nil
	case *unary:
		if x, ok := n.x.(*numLit); ok && n.op == "-" {
			return Number(-x.v), nil
		}
	case *boolLit:
		return Bool(n.b), nil
	case *strLit:
		return Text(n.s), nil
	}
	return Value{}, errLookupKey
}

// criterion is a condition as a spreadsheet writes one: a number, a yes/no,
// or a text starting with how it compares ("Done", ">100", "<>Lost", "").
func criterion(field string, n node) (*Condition, error) {
	c := &Condition{Field: field, Op: "="}
	switch n := n.(type) {
	case *numLit:
		c.Value = Number(n.v)
		return c, nil
	case *unary:
		if x, ok := n.x.(*numLit); ok && n.op == "-" {
			c.Value = Number(-x.v)
			return c, nil
		}
	case *boolLit:
		c.Value = Bool(n.b)
		return c, nil
	case *strLit:
		s := n.s
		for _, op := range []string{"<>", ">=", "<=", ">", "<", "="} {
			if rest, ok := strings.CutPrefix(s, op); ok {
				c.Op, s = op, rest
				break
			}
		}
		s = strings.TrimSpace(s)
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			c.Value = Number(f)
		} else if c.Op != "=" && c.Op != "<>" && s == "" {
			return nil, fmt.Errorf("%q compares with nothing: write what it compares with, like \">100\"", n.s)
		} else {
			c.Value = Text(s)
		}
		return c, nil
	}
	//lint:ignore ST1005 the person reads this error as a sentence, so it starts with a capital
	return nil, errors.New(`A condition is a value written in the formula, like "Done", 5 or ">100"`)
}

// noLooseColumns refuses an ALL that no total took.
func noLooseColumns(n node) error {
	switch n := n.(type) {
	case *colRef:
		return syntaxErr(n.pos, "%s", errAllAlone)
	case *unary:
		return noLooseColumns(n.x)
	case *binary:
		if err := noLooseColumns(n.l); err != nil {
			return err
		}
		return noLooseColumns(n.r)
	case *call:
		for _, a := range n.args {
			if err := noLooseColumns(a); err != nil {
				return err
			}
		}
	}
	return nil
}

// totalKind is what a total gives: a date for the first or last of a
// column of dates, what the column holds for a LOOKUP, a number otherwise.
func totalKind(t Total, kinds func(string) Kind) Kind {
	if t.Fn == lookupName {
		return kinds(t.Field)
	}
	if (t.Fn == "MIN" || t.Fn == "MAX") && kinds(t.Field) == KindDate {
		return KindDate
	}
	return KindNumber
}

// totalProblem is why a total can't be worked out of its column's kind, or
// nil: SUM, AVERAGE and MEDIAN add up numbers, MIN and MAX numbers or dates,
// COUNT counts numbers.
func totalProblem(t Total, kind Kind, name string) error {
	switch t.Fn {
	case "SUM", "AVERAGE", "MEDIAN":
		if kind != KindNumber {
			return fmt.Errorf("%s adds up numbers, and {%s} isn't one", t.Fn, name)
		}
	case "MIN", "MAX":
		if kind != KindNumber && kind != KindDate {
			return fmt.Errorf("%s finds the least or greatest of numbers or dates, and {%s} is neither", t.Fn, name)
		}
	case "COUNT":
		if kind != KindNumber {
			return fmt.Errorf("COUNT counts numbers, and {%s} isn't one: COUNTA counts its filled cells", name)
		}
	}
	return nil
}

// Totals is every total the Program's formulas read that can be worked out,
// sorted by ref: what a read answers before its rows run.
func (p *Program) Totals() []Total { return p.totals }

// collectTotals is the totals of the formulas that will run, each once.
func collectTotals(order []compiled) []Total {
	seen := map[string]bool{}
	var out []Total
	for _, c := range order {
		if c.err != nil || c.root == nil {
			continue
		}
		for _, ref := range c.reads {
			if t, ok := TotalOf(ref); ok && !seen[ref] {
				seen[ref] = true
				out = append(out, t)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

func init() {
	register(map[string]*function{
		"MEDIAN": {min: 1, max: -1, result: KindNumber, eager: fnMedian},
		// ALL is read by the parser (all) before any function: listed here so
		// the editor lists it, never run.
		allName: {min: 1, max: 1, result: KindText, eager: columnsOnly},
		// SUMIF, AVERAGEIF and COUNTIF take columns alone: the parser folds
		// each into a Total (total), so these never run.
		"SUMIF":     {min: 2, max: 3, result: KindNumber, eager: columnsOnly},
		"AVERAGEIF": {min: 2, max: 3, result: KindNumber, eager: columnsOnly},
		"COUNTIF":   {min: 2, max: 2, result: KindNumber, eager: columnsOnly},
		// LOOKUP too (lookup), into a Total of its own.
		lookupName: {min: 3, max: 3, result: KindText, eager: columnsOnly},
	})
}

func columnsOnly(*env, []Value) Value { return Error(errAllAlone) }

// fnMedian is the middle number, or the mean of the middle two; a list's
// numbers count one by one. Sorting is charged a step a number for each
// halving (n log n), as it compares.
func fnMedian(e *env, a []Value) Value {
	nums, bad, ok := numbersOf("MEDIAN", a)
	if !ok {
		return bad
	}
	if len(nums) == 0 {
		return Blank()
	}
	e.spend(len(nums) * bits.Len(uint(len(nums))))
	sort.Float64s(nums)
	mid := len(nums) / 2
	if len(nums)%2 == 1 {
		return Number(nums[mid])
	}
	return Number((nums[mid-1] + nums[mid]) / 2)
}

// readsOwnColumn is whether formula self's reads total its own column, or
// count its rows by a condition on it.
func readsOwnColumn(self string, reads []string) bool {
	for _, ref := range reads {
		if _, ok := TotalOf(ref); ok && slices.Contains(fieldsOfRef(ref), self) {
			return true
		}
	}
	return false
}

// totalsProblem is why a formula's totals can't be worked out, or nil: one
// adds up a column whose formula reads a total itself (readsTotals, filled
// in the order formulas run, so a column's formula is answered before the
// formulas totalling it), or a column of a kind its function can't take.
func totalsProblem(reads []string, isFormula, readsTotals map[string]bool, kinds map[string]Kind, names map[string]string) error {
	for _, ref := range reads {
		t, ok := TotalOf(ref)
		if !ok {
			continue
		}
		for _, id := range fieldsOfRef(ref) {
			if isFormula[id] && readsTotals[id] {
				return errTotalOfTotal
			}
		}
		if err := totalProblem(t, kinds[t.Field], names[t.Field]); err != nil {
			return err
		}
	}
	return nil
}

// ReadsColumns is whether a formula reads a whole column (ALL), which only
// a table's read answers: a project's task fields refuse one.
func ReadsColumns(src string) bool {
	toks, err := lex(src)
	if err != nil {
		return false
	}
	for i, t := range toks {
		if t.kind == tIdent && strings.EqualFold(t.text, allName) && i+1 < len(toks) && toks[i+1].kind == tLParen {
			return true
		}
	}
	return false
}
