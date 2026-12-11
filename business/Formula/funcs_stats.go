package formula

// A spreadsheet's statistics and its lookups in a list (claude-sheets-03,
// toward Google Sheets' list): each reads numbers one by one, a list's too,
// as SUM does, and is charged a step a number (a sort n log n, as MEDIAN is),
// so a list of thousands costs what reading it does. Measured in
// TestSheetsFunctionsAreCharged and BenchmarkSheetsFunctions.

import (
	"fmt"
	"math"
	"math/bits"
	"sort"
	"strings"
)

func init() {
	register(map[string]*function{
		"PRODUCT":     {min: 1, max: -1, result: KindNumber, eager: fnProduct},
		"SUMSQ":       {min: 1, max: -1, result: KindNumber, eager: fnSumSq},
		"MODE":        {min: 1, max: -1, result: KindNumber, eager: fnMode},
		"STDEV":       {min: 1, max: -1, result: KindNumber, eager: spread("STDEV", true, true)},
		"STDEVP":      {min: 1, max: -1, result: KindNumber, eager: spread("STDEVP", false, true)},
		"VAR":         {min: 1, max: -1, result: KindNumber, eager: spread("VAR", true, false)},
		"VARP":        {min: 1, max: -1, result: KindNumber, eager: spread("VARP", false, false)},
		"LARGE":       {min: 2, max: 2, result: KindNumber, eager: nth("LARGE", true)},
		"SMALL":       {min: 2, max: 2, result: KindNumber, eager: nth("SMALL", false)},
		"PERCENTILE":  {min: 2, max: 2, result: KindNumber, eager: fnPercentile},
		"QUARTILE":    {min: 2, max: 2, result: KindNumber, eager: fnQuartile},
		"RANK":        {min: 2, max: 3, result: KindNumber, eager: fnRank},
		"SUMPRODUCT":  {min: 1, max: -1, result: KindNumber, eager: fnSumProduct},
		"COUNTUNIQUE": {min: 1, max: -1, result: KindNumber, eager: fnCountUnique},
		"INDEX":       {min: 2, max: 2, result: KindText, eager: fnIndex},
		"MATCH":       {min: 2, max: 3, result: KindNumber, eager: fnMatch},
		"XLOOKUP":     {min: 3, max: 4, result: KindText, eager: fnXlookup},
	})
}

// counted is numbersOf, charged a step a number.
func counted(e *env, name string, a []Value) ([]float64, Value, bool) {
	nums, bad, ok := numbersOf(name, a)
	e.spend(len(nums))
	return nums, bad, ok
}

// sorted is nums in order, charged as a sort compares: a step a number for
// each halving.
func sorted(e *env, nums []float64) []float64 {
	e.spend(len(nums) * bits.Len(uint(len(nums))))
	sort.Float64s(nums)
	return nums
}

// PRODUCT(a, b, …) multiplies its numbers, a list's one by one.
func fnProduct(e *env, a []Value) Value {
	nums, bad, ok := counted(e, "PRODUCT", a)
	if !ok {
		return bad
	}
	if len(nums) == 0 {
		return Number(0)
	}
	p := 1.0
	for _, f := range nums {
		p *= f
	}
	return Number(p)
}

// SUMSQ(a, b, …) adds up the squares of its numbers.
func fnSumSq(e *env, a []Value) Value {
	nums, bad, ok := counted(e, "SUMSQ", a)
	if !ok {
		return bad
	}
	total := 0.0
	for _, f := range nums {
		total += f * f
	}
	return Number(total)
}

// MODE(a, b, …) is the number that comes most often, the first of those
// that tie; an error when none comes twice, as a spreadsheet's.
func fnMode(e *env, a []Value) Value {
	nums, bad, ok := counted(e, "MODE", a)
	if !ok {
		return bad
	}
	e.spend(40 * len(nums)) // a count of each, about 2 µs a number
	seen := make(map[float64]int, len(nums))
	best, most := 0.0, 1
	for _, f := range nums {
		seen[f]++
		if n := seen[f]; n > most {
			best, most = f, n
		}
	}
	if most < 2 {
		return Error("MODE needs a number that comes more than once")
	}
	return Number(best)
}

