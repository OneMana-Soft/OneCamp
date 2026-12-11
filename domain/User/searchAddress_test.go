package domain

import "testing"

// A people search finds a member by their address only when the term is the
// whole address (V-1460): part of one finds nobody by it, and a handle typed
// with its @ is a handle.
func TestOnlyAWholeAddressSearchesByAddress(t *testing.T) {
	for term, want := range map[string]string{
		"ana@example.test":          "ana@example.test",
		"Ana.Rivera@Example.TEST":   "ana.rivera@example.test", // any case, matched lower-cased
		"qa+ops@north.example.test": "qa+ops@north.example.test",
		"ana":                       "", // the local part alone
		"ana@":                      "", // no domain
		"ana@example":               "", // a domain without a dot
		"ana@example.t":             "", // the address minus its last letters
		"@ana":                      "", // a handle as typed in a mention
		"@ana.rivera":               "", // a handle with a full stop
		"@example.test":             "", // no local part
		"ana rivera@example.test":   "", // a space
		"ana@example .test":         "", // a space in the domain
		"ana@b@example.test":        "", // two @
		"":                          "",
	} {
		if got := searchAddress(term); got != want {
			t.Errorf("searchAddress(%q) = %q, want %q", term, got, want)
		}
	}
}
