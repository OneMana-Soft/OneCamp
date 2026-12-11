//go:build integration
// +build integration

package integration_test

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Wall-time budgets have one helper (wallbudget_test.go). This guard fails a
// file under tests/integration that, outside it:
//   - reads the load average (/proc/loadavg, Sysinfo, Getloadavg, load1);
//   - calibrates (a func named calibrate*, or a call to one) or takes a
//     percentile of times (percentile);
//   - holds a time it measured (time.Since or .Sub of a time.Now stopwatch,
//     a name holding one, or the result of a func that returns one; also as
//     a number: .Seconds(), .Milliseconds() ..., float64(...)) against a
//     bound in an if whose body fails the test (Error, Errorf, Fatal,
//     Fatalf, Fail, FailNow), other than a poll's deadline (the stopwatch
//     set before the loop the check is in).
// It follows names within one func, and plain funcs by name across the
// tree; it doesn't follow a time kept in a struct field, sent on a channel,
// returned by a method or by a func value.
// A stall detector (does the code wait on a hang or a lock it must not
// wait on; the bound is seconds against milliseconds of work) is not a
// budget: it is named in wallStallDetectors with why, and an entry that no
// longer matches fails too.

// wallStallDetectors are the tests allowed to hold a measured time against a
// bound outside the helper, by file and func.
var wallStallDetectors = map[string]string{
	"call_dot_degrade_test.go TestACallDotNeverFailsItsPage":                     "a page with LiveKit hanging answers within its timeout, not after the hang",
	"status_avatar_test.go TestStatusChangeLeavesTheAvatarToTheNotification":     "a status change never waits on the locked attachments table (2 s against a lock never released)",
	"server_pool_test.go TestAStatementOfTheServersPoolWaitsOutALoadedRunsStall": "a lower bound: the 4 s stall really held the statement, or the test proves nothing",

	"channel_post_policy_compensation_test.go TestAPostPolicyGraphWriteThatHangsRollsBackWithinItsBound": "a graph that never answers: the write gives up at its 3 s bound, not after the hang",
	// RATCHET, not stall detectors: speed bounds (best of 3 under 2 s) still
	// to move onto measureWall; only removals allowed (GHA-B9, 5 Dec 2026).
	"cal51_tb_test.go TestCAL51OpenTasksAndWhatABlockWaitsOn": "TO MOVE: 50 blocks' tasks in one read, best of 3 under 2 s",
	"cal52_t3_test.go TestCAL52PlanMyWeek":                    "TO MOVE: a week planned over HTTP, best of 3 under 2 s",
}

const (
	wallHelperFile = "wallbudget_test.go"
	wallGuardFile  = "wallbudget_guard_test.go"
)

var calibrateName = regexp.MustCompile(`(?i)calibrat`)

// wallFindings scans one parsed file and returns what it does outside the
// helper, each as "file:line: what (func)". helpers are measuringFuncs'.
func wallFindings(fset *token.FileSet, name string, f *ast.File, helpers map[string]bool) []string {
	var out []string
	add := func(p token.Pos, fn, what string) {
		out = append(out, fmtFinding(fset, name, p, fn, what))
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		fn := ""
		if ok {
			fn = fd.Name.Name
			if calibrateName.MatchString(fn) {
				add(fd.Pos(), fn, "declares a calibration")
			}
		}
		ast.Inspect(d, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				if x.Kind == token.STRING && strings.Contains(x.Value, "loadavg") {
					add(x.Pos(), fn, "reads the load average")
				}
			case *ast.SelectorExpr:
				if x.Sel.Name == "Sysinfo" || x.Sel.Name == "Getloadavg" {
					add(x.Pos(), fn, "reads the load average")
				}
			case *ast.CallExpr:
				switch callName(x) {
				case "load1":
					add(x.Pos(), fn, "reads the load average")
				case "percentile":
					add(x.Pos(), fn, "takes a percentile of times")
				default:
					if calibrateName.MatchString(callName(x)) {
						add(x.Pos(), fn, "calibrates")
					}
				}
			}
			return true
		})
		if ok && fd.Body != nil {
			for _, p := range measuredJudgements(fd.Body, helpers) {
				add(p, fn, "holds a measured time against a bound")
			}
		}
	}
	return out
}

func fmtFinding(fset *token.FileSet, name string, p token.Pos, fn, what string) string {
	return name + ":" + strconv.Itoa(fset.Position(p).Line) + ": " + what + " (" + fn + ")"
}

