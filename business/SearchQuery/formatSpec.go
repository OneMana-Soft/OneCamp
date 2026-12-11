package business

// Format: a built spec written back as text for the person reading it
// (design/QUERY_STACK_CONTRACT.md §4.8): current field names, and names for
// what values point at read again as that person, so a saved view shared with
// someone never shows them the names its owner saw. A value they may not see
// is written as (hidden); the compilers leave it out for them anyway.
//
// One path: ForReader first makes the spec as the reader reads it (each value
// that points at something relabelled as they read it, or (hidden) with no
// id), then writes that same spec as text, so a spec and its text sent to a
// reader can never disagree, and neither carries what its saver saw.
//
// The spec becomes a syntax tree, which the canonical formatter writes, so a
// formatted spec reads back as the same spec.

import (
	"context"
	"strconv"
	"strings"

	querySpec "github.com/akashc777/OneCamp/business/QuerySpec"
)

// hidden is a value the reader may not see.
const hidden = "(hidden)"

// hiddenValue is a value the reader may not see, as ForReader gives it: the
// word, and nothing of what it pointed at.
var hiddenValue = querySpec.Value{Label: hidden}

// Format is spec as text for who: ForReader's text.
func Format(ctx context.Context, who Asker, spec querySpec.Spec) string {
	_, text := ForReader(ctx, who, spec)
	return text
}

// ForReader is spec as who reads it, and its text, written from that same
// spec: every value that points at something carries its label as who reads
// it now, and one they may not see is (hidden), with no id; a list's field
// they may not see is (hidden) too. What a saved search shows its reader is
// only this, never the labels or ids its saver's tree keeps; it still runs as
// kept, inside the reader's own reach. spec itself is never changed.
func ForReader(ctx context.Context, who Asker, spec querySpec.Spec) (querySpec.Spec, string) {
	fm := &formatter{ctx: ctx, who: who, scope: spec.Scope}
	if provider, ok := Fields.scopeFields(spec.Scope.Kind); ok {
		fm.custom, _ = provider.Fields(ctx, who, spec.Scope)
	}
	shown := spec
	if spec.Filter != nil {
		f := fm.shown(*spec.Filter)
		shown.Filter = &f
	}
	if spec.Sorts != nil {
		shown.Sorts = make([]querySpec.Sort, len(spec.Sorts))
		for i, s := range spec.Sorts {
			s.Field = fm.shownField(s.Field)
			shown.Sorts[i] = s
		}
	}
	return shown, fm.text(shown)
}

// text is a spec ForReader made, as text.
func (fm *formatter) text(spec querySpec.Spec) string {
	var syn Syntax
	if spec.Filter != nil {
		syn.Root = fm.node(*spec.Filter)
	}
	for _, s := range spec.Sorts {
		f, name, quoted := fm.field(s.Field)
		if f == nil {
			name, quoted = s.Field, true
		}
		syn.Sorts = append(syn.Sorts, SortKey{Field: name, Quoted: quoted, Desc: s.Desc})
	}
	return syn.String()
}

type formatter struct {
	ctx    context.Context
	who    Asker
	scope  querySpec.Scope
	custom []Field
}

// field is the field an id names, and how to type it.
func (fm *formatter) field(id string) (*Field, string, bool) {
	if strings.HasPrefix(id, "field:") {
		for i := range fm.custom {
			if fm.custom[i].id() == id {
				return &fm.custom[i], fm.custom[i].Name, true
			}
		}
		return nil, hidden, true
	}
	if f, ok := Fields.lookup(id); ok {
		return &f, f.Name, false
	}
	return nil, id, false
}

// shownField is a field's id as the reader reads it: a list's own field they
// may not see is (hidden); every other id is the registry's, the same for all.
func (fm *formatter) shownField(id string) string {
	if f, _, _ := fm.field(id); f == nil && strings.HasPrefix(id, "field:") {
		return hidden
	}
	return id
}

// shown is a condition (or a group of them) as the reader reads it, built
// anew, so the spec it came from is left as it was. Every value of a field
// the reader may not see is hidden too.
func (fm *formatter) shown(f querySpec.Filter) querySpec.Filter {
	if f.Filters != nil {
		kids := make([]querySpec.Filter, len(f.Filters))
		for i, g := range f.Filters {
			kids[i] = fm.shown(g)
		}
		f.Filters = kids
	}
	f.Field = fm.shownField(f.Field)
	if f.Values != nil {
		field, _, _ := fm.field(f.Field)
		vs := make([]querySpec.Value, len(f.Values))
		for i, v := range f.Values {
			vs[i] = hiddenValue
			if f.Field != hidden {
				vs[i] = fm.shownValue(field, v)
			}
		}
		f.Values = vs
	}
	return f
}

