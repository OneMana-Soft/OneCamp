package formula

// A spreadsheet's text and date functions beyond Airtable's (claude-sheets-03,
// toward Google Sheets' list). Text is charged by the bytes a function goes
// through (scan) or changes a character at a time (slow), as UPPER is; a
// date function its fixed dateCost, as YEAR is.

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func init() {
	register(map[string]*function{
		"PROPER":    {min: 1, max: 1, result: KindText, eager: fnProper},
		"TEXTJOIN":  {min: 3, max: -1, result: KindText, eager: fnTextJoin},
		"SPLIT":     {min: 2, max: 4, result: KindText, eager: fnSplit},
		"EXACT":     {min: 2, max: 2, result: KindBool, eager: fnExact},
		"CHAR":      {min: 1, max: 1, result: KindText, eager: fnChar},
		"CODE":      {min: 1, max: 1, result: KindNumber, eager: fnCode},
		"CLEAN":     {min: 1, max: 1, result: KindText, eager: fnClean},
		"ISNUMBER":  {min: 1, max: 1, result: KindBool, takesErrors: true, eager: isKind(KindNumber)},
		"ISTEXT":    {min: 1, max: 1, result: KindBool, takesErrors: true, eager: isKind(KindText)},
		"ISLOGICAL": {min: 1, max: 1, result: KindBool, takesErrors: true, eager: isKind(KindBool)},
		"ISDATE":    {min: 1, max: 1, result: KindBool, takesErrors: true, eager: isKind(KindDate)},

		"DATE":       {min: 3, max: 3, result: KindDate, cost: dateCost, eager: fnDate},
		"EDATE":      {min: 2, max: 2, result: KindDate, cost: dateCost, eager: fnEdate},
		"EOMONTH":    {min: 2, max: 2, result: KindDate, cost: dateCost, eager: fnEomonth},
		"DAYS":       {min: 2, max: 2, result: KindNumber, cost: dateCost, eager: fnDays},
		"QUARTER":    {min: 1, max: 1, result: KindNumber, cost: dateCost, eager: datePart("QUARTER", func(t time.Time) int { return (int(t.Month())-1)/3 + 1 })},
		"ISOWEEKNUM": {min: 1, max: 1, result: KindNumber, cost: dateCost, eager: datePart("ISOWEEKNUM", func(t time.Time) int { _, w := t.ISOWeek(); return w })},
	})
}

// PROPER(text) starts each word with a capital and lowers the rest; a word
// starts after anything that isn't a letter, as a spreadsheet's does.
func fnProper(e *env, a []Value) Value {
	s := a[0].Text()
	e.slow(2 * len(s)) // a rune at a time: twice UPPER's work (measured)
	var b strings.Builder
	b.Grow(len(s))
	inWord := false
	for _, r := range s {
		switch {
		case !unicode.IsLetter(r):
			inWord = false
		case inWord:
			r = unicode.ToLower(r)
		default:
			r, inWord = unicode.ToTitle(r), true
		}
		b.WriteRune(r)
	}
	return Text(b.String())
}

// TEXTJOIN(separator, skip empty, a, b, …) joins its values, a list's one by
// one, with the separator, leaving out empty ones when skip empty is true.
func fnTextJoin(e *env, a []Value) Value {
	sep, skip := a[0].Text(), e.truthy(a[1])
	var b strings.Builder
	first := true
	for _, v := range a[2:] {
		items := []Value{v} // a blank on its own is an empty part
		if v.list != nil {
			items = listOf(e, v)
		}
		for _, it := range items {
			s := it.Text()
			if skip && s == "" {
				continue
			}
			if !first {
				b.WriteString(sep)
			}
			first = false
			b.WriteString(s)
			e.spend(2) // an item's text, and its place in the join
			if b.Len() > 4*maxText {
				return tooLong()
			}
		}
	}
	e.scan(b.Len())
	return textResult(b.String(), maxText)
}

// SPLIT(text, delimiter, [by each], [skip empty]) is the text's parts as a
// list. As a spreadsheet's: each character of the delimiter splits it unless
// by each is FALSE, and empty parts are left out unless skip empty is FALSE.
func fnSplit(e *env, a []Value) Value {
	s, delim := a[0].Text(), a[1].Text()
	each, skip := true, true
	if len(a) > 2 {
		each = e.truthy(a[2])
	}
	if len(a) > 3 {
		skip = e.truthy(a[3])
	}
	if delim == "" {
		return Error("SPLIT needs something to split at")
	}
	e.slow(len(s))
	parts := strings.Split(s, delim)
	if each {
		parts = splitEach(s, delim)
	}
	items := make([]Value, 0, len(parts))
	for _, p := range parts {
		if skip && p == "" {
			continue
		}
		items = append(items, Text(p))
	}
	return built(e, items)
}