// callName is a call's func name: f for f(...), Sel for x.Sel(...).
func callName(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

func isPkgCall(e ast.Expr, pkg, name string) (*ast.CallExpr, bool) {
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	s, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	id, ok := s.X.(*ast.Ident)
	return c, ok && id.Name == pkg && s.Sel.Name == name
}

// durationUnits turn a time.Duration into a number; numberTypes convert one.
var (
	durationUnits = map[string]bool{"Seconds": true, "Milliseconds": true, "Microseconds": true, "Nanoseconds": true, "Minutes": true, "Hours": true}
	numberTypes   = map[string]bool{"float64": true, "float32": true, "int64": true, "int": true, "uint64": true}
)

// bareTime strips what turns a measured time into a number: parens, a
// no-argument Seconds(), Milliseconds() ... call, a float64(...) conversion.
func bareTime(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
			continue
		case *ast.CallExpr:
			if s, ok := x.Fun.(*ast.SelectorExpr); ok && len(x.Args) == 0 && durationUnits[s.Sel.Name] {
				e = s.X
				continue
			}
			if id, ok := x.Fun.(*ast.Ident); ok && len(x.Args) == 1 && numberTypes[id.Name] {
				e = x.Args[0]
				continue
			}
		}
		return e
	}
}

// timeNames are the names one func body times with: its stopwatches
// (x := time.Now(), var x = time.Now()) and the names holding a measured
// time (d := time.Since(x), y.Sub(x), or a measuring helper's result).
type timeNames struct{ stopwatches, measured, helpers map[string]bool }

func timeNamesOf(body ast.Node, helpers map[string]bool) *timeNames {
	m := &timeNames{map[string]bool{}, map[string]bool{}, helpers}
	// Two passes: stopwatches first, then the measured names, so the order
	// of declaration within closures doesn't matter.
	eachBinding(body, func(name string, v ast.Expr) {
		if _, ok := isPkgCall(v, "time", "Now"); ok {
			m.stopwatches[name] = true
		}
	})
	eachBinding(body, func(name string, v ast.Expr) {
		if m.is(v) {
			m.measured[name] = true
		}
	})
	return m
}

// is says whether e is a measured time, or a number made of one.
func (m *timeNames) is(e ast.Expr) bool {
	switch x := bareTime(e).(type) {
	case *ast.Ident:
		return m.measured[x.Name]
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && m.helpers[id.Name] {
			return true
		}
		sw := stopwatchArg(x)
		return sw != "" && m.stopwatches[sw]
	}
	return false
}

// stopwatchArg is x in time.Since(x) or y.Sub(x); "" for any other call.
func stopwatchArg(c *ast.CallExpr) string {
	if len(c.Args) != 1 {
		return ""
	}
	id, ok := c.Args[0].(*ast.Ident)
	if !ok {
		return ""
	}
	if _, ok := isPkgCall(c, "time", "Since"); ok {
		return id.Name
	}
	if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Sub" {
		return id.Name
	}
	return ""
}

// eachBinding calls fn for each name given a value in n: x := v, x = v and
// var x = v.
func eachBinding(n ast.Node, fn func(name string, v ast.Expr)) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, r := range x.Rhs {
				if id, ok := x.Lhs[min(i, len(x.Lhs)-1)].(*ast.Ident); ok {
					fn(id.Name, r)
				}
			}
		case *ast.ValueSpec:
			for i, v := range x.Values {
				if i < len(x.Names) {
					fn(x.Names[i].Name, v)
				}
			}
		}
		return true
	})
}

// measuringFuncs names the funcs (not methods) of files that return a time
// they measured, or a number made of one, so a test that holds a helper's
// result against a bound is found as if it timed the work itself.
func measuringFuncs(files ...*ast.File) map[string]bool {
	helpers := map[string]bool{}
	for grew := true; grew; {
		grew = false
		for _, f := range files {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Recv != nil || fd.Body == nil || helpers[fd.Name.Name] {
					continue
				}
				m := timeNamesOf(fd.Body, helpers)
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.FuncLit:
						return false // its returns are its own
					case *ast.ReturnStmt:
						for _, r := range x.Results {
							if m.is(r) {
								helpers[fd.Name.Name], grew = true, true
							}
						}
					}
					return true
				})
			}
		}
	}
	return helpers
}

