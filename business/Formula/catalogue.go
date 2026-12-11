package formula

import "sort"

// Signature is one function as the evaluator knows it: its name, how many
// values it takes and what it gives, in words. Read from the one registry
// (functions), so what describes the functions elsewhere (the AI's help in
// writing a formula, business/DataTable formulaAssist.go) can't drift from
// what runs.
type Signature struct {
	Name string
	// Takes is how many values, as an arity error says it: "2 to 3 values".
	Takes string
	// Gives is the kind it gives ("number", "text", "date", "checkbox"),
	// "what its branches give" for IF, IFS and SWITCH, or "" when it depends
	// on what it reads (BLANK, CURRENT).
	Gives string
}

// Signatures is every function, by name.
func Signatures() []Signature {
	out := make([]Signature, 0, len(functions))
	for name, f := range functions {
		s := Signature{Name: name, Takes: f.arity()}
		switch {
		case f.branches != nil:
			s.Gives = "what its branches give"
		case f.result != KindBlank:
			s.Gives = f.result.Name()
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
