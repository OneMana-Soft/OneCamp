package business

// The column totals a table's formulas read (claude-sheets-03; formula.Total,
// as SUM(ALL({Price})) and SUMIF(ALL({Status}), "Done", ALL({Price})) write
// them): answered once for a read, before its rows run, by Row Query's
// summaries as the reader, so a total is the number that reader's own
// summary bar shows, over every row their read keeps and none it doesn't.
// The totals with no condition share one query, and each condition has one
// of its own; a row reads them as it reads a cell, for nothing. A LOOKUP
// ("Acme", ALL({Name}), ALL({Price})) is a total whose condition is its key:
// the same query, a page of one row in the table's own order, finds its row,
// and one read of the rows every lookup found answers them all.
//
// A read made for no member (a guest link's, an AI column's prompt, whose
// answer every reader sees) gets no totals: what a total counts depends on
// who reads it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	formula "github.com/akashc777/OneCamp/business/Formula"
	query "github.com/akashc777/OneCamp/business/QuerySpec"
	rowQuery "github.com/akashc777/OneCamp/business/RowQuery"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

var (
	totalForMembers = formula.Short("A column's total shows only to the workspace's members")
	totalNotYet     = formula.Short("This column is still being worked out, so its total isn't ready")
	totalTooLong    = formula.Short("This column takes too long to add up on every read")
	totalUnread     = formula.Short("This column's total couldn't be read just now")
	totalOutside    = formula.Short("A column's total shows in its own table, not through a link")
	totalWithin     = formula.Short("A total isn't added up inside another total's read")
)

// totalsRead marks a read made for a total's query: the rows Row Query works
// out, as the reader, to add up a formula's column or filter by one
// (rowQueryWorked.go), and a lookup's row. They work out no totals of their
// own: no column a total reads can read one (errTotalOfTotal), and asking
// Row Query again from inside asked it again from inside that, without end.
type totalsRead struct{}

// lookupFn is a formula.Total's Fn for a LOOKUP.
const lookupFn = "LOOKUP"

// runTotals runs a read's totals query (query.Queries.Run). A seam for
// tests, which count them.
var runTotals = func(ctx context.Context, who accessBusiness.Subject, spec query.Spec, page query.Page) (query.Result, error) {
	return query.Queries.Run(ctx, who, spec, page)
}

// subjectOf is actor as Row Query asks who reads.
func subjectOf(a Actor) accessBusiness.Subject {
	return accessBusiness.Subject{UserUUID: a.UserID.String(), Admin: a.IsAdmin}
}

// summaryFn is the summary of a column that gives total t, a column of kind.
func summaryFn(t formula.Total, kind formula.Kind) string {
	switch t.Fn {
	case "SUM":
		return "sum"
	case "AVERAGE":
		return "average"
	case "MEDIAN":
		return "median"
	case "MIN":
		if kind == formula.KindDate {
			return "earliest"
		}
		return "min"
	case "MAX":
		if kind == formula.KindDate {
			return "latest"
		}
		return "max"
	case "COUNT", "COUNTA":
		return "filled"
	}
	return "count" // COUNTALL, and COUNTIF's rows
}

// columnTotals is the read's totals by ref, worked out on its first call.
func (c *computed) columnTotals(ctx context.Context) map[string]formula.Value {
	totals := c.program.Totals()
	if len(totals) == 0 || c.totals != nil {
		return c.totals
	}
	c.totals = make(map[string]formula.Value, len(totals))
	if ctx.Value(totalsRead{}) != nil {
		for _, t := range totals {
			c.totals[t.Ref] = totalWithin
		}
		return c.totals
	}
	ctx = context.WithValue(ctx, totalsRead{}, true)
	reader, member := ctx.Value(viewerKey{}).(Actor)
	// A later window reads the totals its reader's last read worked out
	// (totalsKept.go); every other read works them out and keeps them.
	key := ""
	if member && c.own != uuid.Nil {
		key = c.totalsKey(subjectOf(reader))
		if ctx.Value(laterWindow{}) != nil {
			if kept, ok := keptTotals(key); ok {
				c.totals = kept
				return c.totals
			}
		}
	}
	failed := false
	byCond := map[string][]formula.Total{}
	var conds []string
	for _, t := range totals {
		if !member || c.own == uuid.Nil {
			c.totals[t.Ref] = totalForMembers
			continue
		}
		_, key, _ := strings.Cut(t.Ref, "?")
		if _, ok := byCond[key]; !ok {
			conds = append(conds, key)
		}
		byCond[key] = append(byCond[key], t)
	}
	found := map[string]uuid.UUID{} // each lookup's row, by its ref
	for _, key := range conds {
		ts := byCond[key]
		spec := query.Spec{Scope: query.Scope{Kind: query.ScopeTable, ID: c.own.String()}}
		if cond := ts[0].If; cond != nil {
			f, why := c.totalFilter(cond, ts[0].Fn == lookupFn)
			if why != "" {
				for _, t := range ts {
					c.totals[t.Ref] = formula.Error(why)
				}
				continue
			}
			spec.Filter = f
		}
		spec.Summaries = summaryRequests(ts, c.program.Kind)
		res, err := runTotals(rowQuery.WithSummaries(rowQuery.WithZone(ctx, c.loc)), subjectOf(reader), spec, query.Page{Size: 1})
		failed = failed || err != nil
		if err != nil && !errors.Is(err, rowQuery.ErrTooManyToWorkOut) && !errors.Is(err, model.ErrSummariesTooLong) && !errors.Is(err, query.ErrBadSpec) {
			helpers.LogErrorWithContext(ctx, "business/columnTotals err: %+v", err)
		}
		for _, t := range ts {
			if t.Fn != lookupFn {
				c.totals[t.Ref] = totalValue(t, c.program.Kind(t.Field), res, err)
				continue
			}
			if v, failed := totalFailed(err); failed {
				c.totals[t.Ref] = v
			} else if id, perr := uuid.Parse(firstID(res)); perr == nil {
				found[t.Ref] = id
			} else {
				c.totals[t.Ref] = formula.Error(fmt.Sprintf("No row's {%s} is %s", c.fieldName(t.If.Field), keyText(t.If.Value)))
			}
		}
	}
	c.answerLookups(ctx, totals, found)
	// Totals not worked out yet, or that failed, are never kept: the next
	// window asks again.
	if key != "" && !failed {
		keepTotals(key, c.totals)
	}
	return c.totals
}