// spread is STDEV, STDEVP, VAR or VARP: the variance of the numbers, of a
// sample (n - 1) or of them all, or its square root.
func spread(name string, sample, root bool) func(*env, []Value) Value {
	return func(e *env, a []Value) Value {
		nums, bad, ok := counted(e, name, a)
		if !ok {
			return bad
		}
		n := float64(len(nums))
		if sample && n < 2 {
			return Error(name + " needs at least two numbers")
		}
		if n == 0 {
			return Error(name + " needs a number")
		}
		mean := 0.0
		for _, f := range nums {
			mean += f
		}
		mean /= n
		sq := 0.0
		for _, f := range nums {
			sq += (f - mean) * (f - mean)
		}
		if sample {
			n--
		}
		if root {
			return Number(math.Sqrt(sq / n))
		}
		return Number(sq / n)
	}
}

// listAndNumber reads a list of numbers and a number after it (LARGE's k,
// PERCENTILE's p), the list sorted.
func listAndNumber(e *env, name string, a []Value) ([]float64, float64, Value, bool) {
	nums, bad, ok := counted(e, name, a[:1])
	if !ok {
		return nil, 0, bad, false
	}
	x, bad, ok := num(name, a[1])
	if !ok {
		return nil, 0, bad, false
	}
	if len(nums) == 0 {
		return nil, 0, Error(name + " needs a list of numbers"), false
	}
	return sorted(e, nums), x, Value{}, true
}

// nth is LARGE(list, k) or SMALL(list, k): the k-th largest or smallest.
func nth(name string, largest bool) func(*env, []Value) Value {
	return func(e *env, a []Value) Value {
		nums, k, bad, ok := listAndNumber(e, name, a)
		if !ok {
			return bad
		}
		i := int(k)
		if float64(i) != k || i < 1 || i > len(nums) {
			return Error(fmt.Sprintf("%s's place is a whole number from 1 to %d, how many numbers there are", name, len(nums)))
		}
		if largest {
			return Number(nums[len(nums)-i])
		}
		return Number(nums[i-1])
	}
}

// percentile is the p-th fraction through sorted nums, between the two
// nearest when it falls between them (a spreadsheet's PERCENTILE.INC).
func percentile(nums []float64, p float64) float64 {
	at := p * float64(len(nums)-1)
	lo := math.Floor(at)
	if int(lo) >= len(nums)-1 {
		return nums[len(nums)-1]
	}
	return nums[int(lo)] + (at-lo)*(nums[int(lo)+1]-nums[int(lo)])
}

// PERCENTILE(list, p) is the value p (0 to 1) of the way through the list.
func fnPercentile(e *env, a []Value) Value {
	nums, p, bad, ok := listAndNumber(e, "PERCENTILE", a)
	if !ok {
		return bad
	}
	if p < 0 || p > 1 {
		return Error("PERCENTILE's fraction is from 0 to 1, like 0.9")
	}
	return Number(percentile(nums, p))
}

// QUARTILE(list, q) is the q-th quarter mark (0 to 4): 2 is the median.
func fnQuartile(e *env, a []Value) Value {
	nums, q, bad, ok := listAndNumber(e, "QUARTILE", a)
	if !ok {
		return bad
	}
	if q != math.Trunc(q) || q < 0 || q > 4 {
		return Error("QUARTILE's quarter is 0, 1, 2, 3 or 4")
	}
	return Number(percentile(nums, q/4))
}