// measuredJudgements finds, in one func body (its func literals included),
// each if that compares a measured time with <, >, <= or >= and fails the
// test in its body, unless it is a poll's deadline.
func measuredJudgements(body *ast.BlockStmt, helpers map[string]bool) []token.Pos {
	m := timeNamesOf(body, helpers)
	var out []token.Pos
	var loops []ast.Node
	var walk func(n ast.Node) bool
	walk = func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			loops = append(loops, x)
			ast.Inspect(loopBody(x), walk)
			loops = loops[:len(loops)-1]
			return false
		case *ast.IfStmt:
			if sw, found := comparesMeasure(x, m.is); found && failsTest(x.Body) {
				// A poll's deadline: its stopwatch was set before the loop
				// the check is in. A helper times afresh each call, so its
				// result (no stopwatch here) is never one.
				deadline := len(loops) > 0 && sw != "" && !assignsIn(loops[len(loops)-1], sw)
				if !deadline {
					out = append(out, x.Pos())
				}
			}
		}
		return true
	}
	ast.Inspect(body, walk)
	return out
}

func loopBody(n ast.Node) ast.Node {
	if f, ok := n.(*ast.ForStmt); ok {
		return f.Body
	}
	return n.(*ast.RangeStmt).Body
}

// comparesMeasure says whether the if (its init and condition) compares a
// measured time, and names the stopwatch (or measured name) it rests on.
func comparesMeasure(s *ast.IfStmt, isMeasure func(ast.Expr) bool) (string, bool) {
	var sw string
	found := false
	local := map[string]bool{}
	if s.Init != nil {
		if as, ok := s.Init.(*ast.AssignStmt); ok {
			for i, r := range as.Rhs {
				if id, ok := as.Lhs[min(i, len(as.Lhs)-1)].(*ast.Ident); ok && isMeasure(r) {
					local[id.Name] = true
					sw = stopwatchOf(r)
				}
			}
		}
	}
	ast.Inspect(s.Cond, func(n ast.Node) bool {
		b, ok := n.(*ast.BinaryExpr)
		if !ok {
			return true
		}
		switch b.Op {
		case token.LSS, token.GTR, token.LEQ, token.GEQ:
			for _, e := range []ast.Expr{b.X, b.Y} {
				if id, ok := bareTime(e).(*ast.Ident); ok && local[id.Name] {
					found = true
				} else if isMeasure(e) {
					found = true
					if sw == "" {
						sw = stopwatchOf(e)
					}
				}
			}
		}
		return true
	})
	return sw, found
}

// stopwatchOf is the name a measured expression rests on: the measured name
// or the stopwatch; "" for a helper's result.
func stopwatchOf(e ast.Expr) string {
	switch x := bareTime(e).(type) {
	case *ast.Ident:
		return x.Name
	case *ast.CallExpr:
		return stopwatchArg(x)
	}
	return ""
}

// assignsIn says whether name is assigned inside the loop: a stopwatch set
// before the loop makes the check a poll's deadline.
func assignsIn(loop ast.Node, name string) bool {
	found := false
	eachBinding(loopBody(loop), func(n string, _ ast.Expr) {
		found = found || n == name
	})
	return found
}