func firstID(res query.Result) string {
	if len(res.IDs) == 0 {
		return ""
	}
	return res.IDs[0]
}

// keyText is a lookup's key as the formula writes it: a text in quotes.
func keyText(v formula.Value) string {
	if v.Kind == formula.KindText {
		return fmt.Sprintf("%q", v.Str)
	}
	if v.Kind == formula.KindBool {
		return strings.ToUpper(v.Text())
	}
	return v.Text()
}

// fieldName is a field of the table's name, or its id when it has none.
func (c *computed) fieldName(id string) string {
	for _, f := range c.fields {
		if f.Id.String() == id {
			return f.Name
		}
	}
	return id
}

// answerLookups reads the rows the read's lookups found (found, by ref) in
// one read, worked out as the reader's read of them works them out when a
// lookup's column is (a formula, a rollup, a link), and answers each lookup
// with its column's cell there. The ids are Row Query's, from the reader's
// own read of the table, never a client's.
func (c *computed) answerLookups(ctx context.Context, totals []formula.Total, found map[string]uuid.UUID) {
	if len(found) == 0 {
		return
	}
	var ids []uuid.UUID
	var worked []string
	seen := map[uuid.UUID]bool{}
	for _, t := range totals {
		id, ok := found[t.Ref]
		if !ok {
			continue
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
		for _, f := range c.fields {
			if f.Id.String() == t.Field && readsWorkOut(f) && !slices.Contains(worked, t.Field) {
				worked = append(worked, t.Field)
			}
		}
	}
	rows, err := model.RowsByIDs(ctx, c.own, ids)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/columnTotals lookups: %+v", err)
	} else if len(rows) > 0 {
		withComputedFor(ctx, c.fields, rows, worked)
	}
	byID := make(map[uuid.UUID]*pageRow, len(rows))
	for _, r := range rows {
		if r != nil {
			byID[r.Id] = newPageRow(r)
		}
	}
	for _, t := range totals {
		id, ok := found[t.Ref]
		if !ok {
			continue
		}
		pr := byID[id]
		if pr == nil {
			c.totals[t.Ref] = totalUnread // deleted since the query, or unread
			continue
		}
		// A formula's or a rollup's cell is its value as sent; any other
		// reads as its type reads a cell (a link's, a row stamp's too).
		if typ := c.types[t.Field]; typ == model.FieldFormula || typ == model.FieldRollup {
			c.totals[t.Ref] = workedOutValue(c.program.Kind(t.Field), pr.raw(t.Field))
			continue
		}
		c.totals[t.Ref], _ = pr.cell(t.Field, c.types[t.Field])
	}
}

// workedOutValue is a formula's or a rollup's cell, as a read sends it
// (formula.Value's JSON), read back as the value of kind it was.
func workedOutValue(kind formula.Kind, raw interface{}) formula.Value {
	switch v := raw.(type) {
	case nil:
		return formula.Blank()
	case float64:
		return formula.Number(v)
	case bool:
		return formula.Bool(v)
	case string:
		if kind == formula.KindDate {
			if d, ok := formula.ParseDate(v); ok {
				return d
			}
		}
		return formula.Text(v)
	case map[string]interface{}:
		if why, ok := v["error"].(string); ok {
			return formula.Error(why)
		}
	}
	return formula.Blank()
}

