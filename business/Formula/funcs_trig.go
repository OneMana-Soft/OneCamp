package formula

// A spreadsheet's trigonometry and whole-number arithmetic (claude-sheets-03,
// toward Google Sheets' list). Each works on one or two numbers in a few
// nanoseconds, so a call costs what any part of a formula does (a step);
// FACT and GCD, which loop, are bounded by their numbers (170 at most, and
// Euclid's steps), as BenchmarkSheetsFunctions measures.

import (
	"fmt"
	"math"
)

func init() {
	register(map[string]*function{
		"SIN":      {min: 1, max: 1, result: KindNumber, eager: numeric1("SIN", math.Sin)},
		"COS":      {min: 1, max: 1, result: KindNumber, eager: numeric1("COS", math.Cos)},
		"TAN":      {min: 1, max: 1, result: KindNumber, eager: numeric1("TAN", math.Tan)},
		"ASIN":     {min: 1, max: 1, result: KindNumber, eager: numeric1("ASIN", math.Asin)},
		"ACOS":     {min: 1, max: 1, result: KindNumber, eager: numeric1("ACOS", math.Acos)},
		"ATAN":     {min: 1, max: 1, result: KindNumber, eager: numeric1("ATAN", math.Atan)},
		"SINH":     {min: 1, max: 1, result: KindNumber, eager: numeric1("SINH", math.Sinh)},
		"COSH":     {min: 1, max: 1, result: KindNumber, eager: numeric1("COSH", math.Cosh)},
		"TANH":     {min: 1, max: 1, result: KindNumber, eager: numeric1("TANH", math.Tanh)},
		"DEGREES":  {min: 1, max: 1, result: KindNumber, eager: numeric1("DEGREES", func(x float64) float64 { return x * 180 / math.Pi })},
		"RADIANS":  {min: 1, max: 1, result: KindNumber, eager: numeric1("RADIANS", func(x float64) float64 { return x * math.Pi / 180 })},
		"LOG10":    {min: 1, max: 1, result: KindNumber, eager: fnLog10},
		"ATAN2":    {min: 2, max: 2, result: KindNumber, eager: fnAtan2},
		"TRUNC":    {min: 1, max: 2, result: KindNumber, eager: fnTrunc},
		"QUOTIENT": {min: 2, max: 2, result: KindNumber, eager: fnQuotient},
		"MROUND":   {min: 2, max: 2, result: KindNumber, eager: fnMround},
		"FACT":     {min: 1, max: 1, result: KindNumber, eager: fnFact},
		"GCD":      {min: 1, max: -1, result: KindNumber, eager: wholes("GCD", gcd)},
		"LCM":      {min: 1, max: -1, result: KindNumber, eager: wholes("LCM", lcm)},
		"ISEVEN":   {min: 1, max: 1, result: KindBool, eager: parity("ISEVEN", 0)},
		"ISODD":    {min: 1, max: 1, result: KindBool, eager: parity("ISODD", 1)},
	})
}

// two reads a function's two numbers.
func two(name string, a []Value) (float64, float64, Value, bool) {
	x, bad, ok := num(name, a[0])
	if !ok {
		return 0, 0, bad, false
	}
	y, bad, ok := num(name, a[1])
	if !ok {
		return 0, 0, bad, false
	}
	return x, y, Value{}, true
}

// LOG10(number) is the logarithm in base 10.
func fnLog10(_ *env, a []Value) Value {
	x, bad, ok := num("LOG10", a[0])
	if !ok {
		return bad
	}
	if x <= 0 {
		return Error("LOG10 needs a number above 0")
	}
	return Number(math.Log10(x))
}

// ATAN2(x, y) is the angle from the x axis to the point (x, y), in radians,
// as a spreadsheet orders them.
func fnAtan2(_ *env, a []Value) Value {
	x, y, bad, ok := two("ATAN2", a)
	if !ok {
		return bad
	}
	if x == 0 && y == 0 {
		return Error("ATAN2 has no angle for the point (0, 0)")
	}
	return Number(math.Atan2(y, x))
}

// TRUNC(number, [places]) cuts off the digits past places (none when not
// given), toward zero: TRUNC(-2.7) is -2.
func fnTrunc(_ *env, a []Value) Value {
	x, bad, ok := num("TRUNC", a[0])
	if !ok {
		return bad
	}
	places := 0.0
	if len(a) == 2 {
		if places, bad, ok = num("TRUNC", a[1]); !ok {
			return bad
		}
	}
	scale := math.Pow(10, math.Trunc(math.Max(-308, math.Min(308, places))))
	return Number(math.Trunc(tidy(x*scale)) / scale)
}

// QUOTIENT(a, b) is how many whole times b goes into a, toward zero.
func fnQuotient(_ *env, a []Value) Value {
	x, y, bad, ok := two("QUOTIENT", a)
	if !ok {
		return bad
	}
	if y == 0 {
		return Error("Divided by zero")
	}
	return Number(math.Trunc(tidy(x / y)))
}

// MROUND(number, multiple) is the nearest multiple, halves away from zero;
// the two have the same sign, as a spreadsheet's do.
func fnMround(_ *env, a []Value) Value {
	x, m, bad, ok := two("MROUND", a)
	if !ok {
		return bad
	}
	if m == 0 {
		return Number(0)
	}
	if (x < 0) != (m < 0) && x != 0 {
		return Error("MROUND's number and multiple have the same sign")
	}
	return Number(math.Round(tidy(x/m)) * m)
}

// FACT(n) is 1 × 2 × … × n of n's whole part; past 170 no number holds it.
func fnFact(e *env, a []Value) Value {
	x, bad, ok := num("FACT", a[0])
	if !ok {
		return bad
	}
	n := math.Trunc(x)
	if n < 0 || n > 170 {
		return Error("FACT needs a whole number from 0 to 170")
	}
	e.spend(int(n) / 8)
	f := 1.0
	for i := 2.0; i <= n; i++ {
		f *= i
	}
	return Number(f)
}

// wholes is GCD or LCM: of the whole parts of its numbers, a list's one by
// one, none below 0 or past 2^53, where a number stops being whole.
func wholes(name string, of func(a, b uint64) (uint64, bool)) func(*env, []Value) Value {
	return func(e *env, a []Value) Value {
		nums, bad, ok := counted(e, name, a)
		if !ok {
			return bad
		}
		var acc uint64
		for i, f := range nums {
			f = math.Trunc(f)
			if f < 0 || f > 1<<53 {
				return Error(fmt.Sprintf("%s needs whole numbers from 0 to 2^53", name))
			}
			if i == 0 {
				acc = uint64(f)
				continue
			}
			e.spend(4) // Euclid's steps: at most about 78 for numbers below 2^53
			if acc, ok = of(acc, uint64(f)); !ok {
				return Error(fmt.Sprintf("%s is past 2^53, where a number stops being whole", name))
			}
		}
		return Number(float64(acc))
	}
}

func gcd(a, b uint64) (uint64, bool) {
	for b != 0 {
		a, b = b, a%b
	}
	return a, true
}

func lcm(a, b uint64) (uint64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	g, _ := gcd(a, b)
	m := a / g * b
	return m, m/b == a/g && m <= 1<<53
}

// parity is ISEVEN or ISODD, of a number's whole part.
func parity(name string, odd float64) func(*env, []Value) Value {
	return func(_ *env, a []Value) Value {
		x, bad, ok := num(name, a[0])
		if !ok {
			return bad
		}
		return Bool(math.Abs(math.Mod(math.Trunc(x), 2)) == odd)
	}
}