// failsTest says whether a block calls t.Error, t.Errorf, t.Fatal,
// t.Fatalf, t.Fail or t.FailNow (on any receiver).
func failsTest(b *ast.BlockStmt) bool {
	found := false
	ast.Inspect(b, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if s, ok := c.Fun.(*ast.SelectorExpr); ok {
				switch s.Sel.Name {
				case "Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow":
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func TestOnlyTheWallHelperJudgesTime(t *testing.T) {
	fset := token.NewFileSet()
	// Every file is parsed first, the helper's included: a func anywhere
	// in the tree that returns a measured time (measuringFuncs) is followed
	// into the tests that call it.
	paths, files := []string{}, []*ast.File{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		paths, files = append(paths, path), append(files, f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	helpers := measuringFuncs(files...)
	var bad []string
	allowed := map[string]bool{}
	for i, path := range paths {
		if path == wallHelperFile || path == wallGuardFile {
			continue
		}
		base := filepath.Base(path)
		for _, finding := range wallFindings(fset, path, files[i], helpers) {
			fn := finding[strings.LastIndex(finding, "(")+1 : len(finding)-1]
			key := base + " " + fn
			if strings.HasSuffix(finding, ": holds a measured time against a bound ("+fn+")") && wallStallDetectors[key] != "" && filepath.Dir(path) == "." {
				allowed[key] = true
				continue
			}
			bad = append(bad, finding)
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("%s: wall-time budgets go through measureWall (%s)", b, wallHelperFile)
	}
	for key := range wallStallDetectors {
		if !allowed[key] {
			t.Errorf("wallStallDetectors names %q, which no longer holds a measured time against a bound: drop it", key)
		}
	}
}

// The guard finds each way, and passes a deadline, a log and a stored time.
func TestTheWallGuardFindsEachWay(t *testing.T) {
	src := `package p
import ("os"; "time"; "testing")
func a(t *testing.T) { b, _ := os.ReadFile("/proc/loadavg"); _ = b }
func b(t *testing.T) { _ = load1() }
func calibrateIt() {}
func c(t *testing.T) { start := time.Now(); work(); if time.Since(start) > time.Second { t.Errorf("slow") } }
func d(t *testing.T) { start := time.Now(); work(); took := time.Since(start); if took >= budget { t.Fatalf("slow") } }
func e(t *testing.T) { f := func() { s := time.Now(); work(); if d := time.Since(s); d > budget { t.Error("slow") } }; f() }
func g(t *testing.T) { _ = percentile(nil, 0.95) }
func ok1(t *testing.T) { start := time.Now(); for { if time.Since(start) > time.Minute { t.Fatal("never came") }; poll() } }
func ok2(t *testing.T) { start := time.Now(); work(); t.Logf("took %v", time.Since(start)) }
func ok3(t *testing.T, at time.Time) { if time.Since(at) > time.Hour { t.Errorf("stale") } }
func ok4(t *testing.T) { start := time.Now(); work(); if time.Since(start) > time.Second { t.Logf("slow, logged") } }
func h(t *testing.T) { start := time.Now(); work(); if time.Since(start).Seconds() > 2 { t.Errorf("slow") } }
func i(t *testing.T) { start := time.Now(); work(); if time.Since(start) > budget { t.Log("slow"); t.FailNow() } }
func j(t *testing.T) { var start = time.Now(); work(); if time.Since(start) > budget { t.Errorf("slow") } }
func timeIt() time.Duration { s := time.Now(); work(); return time.Since(s) }
func k(t *testing.T) { if took := timeIt(); took > budget { t.Errorf("slow") } }
func l(t *testing.T) { start := time.Now(); work(); if ms := float64(time.Since(start).Milliseconds()); ms > 200 { t.Error("slow") } }
func m(t *testing.T) { for n := 0; n < 3; n++ { start := time.Now(); work(); if time.Since(start).Seconds() > 2 { t.Error("slow") } } }
func n(t *testing.T) { for x := 0; x < 3; x++ { if timeIt() > budget { t.Error("slow") } } }
func o(t *testing.T) { start := time.Now(); work(); if time.Since(start) > budget { t.Fail() } }
func ok5(t *testing.T) { start := time.Now(); for { if time.Since(start).Seconds() > 60 { t.Fatal("never came") }; poll() } }
func ok6(t *testing.T) { t.Logf("took %v", timeIt()) }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, finding := range wallFindings(fset, "x.go", f, measuringFuncs(f)) {
		got[finding[strings.LastIndex(finding, "(")+1:len(finding)-1]]++
	}
	for _, fn := range []string{"a", "b", "calibrateIt", "c", "d", "e", "g", "h", "i", "j", "k", "l", "m", "n", "o"} {
		if got[fn] != 1 {
			t.Errorf("%s: %d findings, want 1 (%v)", fn, got[fn], got)
		}
	}
	for _, fn := range []string{"ok1", "ok2", "ok3", "ok4", "ok5", "ok6", "timeIt"} {
		if got[fn] != 0 {
			t.Errorf("%s: %d findings, want none (%v)", fn, got[fn], got)
		}
	}
}

// The judging rule, by the runners it must tell apart: a budget of 100 ms
// whose reference read takes 10 ms at p95 on the reference machine.
func TestWallBudgetJudgesTheReadNotTheRunner(t *testing.T) {
	const budget, quiet = 100 * time.Millisecond, 10 * time.Millisecond
	const ms = time.Millisecond
	for _, c := range []struct {
		name                 string
		refP50, refP95, read time.Duration
		load, cutoff         float64
		target               time.Duration
		scale                float64
		status               string
	}{
		{"a fast runner keeps the budget as written", 5 * ms, 6 * ms, 90 * ms, 2, 0, 0, 1, "OK"},
		{"a fast runner, a read over its budget", 5 * ms, 6 * ms, 110 * ms, 2, 0, 0, 1, "OVER"},
		{"a 2-core runner at load 2.2: even, a third the speed", 24 * ms, 30 * ms, 260 * ms, 2.21, 0, 0, 3, "OK"},
		{"a 2-core runner, a read that really got slower", 24 * ms, 30 * ms, 700 * ms, 2.21, 0, 0, 3, "OVER"},
		{"a contended runner at load 47.6", 18 * ms, 25 * ms, 240 * ms, 47.6, 0, 0, 2.5, "OK"},
		{"a loaded machine whose reference ran at full speed", 8 * ms, 10 * ms, 150 * ms, 60, 0, 0, 1, "OVER"},
		{"a scale is capped", 150 * ms, 200 * ms, 900 * ms, 20, 0, 0, wallMaxScale, "OVER"},
		{"not judged over its cutoff", 8 * ms, 10 * ms, 900 * ms, 80, 75, 0, 1, "NOT JUDGED"},
		{"judged at its cutoff", 8 * ms, 10 * ms, 900 * ms, 75, 75, 0, 1, "OVER"},
		{"a known-over read under its ceiling", 8 * ms, 10 * ms, 70 * ms, 2, 0, 50 * ms, 1, "KNOWN-OVER 1.4x target"},
		// A burst in the reference alone (CODE-REVIEWER-822: on the SR650 a
		// reference at 227 ms against its usual 33, the read at its usual
		// speed) stretches the budget to the cap: a read 7 times its budget
		// passed as OK. It is measured once more, as an OVER is.
		{"a burst in the reference alone, a read 7x its budget", 10 * ms, 80 * ms, 700 * ms, 30, 0, 0, wallMaxScale, "REFERENCE BURST"},
		{"a burst in the reference alone, a read at its usual speed", 10 * ms, 80 * ms, 90 * ms, 30, 0, 0, wallMaxScale, "REFERENCE BURST"},
		{"a burst in the reference, a read over even the cap", 10 * ms, 80 * ms, 900 * ms, 30, 0, 0, wallMaxScale, "OVER"},
		{"a reference p95 at 3x its p50 is no burst", 10 * ms, 30 * ms, 250 * ms, 30, 0, 0, 3, "OK"},
	} {
		v := judgeWall(c.read, wallRead{Name: c.name, Budget: budget, Target: c.target, NotJudgedAbove: c.cutoff},
			wallWindow{RefP50: c.refP50, RefP95: c.refP95, Quiet: quiet, Load: c.load})
		if v.Status != c.status || v.Scale != c.scale || v.Limit != time.Duration(float64(budget)*c.scale) {
			t.Errorf("%s: %s at x%.2f (limit %v); want %s at x%.2f", c.name, v.Status, v.Scale, v.Limit, c.status, c.scale)
		}
		if want := c.status == "OVER" || c.status == "REFERENCE BURST"; v.again() != want {
			t.Errorf("%s: measured once more: %v; want %v", c.name, v.again(), want)
		}
	}
}

// A read over its budget in the first window stays OVER when the reference
// bursts in the second (CODE-REVIEWER-822's probe, inverted): the burst
// stretches the second window's limit to the cap, so that window can't
// judge the read, and the first said it was over. The read takes 30 ms
// against a budget of 10; the reference 2 ms, except the first two timed
// runs of the second window (20 ms), so its p95 is 10 times its p50 there.
func TestAReadOverInItsFirstWindowStaysOverWhenTheReferenceBurstsInTheSecond(t *testing.T) {
	const quiet = 2 * time.Millisecond
	window := budgetWarmups + budgetRuns // reference calls in one window
	calls := 0
	ref := wallRef{Name: "a 2 ms read", Quiet: quiet, Read: func(context.Context) error {
		calls++
		if calls > window+budgetWarmups && calls <= window+budgetWarmups+2 {
			time.Sleep(10 * quiet)
		} else {
			time.Sleep(quiet)
		}
		return nil
	}}
	read := wallRead{Name: "a read 3x its budget", Budget: 10 * time.Millisecond, Run: func(context.Context) (int, error) {
		time.Sleep(30 * time.Millisecond)
		return 1, nil
	}}
	r := measureWall(context.Background(), t, "probe", read, ref, nil, false)
	if !r.Over() || r.Attempts != 2 || r.P95ms <= r.BudgetMS {
		t.Errorf("a read 3x its budget, over in the first window, the reference bursting in the second: %s after %d windows, p95 %.2f ms against %.2f ms (x%.2f); want OVER after 2, p95 over the limit", r.Status, r.Attempts, r.P95ms, r.BudgetMS, r.Scale)
	}
}