// splitEach splits s at each of delim's characters, keeping empty parts.
func splitEach(s, delim string) []string {
	var out []string
	start := 0
	for i, r := range s {
		if strings.ContainsRune(delim, r) {
			out = append(out, s[start:i])
			start = i + utf8.RuneLen(r)
		}
	}
	return append(out, s[start:])
}

// EXACT(a, b) is whether two texts are the same, case and all.
func fnExact(e *env, a []Value) Value {
	x, y := a[0].Text(), a[1].Text()
	e.scan(min(len(x), len(y)))
	return Bool(x == y)
}

// CHAR(n) is the character numbered n in Unicode: CHAR(65) is "A".
func fnChar(_ *env, a []Value) Value {
	x, bad, ok := num("CHAR", a[0])
	if !ok {
		return bad
	}
	r := rune(math.Trunc(x))
	if x < 1 || x > unicode.MaxRune || !utf8.ValidRune(r) {
		return Error(fmt.Sprintf("CHAR needs a character's number, from 1 to %d", unicode.MaxRune))
	}
	return Text(string(r))
}

// CODE(text) is the number in Unicode of the text's first character.
func fnCode(_ *env, a []Value) Value {
	r, size := utf8.DecodeRuneInString(a[0].Text())
	if size == 0 {
		return Error("CODE needs a character")
	}
	return Number(float64(r))
}

// CLEAN(text) is the text without the characters that don't print (those
// numbered below 32: tabs, line breaks and the like).
func fnClean(e *env, a []Value) Value {
	s := a[0].Text()
	e.slow(2 * len(s)) // a rune at a time: twice UPPER's work (measured)
	return Text(strings.Map(func(r rune) rune {
		if r < 32 {
			return -1
		}
		return r
	}, s))
}

// isKind is ISNUMBER, ISTEXT, ISLOGICAL or ISDATE: whether a value is a
// number, text (a list's text too), a yes/no or a date. An error is none.
func isKind(k Kind) func(*env, []Value) Value {
	return func(_ *env, a []Value) Value { return Bool(a[0].Kind == k) }
}

// DATE(year, month, day) is that day; a month or day past its end runs on,
// as a spreadsheet's does: DATE(2026, 13, 1) is 1 January 2027.
func fnDate(_ *env, a []Value) Value {
	var n [3]float64
	for i := range n {
		f, bad, ok := num("DATE", a[i])
		if !ok {
			return bad
		}
		n[i] = math.Trunc(f)
	}
	if n[0] < 1 || n[0] > 9999 || math.Abs(n[1]) > 120000 || math.Abs(n[2]) > 3650000 {
		return Error("DATE needs a year from 1 to 9999, and a month and day near it")
	}
	return Date(time.Date(int(n[0]), time.Month(n[1]), int(n[2]), 0, 0, 0, 0, time.UTC), true)
}

// monthsArg reads a date and a count of months for EDATE and EOMONTH.
func monthsArg(e *env, name string, a []Value) (Value, int, Value, bool) {
	d, bad, ok := date(e, name, a[0])
	if !ok {
		return Value{}, 0, bad, false
	}
	n, bad, ok := num(name, a[1])
	if !ok {
		return Value{}, 0, bad, false
	}
	if math.Abs(n) > 120000 {
		return Value{}, 0, Error(name + " moves a date at most 120,000 months"), false
	}
	return d, int(n), Value{}, true
}

// EDATE(date, months) is the date that many months on (back, when months is
// below 0), on the same day of the month or the month's last.
func fnEdate(e *env, a []Value) Value {
	if a[0].Kind == KindBlank {
		return Blank()
	}
	d, n, bad, ok := monthsArg(e, "EDATE", a)
	if !ok {
		return bad
	}
	return Date(addMonths(d.Time, n), d.Day)
}

// EOMONTH(date, months) is the last day of the month that many months on.
func fnEomonth(e *env, a []Value) Value {
	if a[0].Kind == KindBlank {
		return Blank()
	}
	d, n, bad, ok := monthsArg(e, "EOMONTH", a)
	if !ok {
		return bad
	}
	t := calendar(e, d)
	first := addMonths(time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC), n)
	return Date(first.AddDate(0, 1, -1), true)
}

// DAYS(end, start) is the whole days from start to end, as a spreadsheet
// orders them; below 0 when end comes first.
func fnDays(e *env, a []Value) Value {
	if a[0].Kind == KindBlank || a[1].Kind == KindBlank {
		return Blank()
	}
	end, bad, ok := date(e, "DAYS", a[0])
	if !ok {
		return bad
	}
	start, bad, ok := date(e, "DAYS", a[1])
	if !ok {
		return bad
	}
	return Number(math.Trunc(daysBetween(start, end)))
}
