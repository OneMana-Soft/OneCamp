package helpers

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// An exported function nobody calls is dead, and a test calling it does not make it alive.
//
// WHY THIS EXISTS. services/AI/deadHelper_test.go walks reachability for UNEXPORTED functions and
// documents its own blind spot: exported ones are treated as roots, so they keep everything
// beneath them alive and are never themselves questioned. That blind spot then caught me out.
// helpers.IsForeignKeyViolation and helpers.IsNotNullViolation were added next to
// IsUniqueViolation because a set of three looked more complete than one. Only IsUniqueViolation
// ever had a caller. Both of the others had a passing table-driven test, which is what made them
// look used — the test was the only thing that ever called them.
//
// That is the exact pattern the unexported check was written for in 83fca2d, so the rule already
// existed and the enforcement simply did not reach this far.
//
// WHAT COUNTS AS A REFERENCE. A mention of the function, in a non-test .go file anywhere in the
// module, other than the declaration itself: pkg.Name where pkg is an import of its package, or
// a bare Name in a file of its own package. Matching a bare name anywhere, as this did until
// October 2026, let a name used elsewhere hide a dead function: ten that no binary reached
// passed, among them three called Get, two ExecQueryRow, a business function whose only
// "reference" was its own call to the domain function of the same name, and that domain
// function. Selections (x.Name), declared names, struct fields and composite-literal keys are
// not references; anything else in the package that spells the name still counts, so the check
// still under-reports rather than invents work.
//
// Exemptions are narrow and each is a real reason, not a way to silence a finding:
//   - cmd and other-services are entry points; nothing in-module calls main.
//   - sdk is a published surface whose callers are outside this repository by definition.
//   - controllers are referenced by router.go, so they need no exemption and get none.
func TestNoDeadExportedFunctions(t *testing.T) {
	// Where declarations are looked for. Required to exist, so a rename cannot quietly turn this
	// into a check that scans nothing.
	declRoots := []string{
		"../business",
		"../controllers",
		"../domain",
		"../helpers",
		"../middleware",
		"../models",
		"../services",
		"../adapter",
		"../router",
		"../initializers",
	}
	// Where references are looked for: everything, so a caller outside the declaration roots
	// still counts.
	refRoots := []string{
		"../business", "../controllers", "../domain", "../helpers", "../middleware",
		"../models", "../services", "../adapter", "../router", "../initializers",
		"../cmd", "../sdk", "../other-services",
	}
	module := goModulePath(t, "../go.mod")

	// A package is its directory, relative to the module root ("business/Doc"): what an import
	// path names after the module, and what a file's own references name.
	type fn struct{ dir, name string }
	type parsed struct {
		dir    string
		isTest bool
		file   *ast.File
		fset   *token.FileSet
	}
	var files []parsed
	for _, root := range refRoots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				// Vendored or generated trees would swamp the result.
				if name := d.Name(); name == "node_modules" || name == "vendor" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") {
				return nil
			}
			fset := token.NewFileSet()
			file, parseErr := parser.ParseFile(fset, path, nil, 0)
			if parseErr != nil {
				return nil // not our job to police unparseable generated files
			}
			dir := strings.TrimPrefix(filepath.ToSlash(filepath.Dir(path)), "../")
			files = append(files, parsed{dir: dir, isTest: strings.HasSuffix(path, "_test.go"), file: file, fset: fset})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	// The name each package declares, which an import without an alias is used by.
	pkgName := map[string]string{}
	for _, f := range files {
		if !f.isTest {
			pkgName[f.dir] = f.file.Name.Name
		}
	}

	type decl struct {
		file string
		line int
	}
	declared := map[fn]decl{}          // exported func -> where
	declIdent := map[*ast.Ident]bool{} // the declarations' own names, which reference nothing
	for _, root := range declRoots {
		if _, err := os.Stat(root); err != nil {
			t.Fatalf("declaration root %s missing — this check would silently pass: %v", root, err)
		}
	}
	inDeclRoots := func(dir string) bool {
		for _, root := range declRoots {
			r := strings.TrimPrefix(root, "../")
			if dir == r || strings.HasPrefix(dir, r+"/") {
				return true
			}
		}
		return false
	}
	for _, f := range files {
		if f.isTest || !inDeclRoots(f.dir) {
			continue
		}
		for _, d := range f.file.Decls {
			fd, ok := d.(*ast.FuncDecl)
			// Plain exported functions only. Methods are excluded because they may satisfy an
			// interface and be called through it, which no reading of names can see.
			if !ok || fd.Recv != nil || fd.Name == nil || !fd.Name.IsExported() {
				continue
			}
			if fd.Name.Name == "Main" || strings.HasPrefix(fd.Name.Name, "Test") {
				continue
			}
			pos := f.fset.Position(fd.Name.Pos())
			declared[fn{f.dir, fd.Name.Name}] = decl{file: pos.Filename, line: pos.Line}
			declIdent[fd.Name] = true
		}
	}
	if len(declared) == 0 {
		t.Fatal("no exported functions found — this check stopped enforcing anything")
	}

	refsProd := map[fn]int{} // mentions in non-test files, excluding the declaration
	refsTest := map[fn]int{} // mentions in _test.go files
	for _, f := range files {
		alias := map[string]string{} // the name an import is used by -> its package's dir
		for _, im := range f.file.Imports {
			path, err := strconv.Unquote(im.Path.Value)
			if err != nil || !strings.HasPrefix(path, module+"/") {
				continue
			}
			dir := strings.TrimPrefix(path, module+"/")
			name := pkgName[dir]
			if im.Name != nil {
				name = im.Name.Name
			}
			if name != "" && name != "_" && name != "." {
				alias[name] = dir
			}
		}
		refs := refsProd
		if f.isTest {
			refs = refsTest
		}
		// Idents that name something other than a function of this file's package.
		notRef := map[*ast.Ident]bool{}
		ast.Inspect(f.file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				notRef[x.Sel] = true
				if id, ok := x.X.(*ast.Ident); ok {
					if dir, ok := alias[id.Name]; ok {
						refs[fn{dir, x.Sel.Name}]++
						notRef[id] = true
					}
				}
			case *ast.FuncDecl:
				notRef[x.Name] = true
			case *ast.Field:
				for _, id := range x.Names {
					notRef[id] = true
				}
			case *ast.TypeSpec:
				notRef[x.Name] = true
			case *ast.ValueSpec:
				for _, id := range x.Names {
					notRef[id] = true
				}
			case *ast.CompositeLit:
				for _, e := range x.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok {
							notRef[id] = true
						}
					}
				}
			case *ast.Ident:
				if !notRef[x] && !declIdent[x] {
					refs[fn{f.dir, x.Name}]++
				}
			}
			return true
		})
	}

	dead := map[string]string{} // "dir.Name" -> where, for everything currently unreachable
	for k, where := range declared {
		if refsProd[k] > 0 || exemptFromDeadExportedCheck[k.name] != "" {
			continue
		}
		suffix := ""
		if refsTest[k] > 0 {
			suffix = fmt.Sprintf(" (only its own tests, %d refs)", refsTest[k])
		}
		dead[k.dir+"."+k.name] = fmt.Sprintf("%s:%d%s", where.file, where.line, suffix)
	}

	baseline, err := readDeadExportedBaseline()
	if err != nil {
		t.Fatalf("reading the baseline: %v", err)
	}

	// NEW deadness fails. This is the half with teeth. dead's keys carry their package
	// ("business/Poll.Summary"); a baseline entry is either such a key or, as this edition's
	// older entries are, a bare name that stands for every function of that name.
	var added []string
	deadNames := map[string]bool{}
	for key, where := range dead {
		name := key[strings.LastIndex(key, ".")+1:]
		deadNames[name] = true
		if !baseline[name] && !baseline[key] {
			added = append(added, fmt.Sprintf("%s: %s", where, name))
		}
	}
	// And the baseline may not rot: once something is called or deleted, its entry must go, or
	// the list slowly becomes a place where names are parked and nobody notices they came back
	// to life.
	var stale []string
	for entry := range baseline {
		if _, still := dead[entry]; still || deadNames[entry] {
			continue
		}
		stale = append(stale, entry)
	}
	sort.Strings(added)
	sort.Strings(stale)

	if len(added) > 0 {
		t.Errorf("new exported functions that nothing calls (%d) — call them, or delete them:\n  %s",
			len(added), strings.Join(added, "\n  "))
	}
	if len(stale) > 0 {
		t.Errorf("%d baseline entries are no longer dead — remove them from %s:\n  %s",
			len(stale), deadExportedBaselinePath, strings.Join(stale, "\n  "))
	}
}