// shownValue is a value as the reader reads it: one that points at something
// carries its label as they read it now, or, when they may not see it,
// becomes hiddenValue. Any other value is the same for every reader.
func (fm *formatter) shownValue(f *Field, v querySpec.Value) querySpec.Value {
	if v.ID == "" {
		return v
	}
	if f != nil && f.Label != nil {
		if label, ok := f.Label(fm.ctx, fm.who, fm.scope, v); ok && label != "" {
			v.Label = label
			return v
		}
	}
	return hiddenValue
}

// valueTexts are a shown condition's values as text.
func valueTexts(vs []querySpec.Value) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, valueText(v))
	}
	return out
}

// valueText is a shown value as text: one that points at something (or did,
// and is hidden from the reader) is its label.
func valueText(v querySpec.Value) string {
	switch {
	case v.ID != "" || v == hiddenValue:
		return v.Label
	case v.Number != nil:
		return strconv.FormatFloat(*v.Number, 'f', -1, 64)
	case v.Relative != "":
		return relativeText(v)
	case v.Text == querySpec.Me:
		return "me"
	}
	return v.Text
}

// relativeText is a relative date as it's typed.
func relativeText(v querySpec.Value) string {
	n := strconv.Itoa(v.N)
	switch v.Relative {
	case querySpec.RelativeDaysAgo:
		return "-" + n + "d"
	case querySpec.RelativeDaysFromNow:
		return "+" + n + "d"
	case querySpec.RelativeMonthsAgo:
		return "-" + n + "m"
	case querySpec.RelativeMonthsFromNow:
		return "+" + n + "m"
	case querySpec.RelativeYearsAgo:
		return "-" + n + "y"
	case querySpec.RelativeYearsFromNow:
		return "+" + n + "y"
	case querySpec.RelativePastDays:
		return "past_" + n + "_days"
	case querySpec.RelativeNextDays:
		return "next_" + n + "_days"
	case querySpec.RelativeWeekday:
		if v.N >= 1 && v.N <= 7 {
			return weekdayNames[v.N-1]
		}
	case querySpec.RelativeMonthName:
		if v.N >= 1 && v.N <= 12 {
			return monthNames[v.N-1]
		}
	}
	return v.Relative
}

var (
	weekdayNames = [7]string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}
	monthNames   = [12]string{"january", "february", "march", "april", "may", "june", "july", "august", "september", "october", "november", "december"}
)

// The symbols an operator is written with, by form.
var modSymbols = map[string]string{
	querySpec.OperatorIs: SymModifier, querySpec.OperatorContains: SymModifier, querySpec.OperatorIn: SymModifier,
	querySpec.OperatorWithin: SymModifier, querySpec.OperatorStatusGroupIs: SymModifier, querySpec.OperatorAllOf: SymModifier,
	querySpec.OperatorLt: SymLt, querySpec.OperatorLte: SymLe, querySpec.OperatorGt: SymGt, querySpec.OperatorGte: SymGe,
	querySpec.OperatorBefore: SymLt, querySpec.OperatorOnOrBefore: SymLe, querySpec.OperatorAfter: SymGt, querySpec.OperatorOnOrAfter: SymGe,
	querySpec.OperatorIsNot: SymNe, querySpec.OperatorNotIn: SymNe,
}

var cmpSymbols = map[string]string{
	querySpec.OperatorIs: SymEq, querySpec.OperatorWithin: SymEq, querySpec.OperatorStatusGroupIs: SymEq,
	querySpec.OperatorIsNot: SymNe, querySpec.OperatorContains: SymContains, querySpec.OperatorNotContains: SymNotContains,
	querySpec.OperatorTitleContains: SymContains, querySpec.OperatorNameContains: SymContains,
	querySpec.OperatorLt: SymLt, querySpec.OperatorLte: SymLe, querySpec.OperatorGt: SymGt, querySpec.OperatorGte: SymGe,
	querySpec.OperatorBefore: SymLt, querySpec.OperatorOnOrBefore: SymLe, querySpec.OperatorAfter: SymGt, querySpec.OperatorOnOrAfter: SymGe,
}

