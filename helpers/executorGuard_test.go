package helpers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// handExecutorBaseline is how many functions in business/, domain/ and
// models/ still run SQL or DQL themselves rather than through models/pgexec
// or models/dgexec (1,219 when this landed; the audit, counting differently,
// said about 1,090; 1,170 on beta 23c884e2, and 1,168 once the projects chain
// landed on it, the two its branch had moved onto the generics; 1,150 with
// the calls stack, whose C10 fix writes MarkRemoved through pgexec; 1,143
// once UpdateAttachmentDeletedTimeByUUID went; 1,141 once UpsertWorkspaceMapping
// went; 1,134 once the tables' vacuums ran through pgexec.ExecAlone; 1,130
// once V-184 head 2 counted and inserted fields and statuses through pgexec
// under their create lock; 1,128 once head 3b took and gave admin roles
// through pgexec; 1,127 once head 4a cleared a project's billing through
// pgexec; 1,124 once head 4b took AI providers, authorized models and Slack
// links away through pgexec; 1,121 once V-237 counted seats and reactivated
// people through pgexec under the seat lock; 1,116 once head 5a read and
// kept saved task views through pgexec; 1,115 once head 5b took a thread
// back through pgexec; 1,114 once V-281 wrote a thread through pgexec;
// 1,105 once tables H2c made a table's create, change, delete and restore
// and a comment's edit, removal and thread status join the caller's
// transaction through pgexec; 1,093 once V-986 put a pull request's reviews
// on one write; 1,092 once V-1060 read a task's reviews through pgexec on the
// caller's ctx; 1,090 once H4 put a task list's reads on one pgexec.Batch;
// 1,087 once the mail door's PutAll, its text in domain/, took the place of
// triage's Put and its INSERT written in models; 1,171 once V-1312 wrote a
// deactivation through pgexec on the caller's ctx; 1,152 once V-1518's edit
// rules read the far tables (TablesByIDs) through pgexec, in the write's
// transaction (1,159 on its own head, before beta B331 came in)); 1,142 once
// asana-14's field rights read a person's project roles (RolesIn) through
// pgexec, with beta B334 merged in; 1,141 once B337b (asana-14) and zoom-17,
// each one fewer on its own base, met in B338; 1,139 once C5a (K5 counted a
// guest's bookings through pgexec inside Reserve's transaction) and
// store-audit D1, each one fewer on its own base, met in B340; 1,133 once
// store-audit D3 (one fewer: the event-files move) and F3 (five fewer:
// models/postgres/ClientReview deleted), each on its own base, met in B341.
// It only goes down: move a function onto the generics, then lower this to the
// count the test reports (1,132 on main). The release lines leave out the
// demo's own code, so theirs is one lower (1,166 on v2.75.0's main).
// without-ai leaves out the AI edition's packages too, so its own count is 984
// (v1.60.0; 981 once UpdateAttachmentDeletedTimeByUUID went; 914 by v1.65.0;
// 980 once the guard counted dgraphInit's DoCommitNow and ReadInto as running
// DQL by hand, REPORT C-4, which raised main's by the same 66; 953 with
// v1.67.0's port of main's moves onto the generics).
const handExecutorBaseline = 953

// backgroundTimeoutBaseline is how many times models/ starts a statement's
// timeout from context.Background() instead of the caller's ctx (206 at the
// audit, 199 when this landed; 146 once V-184 head 3b moved the two admin
// role writes onto the request's ctx through pgexec; 145 once V-237 moved the
// reactivation onto pgexec; 142 once V-986 wrote a pull request's reviews on
// the caller's ctx; 141 once gcal-18 read a config key on the caller's ctx,
// configByKey; 140 once V-1060 read them on it). It only goes down.
const backgroundTimeoutBaseline = 121 // 127 until BH1-C2 dropped CheckIfChannelExist; 122 until store audit F3 deleted models/postgres/ClientReview

// executorCalls are the calls that run a statement or a query on a store
// client, or open a graph transaction to run one in (an HTTP client's Do is
// not one, so a graph write is counted by its NewTxn). dgraphInit's
// DoCommitNow and ReadInto open their own graph transaction inside, so a
// function calling them runs DQL by hand as much as one calling NewTxn
// (REPORT C-4). ReadIntoTxn is not one: it reads in a transaction its caller
// opened, and that NewTxn is counted where it is.
var executorCalls = map[string]bool{
	"ExecContext": true, "QueryContext": true, "QueryRowContext": true, "BeginTx": true,
	"QueryWithVars": true, "NewTxn": true, "NewReadOnlyTxn": true,
	"DoCommitNow": true, "ReadInto": true,
}