// RANK(value, list, [ascending]) is value's place in the list, the largest
// first (1), or the smallest first when ascending is true; equal numbers
// share a place. An error when the list hasn't got it.
func fnRank(e *env, a []Value) Value {
	x, bad, ok := num("RANK", a[0])
	if !ok {
		return bad
	}
	nums, bad, ok := counted(e, "RANK", a[1:2])
	if !ok {
		return bad
	}
	up := len(a) == 3 && e.truthy(a[2])
	e.spend(len(nums)) // each compared with value
	place, found := 1, false
	for _, f := range nums {
		switch {
		case tidy(f) == tidy(x):
			found = true
		case (f > x) != up:
			place++
		}
	}
	if !found {
		return Error(fmt.Sprintf("RANK's list hasn't got %s", FormatNumber(x)))
	}
	return Number(float64(place))
}

// SUMPRODUCT(list, list, …) multiplies the lists item by item and adds up
// the products; a blank item is 0. The lists are as long as each other.
func fnSumProduct(e *env, a []Value) Value {
	lists := make([][]Value, len(a))
	for i, v := range a {
		lists[i] = listOf(e, v)
		if len(lists[i]) != len(lists[0]) {
			return Error("SUMPRODUCT's lists have as many items as each other")
		}
	}
	total := 0.0
	for j := range lists[0] {
		p := 1.0
		for _, l := range lists {
			if l[j].Kind == KindBlank {
				p = 0
				continue
			}
			f, bad, ok := num("SUMPRODUCT", l[j])
			if !ok {
				return bad
			}
			p *= f
		}
		total += p
	}
	return Number(total)
}

// COUNTUNIQUE(a, b, …) counts the different values, a list's one by one,
// leaving out blanks; text compares ignoring case, as ARRAYUNIQUE's does.
func fnCountUnique(e *env, a []Value) Value {
	seen := map[string]bool{}
	for _, v := range a {
		items := listOf(e, v)
		e.spend(40 * len(items)) // a set of them, about 2 µs an item
		for _, it := range items {
			if it.Kind == KindBlank {
				continue
			}
			key := strings.ToLower(it.Text())
			e.slow(len(key))
			seen[key] = true
		}
	}
	return Number(float64(len(seen)))
}

// INDEX(list, n) is the list's n-th item, the first being 1.
func fnIndex(e *env, a []Value) Value {
	items := listOf(e, a[0])
	n, bad, ok := num("INDEX", a[1])
	if !ok {
		return bad
	}
	i := int(n)
	if float64(i) != n || i < 1 || i > len(items) {
		return Error(fmt.Sprintf("INDEX's place is a whole number from 1 to %d, how many items the list has", len(items)))
	}
	return items[i-1]
}

// find is the place of the first item equal to key (as = compares), or -1.
func find(e *env, key Value, items []Value) int {
	for i, it := range items {
		if compare(e, key, it) == 0 && (it.Kind != KindBlank || key.Kind == KindBlank) {
			return i
		}
	}
	return -1
}

// MATCH(key, list, [0]) is the place of the list's first item equal to key,
// the first being 1: an exact match, a spreadsheet's MATCH with 0.
func fnMatch(e *env, a []Value) Value {
	if len(a) == 3 {
		if t, ok := a[2].number(); !ok || t != 0 {
			return Error("MATCH finds an item equal to the key: its third value is 0, or leave it out")
		}
	}
	at := find(e, a[0], listOf(e, a[1]))
	if at < 0 {
		return Error(fmt.Sprintf("MATCH found no item equal to %q", clip(a[0].Text())))
	}
	return Number(float64(at + 1))
}

// XLOOKUP(key, keys, values, [missing]) is the item of values at the place
// of the first of keys equal to key, or missing when none is (an error when
// it isn't given). {Vendor}.{Name} and {Vendor}.{Amount} are such lists, in
// the same order; a table's own columns are LOOKUP's (ALL).
func fnXlookup(e *env, a []Value) Value {
	keys, values := listOf(e, a[1]), listOf(e, a[2])
	if len(keys) != len(values) {
		return Error("XLOOKUP's keys and values are lists as long as each other")
	}
	if at := find(e, a[0], keys); at >= 0 {
		return values[at]
	}
	if len(a) == 4 {
		return a[3]
	}
	return Error(fmt.Sprintf("XLOOKUP found no key equal to %q", clip(a[0].Text())))
}
