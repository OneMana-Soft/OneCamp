package business

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every /v1 refusal is the API's one refusal (refusal.go: Refuse, and
// WriteRefusal for a Legacy route), so a caller who can't see a thing is
// told what an id that names nothing is told. This fails when a /v1 handler
// writes a 403 or a 404 itself, and when the mapper's call sites drop below
// the floor (so the scan can't go blind by the files moving).
//
// Stated allowances, each answering the same for every id:
//   - v1api.go reached(): an app's token refused a place or a route
//     (not_in_audience, not_for_apps) is about the app's grant, not a thing.
//   - ops.go: an operation name that isn't one is the API's own surface.
//   - The call transcript routes share the app session's handlers
//     (controllers/Recording); their statuses already answer right and the
//     refusals table (router/testdata/v1-refusals.tsv) pins them.
var refusalScan = []string{
	"controllers/V1/*.go",
	"business/DataTable/api*.go",
	"business/CalendarAPI/*.go",
	"business/Task/taskLinkOps.go",
	"business/PublicAPI/*.go",
	"business/Send/send.go",
}

// refusalFloor is the number of the mapper's call sites the scanned files
// hold today; one more is fine, one fewer means a route stopped using it.
const refusalFloor = 34

// ownRefusal finds a line that writes its own 403 or 404: a status constant,
// the helpers package's writers (helpers.WriteRefusal answers 403 by default
// and is not the one mapper; WriteReadFailure answers 404 about a thing) or a
// bare 403/404: passed as an argument, alone on a split call's line, kept in
// a local or returned by a func.
// mapperUse counts the line's calls of the one mapper: Refuse and
// WriteRefusal unqualified (inside this package) or as v1api's, never another
// package's function of the same name.
var (
	ownRefusal = regexp.MustCompile(`\bStatus(Forbidden|NotFound)\b|\bWrite(DocNotFound|NotFound|Forbidden|CallRefusal|ReadFailure)\(|\bhelpers\.WriteRefusal\(|(^|[(,=]|\breturn)\s*40[34]\s*([,)]|$)`)
	mapperUse  = regexp.MustCompile(`(^|[^.\w])(Refuse|WriteRefusal)\(|\bv1api\.(Refuse|WriteRefusal)\(`)
)

// scanRefusals reads one scanned file: how many times it calls the one
// mapper, and a message for each line that writes its own refusal outside
// the stated allowances.
func scanRefusals(name, src string) (calls int, own []string) {
	inReached := false
	for i, line := range strings.Split(src, "\n") {
		if strings.HasPrefix(line, "func ") {
			inReached = strings.HasSuffix(name, "PublicAPI/v1api.go") && strings.HasPrefix(line, "func reached(")
		}
		if strings.HasPrefix(strings.TrimSpace(line), "//") || strings.HasPrefix(line, "func Refuse(") || strings.HasPrefix(line, "func WriteRefusal(") {
			continue
		}
		calls += len(mapperUse.FindAllString(line, -1))
		if !ownRefusal.MatchString(line) || inReached || strings.Contains(line, `"there is no operation %q"`) {
			continue
		}
		// business/Send's rules answer the app too: its API refusal
		// (Rejection.APIRefusal) is counted, its app answers aren't the API's.
		if strings.HasSuffix(name, "Send/send.go") {
			continue
		}
		own = append(own, fmt.Sprintf("%s:%d writes its own refusal; use v1api.Refuse or WriteRefusal: %s", name, i+1, strings.TrimSpace(line)))
	}
	return calls, own
}

func TestEveryV1RefusalGoesThroughTheOneMapper(t *testing.T) {
	// The scan must see every way a handler can answer 403 or 404 itself:
	// the codebase's helpers (helpers.WriteRefusal is 403 by default, and is
	// not the one mapper) and a bare status number.
	t.Run("a handler's own 403 or 404 is caught", func(t *testing.T) {
		writes := []struct{ how, write string }{
			{"helpers.WriteForbidden", `helpers.WriteForbidden(w, "you may not make tasks here")`},
			{"helpers.WriteNotFound", `helpers.WriteNotFound(w, "task not found")`},
			{"helpers.WriteRefusal", `helpers.WriteRefusal(w, &helpers.Refusal{Code: "forbidden", Msg: rj.Msg})`},
			{"a bare 403", `refuse(w, 403, "you may not make tasks here")`},
			{"a bare 404", `w.WriteHeader(404)`},
			{"a 404 kept in a local", "status := 404\n\trefuse(w, status, \"task not found\")"},
			{"a local set to 403 when seen", "status := code\n\tif seen {\n\t\tstatus = 403\n\t}\n\trefuse(w, status, \"you may not make tasks here\")"},
			{"a 403 returned by a small func", "status := func() int {\n\t\tif seen {\n\t\t\treturn 403\n\t\t}\n\t\treturn code\n\t}()\n\tw.WriteHeader(status)"},
			{"a 404 alone on a split call's line", "refuse(w,\n\t\t404,\n\t\t\"task not found\")"},
			{"helpers.WriteReadFailure", `helpers.WriteReadFailure(w, r, helpers.ErrNotFound, "task", "v1 create task")`},
		}
		for _, c := range writes {
			how, write := c.how, c.write
			src := "package V1\n\nfunc (h *Handler) CreateTaskV1(w http.ResponseWriter, r *http.Request) {\n\t" + write + "\n\treturn\n}\n"
			calls, own := scanRefusals("../../controllers/V1/direct.go", src)
			if len(own) != 1 {
				t.Errorf("%s: the scan reports %d own refusals, want 1: %s", how, len(own), write)
			}
			if calls != 0 {
				t.Errorf("%s: the scan counts %d uses of the one mapper, want 0: %s", how, calls, write)
			}
		}
		// The one mapper itself is counted, and is no own refusal.
		src := "package V1\n\nfunc (h *Handler) GetDocV1(w http.ResponseWriter, r *http.Request) {\n\tv1api.WriteRefusal(w, v1api.Refuse(v1api.Unseen, \"\"), nil)\n}\n"
		if calls, own := scanRefusals("../../controllers/V1/docs.go", src); calls != 2 || len(own) != 0 {
			t.Errorf("the one mapper: the scan counts %d uses (want 2) and %d own refusals (want 0)", calls, len(own))
		}
	})

	calls := 0
	for _, pattern := range refusalScan {
		files, err := filepath.Glob(filepath.Join("..", "..", pattern))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s names no files (%v): the scan would be blind", pattern, err)
		}
		for _, f := range files {
			name := filepath.ToSlash(f)
			if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "PublicAPI/refusal.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			n, own := scanRefusals(name, string(src))
			calls += n
			for _, o := range own {
				t.Error(o)
			}
		}
	}
	if calls < refusalFloor {
		t.Errorf("the one refusal is used at %d call sites, below the floor of %d: a route stopped using it", calls, refusalFloor)
	}
	t.Logf("the one refusal is used at %d call sites (floor %d)", calls, refusalFloor)
}