// summaryRequests is what Row Query is asked for to answer ts: each column
// once, with each of its summaries once, in a steady order.
func summaryRequests(ts []formula.Total, kind func(string) formula.Kind) []query.SummaryRequest {
	fns := map[string][]string{}
	for _, t := range ts {
		if t.Fn == lookupFn {
			continue // its row is the page's first
		}
		field, fn := "field:"+t.Field, summaryFn(t, kind(t.Field))
		if !strings.Contains(","+strings.Join(fns[field], ",")+",", ","+fn+",") {
			fns[field] = append(fns[field], fn)
		}
	}
	out := make([]query.SummaryRequest, 0, len(fns))
	for field, list := range fns {
		out = append(out, query.SummaryRequest{Field: field, Fns: list})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return out
}

// totalFailed is what a total says when Row Query couldn't answer it.
func totalFailed(err error) (formula.Value, bool) {
	switch {
	case err == nil:
		return formula.Value{}, false
	case errors.Is(err, rowQuery.ErrTooManyToWorkOut):
		return totalNotYet, true
	case errors.Is(err, model.ErrSummariesTooLong):
		return totalTooLong, true
	case errors.Is(err, query.ErrBadSpec):
		return formula.Error(strings.TrimPrefix(strings.TrimPrefix(err.Error(), query.ErrBadSpec.Error()), ": ")), true
	}
	return totalUnread, true
}

// totalValue is total t of a column of kind, from Row Query's answer.
func totalValue(t formula.Total, kind formula.Kind, res query.Result, err error) formula.Value {
	if v, failed := totalFailed(err); failed {
		return v
	}
	raw := res.Summaries["field:"+t.Field][summaryFn(t, kind)]
	var v interface{}
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return totalUnread
	}
	switch v := v.(type) {
	case float64:
		return formula.Number(v)
	case string:
		if d, ok := formula.ParseDate(v); ok {
			return d
		}
		return totalUnread
	case nil:
		if t.Fn == "SUM" || strings.HasPrefix(t.Fn, "COUNT") {
			return formula.Number(0) // nothing to add up
		}
	}
	return formula.Blank()
}

// totalFilter is a conditional total's condition, or a lookup's key, as Row
// Query's filter, or why it can't be one, in the words a formula's error says.
func (c *computed) totalFilter(cond *formula.Condition, lookup bool) (*query.Filter, string) {
	f := &query.Filter{Field: "field:" + cond.Field}
	v, name := cond.Value, c.fieldName(cond.Field)
	// What the words call it, and how one is written for a number and a day.
	what, num, day := "condition", `">100"`, `">=2026-01-01"`
	if lookup {
		what, num, day = "key", "5", `"2026-01-01"`
	}
	if v.Kind == formula.KindText && v.Str == "" {
		f.Operator = query.OperatorNotEmpty
		if cond.Op == "=" {
			f.Operator = query.OperatorEmpty
		}
		return f, ""
	}
	switch c.program.Kind(cond.Field) {
	case formula.KindBool:
		if v.Kind != formula.KindBool || (cond.Op != "=" && cond.Op != "<>") {
			return nil, fmt.Sprintf("{%s} is a checkbox, so its %s is TRUE or FALSE", name, what)
		}
		f.Operator = query.OperatorUnchecked
		if v.Bool == (cond.Op == "=") {
			f.Operator = query.OperatorChecked
		}
	case formula.KindNumber:
		if v.Kind != formula.KindNumber {
			return nil, fmt.Sprintf("{%s} holds numbers, so its %s is a number, like %s", name, what, num)
		}
		n := v.Num
		f.Operator = map[string]string{"=": query.OperatorIs, "<>": query.OperatorIsNot, ">": query.OperatorGt, ">=": query.OperatorGte, "<": query.OperatorLt, "<=": query.OperatorLte}[cond.Op]
		f.Values = []query.Value{{Number: &n}}
	case formula.KindDate:
		if v.Kind != formula.KindText {
			return nil, fmt.Sprintf("{%s} holds dates, so its %s is a day, like %s", name, what, day)
		}
		f.Operator = map[string]string{"=": query.OperatorIs, "<>": query.OperatorIsNot, ">": query.OperatorAfter, ">=": query.OperatorOnOrAfter, "<": query.OperatorBefore, "<=": query.OperatorOnOrBefore}[cond.Op]
		f.Values = []query.Value{{Text: v.Str}}
	default:
		if cond.Op != "=" && cond.Op != "<>" {
			return nil, fmt.Sprintf(`{%s} holds text, so its condition is what it says, like "Done" or "<>Lost"`, name)
		}
		f.Operator = query.OperatorIs
		if cond.Op == "<>" {
			f.Operator = query.OperatorIsNot
		}
		f.Values = []query.Value{{Text: v.Text()}}
	}
	return f, ""
}