// goFuncs walks the non-test Go files under roots and calls fn with each
// function declaration, skipping dirs whose slash path ends in one of skip.
func goFuncs(t *testing.T, roots, skip []string, fn func(path string, fd *ast.FuncDecl)) int {
	t.Helper()
	files := 0
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				for _, s := range skip {
					if strings.HasSuffix(filepath.ToSlash(path), s) {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			files++
			for _, decl := range f.Decls {
				if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
					fn(path, fd)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// calledMethods is the method names fd's body calls (x.Name(...)).
func calledMethods(fd *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if s, ok := c.Fun.(*ast.SelectorExpr); ok {
				out[s.Sel.Name] = true
			}
		}
		return true
	})
	return out
}

// Hand-written executors only get fewer.
//
// WHY. The audit counted about 1,090 functions that each run SQL or DQL their
// own way: their own timeout (or none), their own rows.Err() (or none), their
// own transaction (read-write for a read, never discarded). models/pgexec and
// models/dgexec run a statement one way. This counts the functions in
// business/, domain/ and models/ that still call a store client themselves,
// and fails when there are more than handExecutorBaseline, or fewer (so the
// baseline is lowered with the change that moved them).
func TestHandExecutorsOnlyGetFewer(t *testing.T) {
	count := 0
	files := goFuncs(t, []string{"../business", "../domain", "../models"}, []string{"models/pgexec", "models/dgexec"}, func(_ string, fd *ast.FuncDecl) {
		for name := range calledMethods(fd) {
			if executorCalls[name] {
				count++
				return
			}
		}
	})
	if files < 1000 {
		t.Fatalf("read %d files; the guard is no longer looking at the executors", files)
	}
	switch {
	case count > handExecutorBaseline:
		t.Errorf("%d functions run SQL or DQL by hand, more than the %d allowed: run the new one through models/pgexec or models/dgexec", count, handExecutorBaseline)
	case count < handExecutorBaseline:
		t.Errorf("%d functions run SQL or DQL by hand now, fewer than %d: lower handExecutorBaseline to %d", count, handExecutorBaseline, count)
	}
}

// A model's read never leaves its transaction open.
//
// WHY. 32 read executors in models/ opened a read-write transaction
// (NewTxn) for a query and never discarded it: a read-write transaction for a
// read, and one Dgraph keeps until it times out. A read is
// NewReadOnlyTxn with defer Discard, or models/dgexec.Read. This fails on a
// function in models/ that opens NewTxn, queries, writes nothing and never
// calls Discard. It baselines nothing.
func TestModelReadsDiscardTheirTransactions(t *testing.T) {
	goFuncs(t, []string{"../models"}, nil, func(path string, fd *ast.FuncDecl) {
		m := calledMethods(fd)
		read := m["QueryWithVars"] || m["Query"]
		write := m["Mutate"] || m["Do"] || m["Commit"]
		if m["NewTxn"] && read && !write && !m["Discard"] {
			t.Errorf("%s: %s opens a read-write transaction for a read and never discards it; use NewReadOnlyTxn with defer Discard, or models/dgexec", path, fd.Name.Name)
		}
	})
}

// Models start fewer statement timeouts from context.Background().
//
// WHY. A model that times its statement from context.Background() keeps
// running it after the request that asked has gone, and drops the request's
// values (its id, its user) from the logs. The audit counted 206 in models/.
// models/pgexec times a statement from the caller's ctx. This counts them and
// fails when there are more than backgroundTimeoutBaseline, or fewer (lower it).
func TestModelsTimeFewerStatementsFromBackground(t *testing.T) {
	count := 0
	err := filepath.WalkDir("../models", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		count += strings.Count(string(b), "context.WithTimeout(context.Background()")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case count > backgroundTimeoutBaseline:
		t.Errorf("models/ times %d statements from context.Background(), more than %d: take the caller's ctx (models/pgexec does)", count, backgroundTimeoutBaseline)
	case count < backgroundTimeoutBaseline:
		t.Errorf("models/ times %d statements from context.Background() now, fewer than %d: lower backgroundTimeoutBaseline to %d", count, backgroundTimeoutBaseline, count)
	}
}

// The guard sees a graph commit and a graph read run by hand (REPORT C-4): a
// function calling dgraphInit.DoCommitNow or dgraphInit.ReadInto runs DQL its
// own way as much as one opening a NewTxn, and one calling dgexec does not.
func TestHandExecutorsIncludeGraphCommitsAndReads(t *testing.T) {
	src := `package x
func commit(ctx context.Context, req *api.Request) { _, _ = dgraphInit.DoCommitNow(ctx, req) }
func read(ctx context.Context) { _ = dgraphInit.ReadInto(ctx, q, nil, &out) }
func readTxn(ctx context.Context) { _ = dgraphInit.ReadIntoTxn(ctx, txn, q, nil, &out) }
func through(ctx context.Context) { _ = dgexec.Read(ctx, q, nil, &out) }
`
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"commit": true, "read": true, "readTxn": false, "through": false}
	for _, d := range f.Decls {
		fd := d.(*ast.FuncDecl)
		hand := false
		for name := range calledMethods(fd) {
			hand = hand || executorCalls[name]
		}
		if hand != want[fd.Name.Name] {
			t.Errorf("%s: counted as a hand executor = %v, want %v", fd.Name.Name, hand, want[fd.Name.Name])
		}
	}
}
