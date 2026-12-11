package business

import (
	"net/http"
	"strings"
	"testing"
	"time"

	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	v1api "github.com/akashc777/OneCamp/business/PublicAPI"
)

func TestAVersionNameIsTrimmedAndOneTo120Runes(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"  Before the import  ", "Before the import", true},
		{"", "", false},
		{" \t\n ", "", false},
		{strings.Repeat("é", 120), strings.Repeat("é", 120), true},
		{" " + strings.Repeat("a", 120) + " ", strings.Repeat("a", 120), true},
		{strings.Repeat("é", 121), "", false},
		{"bad\x00name", "", false},
		{"bad\xffname", "", false},
	} {
		got, err := versionName(c.in)
		if (err == nil) != c.ok || (c.ok && got != c.want) {
			t.Errorf("versionName(%q) = %q, %v; want %q, ok %v", c.in, got, err, c.want, c.ok)
		}
		if err != nil && !isBadInput(err) {
			t.Errorf("versionName(%q) refused with %T, want the caller's to fix (400)", c.in, err)
		}
	}
}

func isBadInput(err error) bool {
	_, ok := err.(*inputError)
	return ok
}

func TestAVersionTimeIsPastAndAfterTheTableWasMade(t *testing.T) {
	made := time.Now().Add(-time.Hour)
	for _, c := range []struct {
		what string
		at   time.Time
		want error
	}{
		{"no time", time.Time{}, errPutBackFuture},
		{"a minute ahead", time.Now().Add(time.Minute), errPutBackFuture},
		{"before the table", made.Add(-time.Microsecond), errPutBackBeforeTable},
		{"the moment it was made", made, nil},
		{"a minute ago", time.Now().Add(-time.Minute), nil},
	} {
		if got := pointInTable(c.at, made); got != c.want {
			t.Errorf("%s: %v, want %v", c.what, got, c.want)
		}
	}
}

func TestVersionOps_ScopesAndPaths(t *testing.T) {
	byName := map[string]v1api.Op{}
	for _, op := range APIOps() {
		byName[op.Name] = op
	}
	for _, c := range []struct {
		name, method, path, scope string
	}{
		{"tables.versions.list", http.MethodGet, "/tables/{id}/versions", apiTokenBusiness.ScopeTablesRead},
		{"tables.version.name", http.MethodPost, "/tables/{id}/versions", apiTokenBusiness.ScopeTablesWrite},
		{"tables.version.rename", http.MethodPatch, "/tables/{id}/versions/{version}", apiTokenBusiness.ScopeTablesWrite},
		{"tables.version.delete", http.MethodDelete, "/tables/{id}/versions/{version}", apiTokenBusiness.ScopeTablesWrite},
	} {
		op, ok := byName[c.name]
		if !ok {
			t.Errorf("%s isn't published", c.name)
			continue
		}
		if op.Method != c.method || op.Path != c.path || op.Scope != c.scope || op.Reach == nil || op.Serve == nil {
			t.Errorf("%s is %s %s (%s), want %s %s (%s)", c.name, op.Method, op.Path, op.Scope, c.method, c.path, c.scope)
		}
		if op.Behaviour.ReadOnly != (c.method == http.MethodGet) {
			t.Errorf("%s read-only %v, want %v", c.name, op.Behaviour.ReadOnly, c.method == http.MethodGet)
		}
	}
	// No undelete is published: a deleted name is named again, so MCP asks a
	// person before an agent deletes one.
	if d := byName["tables.version.delete"].Behaviour; !d.Destructive || d.Recoverable {
		t.Errorf("tables.version.delete is %+v, want destructive and not recoverable", d)
	}
}