func (fm *formatter) node(f querySpec.Filter) *Node {
	if f.Op != "" {
		kids := make([]*Node, 0, len(f.Filters))
		for _, g := range f.Filters {
			if n := fm.node(g); n != nil {
				kids = append(kids, n)
			}
		}
		if len(kids) == 0 {
			return nil
		}
		if f.Op == querySpec.OpNot {
			return &Node{Kind: NodeNot, Children: kids[:1]}
		}
		if len(kids) == 1 {
			return kids[0]
		}
		return &Node{Kind: f.Op, Children: kids}
	}
	_, name, quoted := fm.field(f.Field)
	values := valueTexts(f.Values)
	if f.Field == "text" && len(values) == 1 && (f.Operator == querySpec.OperatorContains || f.Operator == querySpec.OperatorNotContains) {
		word := &Node{Kind: NodeWord, Text: values[0]}
		if needsQuote(values[0]) || Parse(values[0]).Root == nil || Parse(values[0]).Root.Kind != NodeWord {
			word = &Node{Kind: NodePhrase, Text: values[0]}
		}
		if f.Operator == querySpec.OperatorNotContains {
			return &Node{Kind: NodeNot, Children: []*Node{word}}
		}
		return word
	}
	clause := func(op string, vs []string, list bool) *Node {
		return &Node{Kind: NodeClause, Field: name, Quoted: quoted, Form: f.Form, Op: op, Values: vs, List: list}
	}
	switch f.Operator {
	case querySpec.OperatorEmpty:
		return &Node{Kind: NodeClause, Field: name, Quoted: quoted, Form: querySpec.FormCompare, Op: SymEmpty}
	case querySpec.OperatorNotEmpty:
		return &Node{Kind: NodeClause, Field: name, Quoted: quoted, Form: querySpec.FormCompare, Op: SymNotEmpty}
	case querySpec.OperatorChecked, querySpec.OperatorUnchecked:
		yes := "yes"
		if f.Operator == querySpec.OperatorUnchecked {
			yes = "no"
		}
		if f.Form == querySpec.FormModifier {
			return clause(SymModifier, []string{yes}, false)
		}
		return clause(SymEq, []string{yes}, false)
	case querySpec.OperatorStartsWith, querySpec.OperatorEndsWith:
		v := values[0] + "*"
		if f.Operator == querySpec.OperatorEndsWith {
			v = "*" + values[0]
		}
		if f.Form == querySpec.FormModifier {
			return clause(SymModifier, []string{v}, false)
		}
		return clause(SymEq, []string{v}, false)
	case querySpec.OperatorBetween:
		v := strings.Join(values, "..")
		if f.Form == querySpec.FormModifier {
			return clause(SymModifier, []string{v}, false)
		}
		return clause(SymEq, []string{v}, false)
	case querySpec.OperatorIsExactly:
		return &Node{Kind: NodeClause, Field: name, Quoted: quoted, Form: querySpec.FormCompare, Op: SymEq, Values: values, List: true}
	}
	if f.Form == querySpec.FormModifier {
		sym, ok := modSymbols[f.Operator]
		if !ok {
			sym = SymModifier
		}
		negated := f.Operator == querySpec.OperatorIsNot || f.Operator == querySpec.OperatorNotIn || f.Operator == querySpec.OperatorNotContains
		if negated {
			sym = SymModifier
		}
		// Several values are the modifier repeated, which reads back as any of
		// them (all of them, for all_of), or as none of them when negated.
		var kids []*Node
		for _, v := range values {
			c := clause(sym, []string{v}, false)
			if negated {
				kids = append(kids, &Node{Kind: NodeNot, Children: []*Node{c}})
			} else {
				kids = append(kids, c)
			}
		}
		if len(kids) == 1 {
			return kids[0]
		}
		return &Node{Kind: NodeAnd, Children: kids}
	}
	switch f.Operator {
	case querySpec.OperatorIn:
		return clause(SymIn, values, true)
	case querySpec.OperatorNotIn:
		return clause(SymNotIn, values, true)
	case querySpec.OperatorAllOf:
		var kids []*Node
		for _, v := range values {
			kids = append(kids, clause(SymEq, []string{v}, false))
		}
		if len(kids) == 1 {
			return kids[0]
		}
		return &Node{Kind: NodeAnd, Children: kids}
	}
	if len(values) > 1 {
		op := SymIn
		if f.Operator == querySpec.OperatorIsNot {
			op = SymNotIn
		}
		return clause(op, values, true)
	}
	sym, ok := cmpSymbols[f.Operator]
	if !ok {
		sym = SymEq
	}
	return clause(sym, values, false)
}