const deadExportedBaselinePath = "testdata/dead-exported-baseline.txt"

// goModulePath is the module go.mod declares: what this module's import paths start with.
func goModulePath(t *testing.T, gomod string) string {
	t.Helper()
	f, err := os.Open(gomod)
	if err != nil {
		t.Fatalf("read %s: %v", gomod, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	t.Fatalf("%s declares no module", gomod)
	return ""
}

// exemptFromDeadExportedCheck lists exported functions that only tests call, WITH the reason.
//
// The bar is that the function makes a real production invariant observable from another package,
// and is not itself the thing under test. It is not a place to park something that has no caller
// yet.
var exemptFromDeadExportedCheck = map[string]string{
	// Shared with the AI edition (v1.63.0): main calls these only from code the AI-free line doesn't carry. They stay
	// in their shared packages, identical to main's, so later ports apply as they are.
	"URLForRecord": "business/AdminAudit's address for an audit row; main calls it from controllers/AI's admin audit, which the AI-free line doesn't carry.",
	"Ops":          "business/PublicAPI's list of the API's operations; main publishes them as MCP tools (business/MCPServer), which the AI-free line doesn't carry.",
	"CheckUndo":    "business/PublicAPI's check that every op that changes something can be undone; main runs it as the MCP tools are published, which the AI-free line doesn't carry.",
	"Invoke":       "business/PublicAPI's op runner; main calls it from the MCP tools (business/MCPServer), which the AI-free line doesn't carry.",

	"RegisterImportDigester": "an EDITION-CONDITIONAL registration slot, and the only kind of " +
		"exported function that is legitimately uncalled in one build. business/SlackImport ships " +
		"in both editions and declares the slot; business/AI fills it from an init and exists only " +
		"on the AI edition. So this has a real production caller on main and none here, which is " +
		"the property the inversion is FOR: linking the AI packages is what makes import digests " +
		"exist, and not linking them is what makes them absent, with no edit on either side. " +
		"Deleting it would delete the seam and force SlackImport to import AI, which the AI-free " +
		"build cannot do.",

	"RegisterDemoFixture": "the second EDITION-CONDITIONAL registration slot, and it broke the " +
		"AI-free build's test run the moment it shipped. business/DemoSeed is on both editions and " +
		"reads the registrations; business/AIDrill fills this one from an init and exists only on " +
		"the AI edition, so on the AI-free line the slot is declared, read, and never filled. That " +
		"is the inversion working: linking the drill is what gives the demo seeder a drill fixture, " +
		"and not linking it is what makes the seeder skip it, with no edit on either side. Deleting " +
		"it would force DemoSeed to import the drill, which the AI-free build cannot do.",

	// RELEASE-LINE ONLY (v2.76.0; as v2.73.0-v2.75.10). Beta's demo seed (business/DemoSeed there)
	// calls these; the release lines carry the old seeder instead, since the demo's own code never
	// ships to customers. They stay in their shared packages, identical to beta's, so later ports
	// apply as they are; deleting them here would fork those packages.
	"AddAt":                           "called only by beta's demo seed (project updates backdated to the run); the release lines don't carry it.",
	"ArchivedProjectsWithNamePrefix":  "called only by beta's demo seed (retired copies of the curated projects); the release lines don't carry it.",
	"ChannelIDsWithNamePrefix":        "called only by beta's demo seed (the visitor leaves every retired copy of the curated channels); the release lines don't carry it.",
	"ClearForPersonInProject":         "called only by beta's demo seed (its showcase time entries); the release lines don't carry it.",
	"ConnectDemo":                     "called only by beta's demo seed (business/DemoSeed/showcaseMail.go connects the demo's triage mailbox); the release lines carry the old seeder, and business/TriageMail keeps it identical to beta's",
	"CreateResourceGrant":             "called only by beta's demo seed (business/DemoSeed/publishedPage.go grants the demo's published page); the release lines carry the old seeder, and business/Guest keeps it identical to beta's",
	"CreatorOf":                       "models/postgres/Project's is called only by beta's demo seed (business/DemoSeed/codeLinked.go finds who made the project); the release lines don't carry the seed.",
	"EventCallArtefacts":              "called only by beta's demo seed (business/DemoSeed/recordedCall.go reads back the demo's recorded call); the release lines carry the old seeder, and domain/Recording keeps it identical to beta's",
	"FileUnderGroup":                  "business/LiveKit's is called only by beta's demo seed (business/DemoSeed/groupCall.go files the demo call's recording under its group); the release lines don't carry the seed.",
	"KeepEndedSession":                "models/postgres/CallState's is called only by beta's demo seed (business/DemoSeed/groupCall.go keeps a finished call whole); the release lines don't carry the seed.",
	"MarkProjectArchivedInOpenSearch": "called only by beta's demo seed (a refresh takes every retired copy of a curated project out of search); the release lines don't carry it.",
	"NoteColourByID":                  "business/Board/scene's is called only by beta's demo seed (business/DemoSeed/board.go colours its board's notes by id); the release lines don't carry the seed.",
	"OnReservedDomain":                "called only by beta's demo seed (business/DemoSeed/calendarAnswers.go skips reserved demo addresses); the release lines carry the old seeder, and services/Email keeps it identical to beta's",
	"PutAllBack":                      "called only by beta's demo seed (business/DemoSeed/unread.go restores the visitor's inbox marks at reset); the release lines carry the old seeder, and models/postgres/InboxMark keeps it identical to beta's",
	"RecordLanded":                    "business/GitHub's is called only by beta's demo seed (business/DemoSeed/codeLinked.go writes a landed pull request on a task as GitHub's deliveries would); the release lines don't carry the seed.",
	"SaveAll":                         "business/TaskTemplate's is called only by beta's demo seed (business/DemoSeed/taskTemplates.go writes the demo's templates, each scope's set at once); the release lines don't carry the seed.",
	"SetDgraphTaskHistory":            "domain/Task's is called only by beta's demo seed (business/DemoSeed/history.go and topup.go write finished tasks' status history); the release lines don't carry the seed.",
	"TakeOver":                        "business/TaskKeys' is called only by beta's demo seed (a refreshed project keeps its key); never offered to people; the release lines don't carry the seed.",
	"UpdateDocPermissions":            "business/Doc's is called only by beta's demo seed (the docs home's shared and team docs); the share routes don't call it; the release lines don't carry the seed.",

	"RegisterAgentStep": "an EDITION-CONDITIONAL registration slot (package 9 R3). " +
		"business/Workflow ships in both editions and declares the rules' \"ask an agent\" step; " +
		"business/AI fills it from an init and exists only on the AI edition. On the AI-free line the " +
		"slot is declared and never filled, so saving the step is refused as needing AI, with no edit " +
		"on either side. Deleting it would force the rules engine to import AI, which the AI-free " +
		"build cannot do.",

	"RegisterAgentHandOff": "an EDITION-CONDITIONAL registration slot (package 9 R3). A rule's " +
		"writes reach no event listener (the loop guard), so a rule that assigns a task to an AI " +
		"teammate hands the work over through this slot, which business/AIAgent fills when its worker " +
		"starts, on the AI edition only. On the AI-free line there are no AI teammates and the slot " +
		"stays empty.",

	"RegisterNotesDrafter": "an EDITION-CONDITIONAL registration slot (P10-1b). business/Release " +
		"ships in both editions and declares a release's notes drafter; business/AI fills it from an " +
		"init and exists only on the AI edition. On the AI-free line the slot is declared and never " +
		"filled, so drafting a release's notes is not found, with no edit on either side. Deleting " +
		"it would force business/Release to import AI, which the AI-free build cannot do.",

	"CapPlansForTest": "cuts a plan read at a few finished tasks (business/Task's planLimit), so the " +
		"integration test can prove a very large project's forecast counts every open task and its " +
		"whole pace, and leaves out only the oldest finished work, without seeding 5,001 tasks; it " +
		"exists only in the integration build.",
	"SetStartRetriesForTest": "sets how the server's start tries again to hash links left in the clear " +
		"(models/postgres/LinkSecret), so the integration test can prove a start whose first try failed " +
		"hashes them on a later try, in seconds; it exists only in the integration build.",
	"NotPausedAtForTest": "is the push gate's hold (domain/UserFCMToken notPaused) at an instant the " +
		"integration test names instead of NOW(), so it can prove the SQL gate and the Go hold " +
		"(QuietHoursUntil) agree at every instant of a grid of schedules, zones and daylight-saving " +
		"changes; Postgres's clock can't be set. It exists only in the integration build.",
	"SetMigrationPollForTest": "sets how the schema check's wait for a fresh database's migrations sleeps " +
		"between looks (initializers/postgresInit), so the integration test can migrate at the moment the " +
		"start waits and prove its claims land; it exists only in the integration build.",
	"HoldClockForTest": "holds the clock the task-read caches age by (models/taskread/generation), so the " +
		"store-budget harness's measured call hits what its warm-up filled however loaded the machine is; " +
		"and the one the sidebar's kept answer of which calls are going on ages by (business/LiveKit " +
		"activeRooms), so tests/integration calls_dot_cache_test.go's second read gets the answer its " +
		"first kept however loaded the machine is. Each exists only in the integration build.",
	"AsAnotherProcessForTest": "runs a write to the task-read rows as another process's (models/taskread/" +
		"generation puts its local count back), so tests/integration taskread_generation_test.go proves each " +
		"writer moves the shared generation in Redis; it exists only in the integration build.",
	"ConnectTracedForTest": "connects the pool with a test's statement tracer chained after the session's " +
		"own (initializers/postgresInit testTracer), so the store-budget harness (tests/integration " +
		"storebudget.go) counts every statement a request makes; it exists only in the integration build.",
	"PointAtSlackForTest": "sends the Slack bridge's Web API calls to a local fake, so the " +
		"integration test can run the whole bridge (both directions, threads, edits, deletions, " +
		"echo suppression) against real stores without a Slack workspace.",
	"ForgetStateForTest": "drops the Slack bridge's cached configuration after the integration " +
		"test writes the bridge tables directly; the cache would otherwise hide them for 30 seconds.",
	"ObservePushesForTest": "shows the integration test every push a path asks for, so whom a " +
		"guest's message, reply or doc comment reaches is checked against real stores. The harness " +
		"has no Firebase project, and without one MultiCastPush sends nothing there is to look at.",
	"FieldRulesForTest": "gives every project a set of field rules (business/WorkAccess, asana-14) " +
		"without a policy store, so business/Task's unit tests prove each task write door outside " +
		"WorkAccess (the doc to-do, the thread, bulk) is shut by the rule through the one check, " +
		"and not by a copy of it.",
	"ObserveRefusalsForTest": "shows business/Task's unit tests the refusal rows a field rule " +
		"records (business/WorkAccess recordRefusals) in place of writing them to the audit log, with " +
		"the throttle's window emptied, so a bulk change is proven to record one row per project, " +
		"not one per task.",
	"FailAdminReadsForTest": "makes the read of whether an MCP server's creator is an admin fail " +
		"(business/AIMCP creatorIsAdmin), so tests/integration mcp_admin_read_test.go proves a save " +
		"or a test whose read failed is a 500 that saves and sends nothing, against real stores. " +
		"The real read only fails when the store does; it exists only in the integration build.",

	"HoldRunsForTest": "keeps an import run's lease after its run returns, as if the orchestrator " +
		"were still cleaning up after writing its last status, so the integration test can prove a " +
		"click in that window starts nothing. The test environment's run fails at once, and without " +
		"the hold the window is a few microseconds that load alone sometimes opens.",

	"ForgetAutomationBotForTest": "drops the automation bot identity kept for the process, so an " +
		"integration test against databases of its own resolves the bot there; one resolved by an " +
		"earlier test posts as a user the later test's databases don't have.",

	"ForgetBookingPagesForTest": "drops the booking pages, answers and busy times the calendar " +
		"keeps for a minute by address, after an integration test starts fresh databases: the " +
		"booking test runs once per calendar store in one process, and the store before's " +
		"\"office-hours\" answered for the next store's deleted page. In the integration build " +
		"only (the tag keeps it out of the shipped binary).",
	"WhileRescheduleHeldForTest": "runs a function inside a guest's move's page lock (business/Calendar " +
		"RescheduleBooking), so the integration test can book the same time meanwhile and prove the " +
		"lock makes that booking wait and then find the time taken. In the integration build only.",
	"WhileSlotCheckForTest": "runs a function as a booking's or a guest's move's slot check starts " +
		"(business/Calendar slotFree), so the integration test can prove a move reads the calendars, " +
		"Google's over the network, before it takes the page's lock. In the integration build only.",
	"CountEventReadsForTest": "counts the reads of one event from either calendar store (business/Calendar " +
		"load, domain/Calendar GetDgraphEventInfoByUUID), so the integration test can prove a guest's move " +
		"reads its meeting once. In the integration build only.",
	"CountPageReadsForTest": "counts the booking pages read by id (models/postgres/Booking PageById), so " +
		"the integration test can prove a guest's move reads its page once. In the integration build only.",
	"LetReservedNamesThroughForTest": "lets mail to a reserved name (example.com, .test) through " +
		"services/Email Deliverable for one test, so the integration tests that catch mail with a " +
		"fake transport address it to alex@example.com, not a real provider's address; a reserved " +
		"name still skips the MX lookup. In the integration build only (the tag keeps it out of the " +
		"shipped binary, which refuses every reserved name).",

	"ForgetSettingsForTest": "drops the workspace settings cached for 30 seconds, after an " +
		"integration test starts a fresh database; the previous test's choices (the channels new " +
		"members join, say) would otherwise apply in the next one.",

	"UseDirectoryForTest": "stands in for the directory server, so the integration test can sign in " +
		"through LDAP against real stores and prove that someone with two-step on is asked for their " +
		"code before any session exists. The harness has no LDAP server, and everything under test " +
		"comes after the directory's answer.",

	"RecordActionIntentForTest": "records a signed intent exactly as the runner does, so the " +
		"integration test can prove a signature survives Postgres (time zone and microsecond " +
		"precision) and that a row rewritten in the database fails to verify. The runner's own " +
		"path is unexported and sits behind a live tool call, and signing is only worth having if " +
		"that round trip is checked.",

	"ObserveDeliveriesForTest": "shows the integration test every delivery an outgoing webhook " +
		"is sent, in place of sending it, so the walk of a restricted task's surfaces proves a " +
		"webhook whose owner may not see the task is sent nothing of it. The sender refuses every " +
		"private address and the test's receiver is on loopback; the choice of whom to send what " +
		"is made before, and left as it is. It is built only with the integration tag.",

	"ForwardToThisNetworkForTest": "lets the integration test of command response URLs and card " +
		"presses (business/Command, business/Cards) forward to its app on loopback over plain http, " +
		"so it can prove an app answers later, as itself in a channel, and that only a checked press " +
		"reaches it. It is built only with the integration tag; which addresses OneCamp forwards to " +
		"is tested in helpers/ssrf_test.go.",

	"SendToThisNetworkForTest": "lets the integration test of webhook deliveries (business/Hooks) " +
		"send to its endpoint on loopback over plain http, so it can prove a delivery survives a " +
		"failure and a restart with its event id, and pauses, resumes and replays. It is built only " +
		"with the integration tag; which addresses OneCamp sends to is tested in helpers/ssrf_test.go.",

	"LetRemotesReachThisNetworkForTest": "lets an integration test about what an agent may read " +
		"for whoever asked it serve its scripted remote brain on loopback, though the agent's " +
		"sponsor is a member and a member's remote may not reach this server's network. It is " +
		"built only with the integration tag, so the shipped binary never has it; the address " +
		"rule itself is tested where it is the subject.",

	"AllowLocalSitesForTest": "lets the import integration tests connect a Jira site served on " +
		"loopback by an httptest fake, which the site rules (business/Import/provider/site.go) " +
		"refuse in a server. It is built only with the integration tag, so the shipped binary never " +
		"has it; the rules themselves are tested where they are the subject.",

	"StartedForTest": "starts the server again, as far as the conversations index is concerned, " +
		"so the integration test of a restore can prove that a process trusts no comparison older " +
		"than itself: someone taken out of a private channel between a backup's Postgres dump and " +
		"its graph export is refused after the restore. The integration tests run in one process " +
		"started before every comparison they make, so nothing else can make a restored stamp " +
		"older than the process. It is built only with the integration tag.",

	"SyncThroughForTest": "has the calendar sync sink and sweep send through the integration test's own " +
		"Google, so the test of writes going to Google through the outbox (gcal-18) counts what is sent. " +
		"Google is registered in that build, and no test can reach it.",
	"SyncLinkForTest": "keeps one Google link in step through a fake provider, as the sync sweep " +
		"does, so the integration test of a see-only calendar (V-594) proves the provider's own events " +
		"still land on it and nothing is sent to it. No test can reach Google, and the sweep picks its " +
		"adapter from the registry. It is built only with the integration tag.",

	"SetRoomCheckCapsForTest": "lowers the room clash check's caps (business/Calendar's maxRoomBookings " +
		"and maxRoomOccurrences), so the integration test can prove a write past either is refused " +
		"(rooms_too_many) with a few bookings, not 5,000; it exists only in the integration build.",

	"SetSyncSettleForTest": "sets how far a CalDAV sync token's watermark stays behind the read " +
		"(business/Calendar's syncSettle, five minutes), so the integration test's sync legs sleep a " +
		"second, not five minutes; it exists only in the integration build.",

	"SetEventFilesMovePageForTest": "sets the rows one page of the event files' move reads (business/" +
		"Calendar's eventFilesMovePage, 100), so the integration test's few rows cross pages and the " +
		"move's cursor is proven (store audit D3); it exists only in the integration build.",

	"SwapGoogleEventsFetchForTest": "stands in for the read of a person's Google calendar in the " +
		"event list, so the integration test can hand back a task's Google copy and prove it is " +
		"listed once. No test can reach Google. It is built only with the integration tag.",
	"SwapGoogleEventUpdateForTest": "stands in for the write of an edit to an event's Google copy, " +
		"so the integration test of a copy Google says is gone can answer \"gone\" only after a " +
		"newer edit has landed, and prove the forgetting keeps that edit. No test can reach " +
		"Google, and nothing else orders the two edits. It is built only with the integration tag.",
	"SwapGoogleEventCopyForTest": "stands in for the one-event copy at Google that \"Add to Google " +
		"Calendar too\" makes, so the integration test can count every event made at Google for a " +
		"person with two-way sync and prove it is one. No test can reach Google. It is built only " +
		"with the integration tag.",

	"SwapGoogleCopyWritesForTest": "stands in for the one-event copy's later writes at Google (an " +
		"edit, a delete, a guest leaving), so the integration test can prove each change reaches the " +
		"one Google event once, for a person with two-way sync and without it. No test can reach " +
		"Google. It is built only with the integration tag.",

	"SetClockForTest": "pins helpers.Now, the clock a handler hands its business function, so " +
		"the integration test of plan my week asks over HTTP at the week's last hour and on a " +
		"Monday morning IST instead of whenever the gate runs (V-827). Which week a plan covers " +
		"turns on the instant, and only the handler reads it. It is built only with the " +
		"integration tag, so no request and no product code can move the clock.",

	"SendWaitingPushesForTest": "is one pass of the Sweeper's notify.push.wait (business/Notify), " +
		"so the integration test of a push that waits while its person is in OneCamp can send the " +
		"due ones at the moment it names, and run two passes at once to prove one push, instead of " +
		"waiting on the Sweeper's 15-second slot. It is built only with the integration tag.",

	"FailPayloadsForTest": "makes keeping a waiting push's payload (Redis) fail until restored, so " +
		"the integration test can prove a push whose payload can't be kept goes now and its row is " +
		"marked sent; Redis can't be made to blink for one write. It is built only with the " +
		"integration tag.",

	"AgentBudgetLimit": "reads the per-agent cap off a context so business/MCPServer's tests can " +
		"assert SpendContext actually carries it. services/AI keeps budgetDimensions unexported, " +
		"so no other package can see the limit. The invariant is production behaviour — a metered " +
		"dimension with no cap would meter and never refuse — and the accessor is the only way to " +
		"check it from where the context is built.",

	"ActorID": "reads off a context who its AI spend is billed to, resolved as the meters resolve " +
		"it, so business/MCPServer's tests can assert SpendContext attributes an MCP call's spend " +
		"to the token's person. services/AI keeps actorFromContext unexported. Until October 2026 " +
		"a field named ActorID elsewhere hid it from this check.",

	"RegisterTranslator": "the third EDITION-CONDITIONAL registration slot (zoom-05 C1). " +
		"business/TranscriptExport is on both editions and asks the registered Translator for a " +
		"?lang= read; business/AI fills it from an init and exists only on the AI edition, so the " +
		"AI-free build has no caller and answers ?lang= with 400 \"Translation is not in this " +
		"edition.\" by design.",

	"NewBoundedTTLCache": "EDITION-CONDITIONAL, beside RegisterTranslator (zoom-05 C1). A shared " +
		"bounded cache whose one caller today is business/AI's per-member translation cache, which " +
		"exists only on the AI edition, so the AI-free build has no caller; it stays shared so the " +
		"next cache keyed by request input takes a bound instead of a second copy.",
}

// readDeadExportedBaseline loads the recorded backlog: one function name per line, # for comments.
//
// A FILE rather than a literal in this test, because the point of the list is that it shrinks. In
// a data file each removal is a one-line diff a reviewer can see, and the list cannot quietly grow
// inside a code change.
func readDeadExportedBaseline() (map[string]bool, error) {
	raw, err := os.ReadFile(deadExportedBaselinePath)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out[line] = true
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("baseline %s parsed to nothing", deadExportedBaselinePath)
	}
	return out, nil
}
