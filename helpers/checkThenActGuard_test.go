package helpers

import (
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
	"unicode"
	"unicode/utf8"
)

// A check and the write it guards are one step.
//
// WHY. Five stores counted, looked up or deleted, and then wrote, in two
// steps with nothing held between them (V-1597..V-1601): two invitations of
// one address both found none and both sent; two archive runs of one kind
// both saw none running; one voter's two votes in a single-choice poll both
// deleted the old choice and both inserted; answers sent at once each saw
// room under a form's hourly cap; two guests booked one host's same time on
// two pages, each page locked on its own. Each check now runs under the claim
// it decides: pgexec.Capped, LockXact, TryAdvisoryLock, WithSeat, a Claim*
// call, or an INSERT ... ON CONFLICT kept in domain.
//
// This parses every function under business/, domain/ and models/ (one
// function, its closures included, is one unit). A unit that reads
// (checkThenActRead) and later writes (checkThenActWrite), or deletes and
// later inserts or creates, fails unless it also holds a claim
// (checkThenActClaim) or is on checkThenActBaseline. The baseline only
// shrinks: an entry that no longer matches fails, and its size is pinned.
// checkThenActSites pins each fixed site to the claim it took.
// The floors fail a scan that went blind.
func TestCheckThenActHoldsAClaim(t *testing.T) {
	units := checkThenActScan(t)
	scanned, matched := len(units), 0
	defer func() { t.Logf("scanned %d, matched %d, baseline %d", scanned, matched, len(checkThenActBaseline)) }()
	seen := map[string]bool{}
	var found []string
	for _, u := range units {
		if !u.matched {
			continue
		}
		matched++
		seen[u.key] = true
		if u.claimed {
			continue
		}
		if _, ok := checkThenActBaseline[u.key]; ok {
			continue
		}
		found = append(found, fmt.Sprintf("%s reads %s, then writes %s", u.key, u.read, u.write))
	}
	if len(found) > 0 {
		t.Errorf("%d functions check and then write in two steps, with no claim held: take the check and the write in one step (pgexec.Capped, pgexec.LockXact inside InTx, pgexec.TryAdvisoryLock, WithSeat, a model's Claim*, or an INSERT ... ON CONFLICT kept in domain); the baseline only shrinks:\n  %s",
			len(found), strings.Join(found, "\n  "))
	}
	if stale := checkThenActStale(checkThenActBaseline, seen); len(stale) > 0 {
		t.Errorf("checkThenActBaseline lists %d functions that no longer check and then write (fixed, renamed or gone): remove them and lower checkThenActBaselineSize, so the baseline only shrinks:\n  %s",
			len(stale), strings.Join(stale, "\n  "))
	}
	if len(checkThenActBaseline) != checkThenActBaselineSize {
		t.Errorf("checkThenActBaseline has %d entries, checkThenActBaselineSize pins %d: the baseline only shrinks; a new check-then-write takes a claim instead of an entry, and a removed entry lowers the pin",
			len(checkThenActBaseline), checkThenActBaselineSize)
	}
	for key := range checkThenActSites {
		if _, ok := checkThenActBaseline[key]; ok {
			t.Errorf("%s is one of the five fixed check-then-write sites (V-1597..V-1601) and must never be on checkThenActBaseline", key)
		}
	}
	if scanned < checkThenActScannedFloor {
		t.Errorf("blind: scanned %d functions under business/, domain/ and models/, floor %d: the scan lost files or functions (lower the floor to the count only when functions were removed on purpose)",
			scanned, checkThenActScannedFloor)
	}
	if matched < checkThenActMatchedFloor {
		t.Errorf("blind: %d functions check and then write, floor %d: the classifier lost a spelling (lower the floor to the count only when check-then-writes were removed on purpose)",
			matched, checkThenActMatchedFloor)
	}
}

// TestCheckThenActSitesHoldTheirClaims holds each fixed site to the claim it
// took. The generic rule sees whether a claim is held, not on what key: the
// booking site held its page's lock before it was fixed, which does not cover
// one host's two pages, so each site names the call it must keep.
func TestCheckThenActSitesHoldTheirClaims(t *testing.T) {
	byKey := map[string]checkThenActUnit{}
	for _, u := range checkThenActScan(t) {
		byKey[u.key] = u
	}
	keys := make([]string, 0, len(checkThenActSites))
	for key := range checkThenActSites {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var missing []string
	for _, key := range keys {
		site := checkThenActSites[key]
		u, ok := byKey[key]
		switch {
		case !ok:
			missing = append(missing, fmt.Sprintf("%s: function not found", key))
		case !u.calls[site.claim]:
			missing = append(missing, fmt.Sprintf("%s: no %s, %s", key, site.claim, site.why))
		}
	}
	if len(missing) > 0 {
		t.Errorf("%d of %d fixed check-then-write sites lost the claim they take before their check:\n  %s",
			len(missing), len(checkThenActSites), strings.Join(missing, "\n  "))
	}
	if len(checkThenActSites) != checkThenActSitesSize {
		t.Errorf("checkThenActSites has %d sites, checkThenActSitesSize pins %d: a fixed site leaves the table only with a ruling (its row and the pin change together)",
			len(checkThenActSites), checkThenActSitesSize)
	}
}

// checkThenActStale lists, sorted, the baseline's entries the scan no longer
// matched (seen): fixed, renamed or gone, each is taken off the baseline.
func checkThenActStale(baseline map[string]string, seen map[string]bool) []string {
	var stale []string
	for key := range baseline {
		if !seen[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	return stale
}

// TestCheckThenActStaleEntries is the stale check's own test: a baseline entry
// the scan no longer matches is listed, one it still matches is not, and a
// match off the baseline is not the stale check's to list.
func TestCheckThenActStaleEntries(t *testing.T) {
	baseline := map[string]string{"a/x.go:Fixed": "not judged", "a/x.go:Still": "not judged"}
	seen := map[string]bool{"a/x.go:Still": true, "a/y.go:New": true}
	if got := checkThenActStale(baseline, seen); len(got) != 1 || got[0] != "a/x.go:Fixed" {
		t.Errorf("stale entries of a baseline {Fixed, Still} with Still and New matched: %q; want [a/x.go:Fixed]", got)
	}
}

// checkThenActSites are the fixed sites, by file and function, with the call
// each must keep: the package's five, then the two step 3 found by reading.
var checkThenActSites = map[string]struct{ claim, why string }{
	"business/User/userBusiness.go:AddInvitationWithLink": {"ClaimInvitationAddress",
		"the address's lock inside InTx, taken before GetInvitationByEmail"},
	"business/Archive/archiveBusiness.go:RunArchiveJob": {"ClaimRun",
		"the kind's run lock, taken before checkRunningArchiveJob and CreateJob"},
	"models/postgres/Poll/pollModel.go:ReplaceVotes": {"VoterLockKey",
		"the voter's lock in the poll, taken before the DELETE"},
	"business/Form/form.go:Submit": {"claimSubmission",
		"the place under the hourly cap, counted and claimed in one step before makeTask"},
	"models/postgres/Booking/bookingModel.go:Reserve": {"HostLockKey",
		"the host's lock across all their pages, taken before the clash check"},
	"models/postgres/Booking/bookingModel.go:HoldPage": {"HostLockKey",
		"the host's lock across all their pages, taken before a move's clash check, as Reserve takes it"},
	"business/Calendar/booking.go:Book": {"Reserve",
		"the address's bookings of the day, counted by Reserve under the host's lock (Cap), never apart: a count here is a check-then-write again"},
	"business/Calendar/store.go:postgresStore.addFile": {"Capped",
		"the event's lock (pgexec.Capped, key calendar_event_files:+event), taken before the file count and held across the link write"},
}

// The floors equal the counts at the commit that set them.
const (
	checkThenActScannedFloor = 17144
	checkThenActMatchedFloor = 79
	checkThenActBaselineSize = 70
	checkThenActSitesSize    = 8
)

// checkThenActBaseline are the check-then-writes found when the guard came in
// (1 Dec 2026), by file and function, one reason each. It only shrinks.
var checkThenActBaseline = map[string]string{
	"business/AI/aiExecutors.go:executeSendMessage":                            "GetBasicDgraphChannelInfoByUUID reads what the write is addressed to, then CreatePost: not a check of what it writes; not judged",
	"business/AI/aiExecutors.go:executeSendDM":                                 "GetDgraphUserInfoByUUID reads what the write is addressed to, then CreateChat: not a check of what it writes; not judged",
	"business/AI/aiExecutors.go:executeSendGroupChat":                          "GetDgraphUserInfoByUUIDs reads what the write is addressed to, then CreateChatForGroup: not a check of what it writes; not judged",
	"business/AI/meetingRecapAgent.go:deliverRecapToChannel":                   "GetBasicDgraphChannelInfoByUUID reads what the write is addressed to, then CreatePost: not a check of what it writes; not judged",
	"business/AI/meetingRecapAgent.go:deliverRecapToDM":                        "GetDgraphUserInfoByUUID reads what the write is addressed to, then CreateChat: not a check of what it writes; not judged",
	"business/AIAgent/agentAmbientPrivate.go:deliverAgentDM":                   "GetDgraphUserInfoByUUID reads what the write is addressed to, then CreateChat: not a check of what it writes; not judged",
	"business/AIAgent/agentChannel.go:SetAgentChannelMembership":               "GetAgentByID reads what the write is addressed to, then AddChannelBotMemberEdge: not a check of what it writes; not judged",
	"business/AIAgent/agentEval.go:CreateScenario":                             "CountEvalScenarios then CreateEvalScenario: a count counted apart from the write (K1's class); not judged",
	"business/AIAgent/agentLearning.go:ReviewLearning":                         "GetAgentByID reads what the write is addressed to, then Add: not a check of what it writes; not judged",
	"business/AIAgent/agentPRFeedback.go:ProposePullRequestFeedback":           "GetAgentByID reads what the write is addressed to, then CreatePendingAction: not a check of what it writes; not judged",
	"business/AICoworker/agentNote.go:postNoteAsBot":                           "GetDgraphUserInfoByUUID reads what the write is addressed to, then CreateChat: not a check of what it writes; not judged",
	"business/AICoworker/aiCoworker.go:ensureCoworkerChannelMembership":        "GetBasicDgraphChannelInfoByUUID reads what the write is addressed to, then AddChannelBotMemberEdge: not a check of what it writes; not judged",
	"business/AICoworker/aiCoworker.go:sendBotDM":                              "GetDgraphUserInfoByUUID reads what the write is addressed to, then CreateChat: not a check of what it writes; not judged",
	"business/ApiToken/apiTokenBusiness.go:MintToken":                          "GetAgentByID reads what the write is addressed to, then CreateToken: not a check of what it writes; not judged",
	"business/Board/boardBusiness.go:UpdateBoardFromCollab":                    "GetSystemBoardByUUID reads what the write is addressed to, then CreateOrUpdateDgraphBoard: not a check of what it writes; not judged",
	"business/Board/boardBusiness.go:syncBoardComment":                         "GetUserDisplayMapByUUIDs reads what the write is addressed to, then CreateBoardCommentInDgraph: not a check of what it writes; not judged",
	"business/BotPost/botPost.go:postCommentAsBot":                             "K4 safe by design: reads the post it comments on, and each call makes a new comment with its own uuid (CreateTimeOrNow, the match, picks a timestamp)",
	"business/BotPost/botPost.go:editCommentAsBot":                             "GetDgraphPostByUUID then CreateTimeOrNow, which picks a timestamp: no store write here (a name match); not judged further",
	"business/BotPost/botPost.go:postBotMessage":                               "GetBasicDgraphChannelInfoByUUID reads what the write is addressed to, then CreateOrUpdateDgraphPost: not a check of what it writes; not judged",
	"business/Calendar/eventBusiness.go:CreateEvent":                           "GetActiveDgraphUsersByUUIDsLight reads what the write is addressed to, then CreateOrUpdateDgraphEvent: not a check of what it writes; not judged",
	"business/Channel/buttons.go:Join":                                         "LIVE debt, came with the merge; V-1738",
	"business/Channel/buttons.go:addMember":                                    "LIVE debt, came with the merge; V-1738",
	"business/Channel/channelBusiness.go:UpdateChannelInfo":                    "GetChannelInfoByUUID reads what the write is addressed to, then CreateOrUpdateDgraphChannel: not a check of what it writes; not judged",
	"business/Chat/chatBusiness.go:PostChatCommentAsBot":                       "GetDgraphChatBasicByUUID reads what the write is addressed to, then CreateChatComment: not a check of what it writes; not judged",
	"business/Command/appOAuth.go:HandleOAuthCallback":                         "GetAppByID reads what the write is addressed to, then Add: not a check of what it writes; not judged",
	"business/Command/marketplace.go:InstallTemplate":                          "GetAppBySlug reads what the write is addressed to, then CreateApp: not a check of what it writes; not judged",
	"business/DataTable/dataTableBusiness.go:loadBundle":                       "CountRows then Add: a count counted apart from the write (K1's class); not judged",
	"business/DataTable/tableAIColumn.go:FillAIColumnWith":                     "CountRowsToFill then Add: a count counted apart from the write (K1's class); not judged",
	"business/DemoSeed/demoSeed.go:writeConversation":                          "demo seed, which runs alone (a first seed or the daily reset): GetBasicDgraphChannelInfoByUUID then CreatePost; not judged",
	"business/Doc/docLook.go:TrashedPageOf":                                    "CountDocBatches then Add: a count counted apart from the write (K1's class); not judged",
	"business/Doc/docTrash.go:Trash":                                           "CountDocBatches then Add: a count counted apart from the write (K1's class); not judged",
	"business/GitHub/githubBusiness.go:handleIssueEvent":                       "K4 safe by design: each delivery is claimed once by its id (GitProviders claimDelivery) and GitHub sends one opened per issue; the read is a staleness check, not of what it writes",
	"business/GitHub/githubBusiness.go:handlePullRequestEvent":                 "GetTaskLastSyncedAtByPRURL reads what the write is addressed to, then CreateGitHubTaskActivity: not a check of what it writes; not judged",
	"business/GitHub/githubBusiness.go:handleIssueCommentCreated":              "GetDgraphUserInfoByUUID reads what the write is addressed to, then CreateTaskComment: not a check of what it writes; not judged",
	"business/GitHub/githubSync.go:MapGitHubUserToOneCampUser":                 "GetIntegrationMetadataByGitHubLogin reads what the write is addressed to, then CreateExternalGitHubUser: not a check of what it writes; not judged",
	"business/GitHub/githubSync.go:syncCommentsFromGitHub":                     "GetGitHubCommentMappingsByTask reads what the write is addressed to, then CreateTaskComment: not a check of what it writes; not judged",
	"business/GitHub/landed.go:RecordLanded":                                   "GetGitHubTaskActivitiesByTaskID reads what the write is addressed to, then CreateGitHubTaskActivities: not a check of what it writes; not judged",
	"business/Import/comment_worker.go:processTaskCommentChunk":                "GetDgraphBasicTaskInfoByUUID reads what the write is addressed to, then CreateChunks: not a check of what it writes; not judged",
	"business/Import/task_worker.go:processSubtaskChunk":                       "GetDgraphBasicTaskInfoByUUID reads what the write is addressed to, then CreateChunks: not a check of what it writes; not judged",
	"business/Import/team_project_stages.go:resolveOneProject":                 "GetBasicDgraphTeamInfoByUUID reads what the write is addressed to, then CreateProject: not a check of what it writes; not judged",
	"business/Import/user_resolver.go:resolveOneUser":                          "GetUserByEmailId reads what the write is addressed to, then CreateExternalGitHubUser: not a check of what it writes; not judged",
	"business/Integration/googleCalendarBusiness.go:SyncEventToGoogleCalendar": "GetActiveDgraphUsersByUUIDsLight reads what the write is addressed to, then Insert: not a check of what it writes; not judged",
	"business/Onboarding/seed.go:postWelcome":                                  "GetBasicDgraphChannelInfoByUUID reads what the write is addressed to, then CreatePost: not a check of what it writes; not judged",
	"business/Project/report.go:BuildReport":                                   "count is a local tally and AddDate is date arithmetic: no store write (a name match)",
	"business/ProjectTemplate/store.go:Save":                                   "Count then Add: a count counted apart from the write (K1's class); not judged",
	"business/Proposal/service.go:service.Create":                              "K4 real race, tolerated: CountOpen then Insert, so creators at once can pass maxOpen (200 open on one resource) by their number; a size bound, not a gate",
	"business/SlackImport/dm_worker.go:importDMThreadReply":                    "GetDgraphChatByUUID reads what the write is addressed to, then CreateChatComment: not a check of what it writes; not judged",
	"business/SlackImport/reaction_pass.go:reactionState.writerFor":            "GetDgraphPostCommentInfoByUUID reads what the write is addressed to, then CreateOrUpdatePostCommentReaction: not a check of what it writes; not judged",
	"business/SlackImport/repair.go:moveReply":                                 "GetDgraphChatByUUID reads what the write is addressed to, then CreateChatComment: not a check of what it writes; not judged",
	"business/SlackImport/tidy.go:handOn":                                      "GetBasicDgraphChannelInfoByUUID reads what the write is addressed to, then AddChannelModeratorEdge: not a check of what it writes; not judged",
	"business/SlackImport/user_resolver.go:resolveUsers":                       "GetUserByEmailId reads what the write is addressed to, then CreateExternalGitHubUser: not a check of what it writes; not judged",
	"business/Task/taskRecurrence.go:repeatIfRecurring":                        "GetDgraphUserInfoByUUID reads what the write is addressed to, then CreateTask: not a check of what it writes; not judged",
	"business/Thread/docResource.go:docResource.Post":                          "GetBasicDgraphDocByUUID reads what the write is addressed to, then CreateDocComment: not a check of what it writes; not judged",
	"business/Transcription/transcriptionBusiness.go:loadAll":                  "GetMultipleConfigsByKeys reads what the write is addressed to, then Add: not a check of what it writes; not judged",
	"business/User/handles.go:RenameMember":                                    "GetDgraphUserInfoByUUID reads what the write is addressed to, then CreateOrUpdateDgraphUser: not a check of what it writes; not judged",
	"business/User/userBusiness.go:writeDgraphUser":                            "GetDgraphUserInfoByUUID reads what the write is addressed to, then CreateOrUpdateDgraphUser: not a check of what it writes; not judged",
	"models/postgres/CalendarV2/oooModel.go:SetOOORule":                        "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/CalendarV2/reminderModel.go:SetReminders":                 "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/CallState/breakoutModel.go:SetBreakouts":                  "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/Cycle/cycleModel.go:SetTasks":                             "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/Import/importModel.go:SetStatusMappings":                  "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/Import/importModel.go:SetPriorityMappings":                "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/Milestone/milestoneModel.go:SetTasks":                     "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/PersonalAlert/personalAlertModel.go:SetKeywords":          "K4 real race, harmless: one person's two saves at once keep both lists, or the second fails on the (user_id, lower(keyword)) index; never a duplicate keyword",
	"models/postgres/PersonalAlert/personalAlertModel.go:SetVIPs":              "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/ProjectPlan/planModel.go:Save":                            "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/SlackBridge/slackBridgeModel.go:SaveBridge":               "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/TaskField/taskFieldModel.go:SetValue":                     "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/User/totpModel.go:ConfirmTOTPEnrollment":                  "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
	"models/postgres/WhoKnows/optOutModel.go:SetListed":                        "replaces a set (DELETE then INSERT in one transaction, no lock): two replaces at once can keep both, as the poll did (V-1599); not judged",
}

var checkThenActRoots = []string{"../business", "../domain", "../models"}

// checkThenActModule is the module path, to tell a domain package's import.
const checkThenActModule = "github.com/akashc777/OneCamp"

type checkThenActUnit struct {
	key         string
	matched     bool
	claimed     bool
	read, write string
	calls       map[string]bool
}

// checkThenActScan parses every non-test Go file under the roots, once per
// test binary's call, and classifies each function.
func checkThenActScan(t *testing.T) []checkThenActUnit {
	t.Helper()
	var paths []string
	for _, root := range checkThenActRoots {
		if _, err := os.Stat(root); err != nil {
			t.Fatalf("scan root %s missing, so this check would scan nothing: %v", root, err)
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if name := d.Name(); name == "testdata" || name == "vendor" || name == "node_modules" {
					return fs.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
				paths = append(paths, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	sort.Strings(paths)
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	queries := map[string]string{}
	for _, path := range paths {
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		rel := strings.TrimPrefix(filepath.ToSlash(path), "../")
		files[rel] = f
		if strings.HasPrefix(rel, "domain/") {
			checkThenActQueryTexts(f, checkThenActModule+"/"+filepath.ToSlash(filepath.Dir(rel)), queries)
		}
	}
	seams := map[string]map[string]string{}
	for rel, f := range files {
		dir := filepath.Dir(rel)
		if seams[dir] == nil {
			seams[dir] = map[string]string{}
		}
		checkThenActSeams(f, seams[dir])
	}
	var units []checkThenActUnit
	for _, path := range paths {
		rel := strings.TrimPrefix(filepath.ToSlash(path), "../")
		units = append(units, checkThenActFile(rel, files[rel], queries, seams[filepath.Dir(rel)])...)
	}
	return units
}

// checkThenActSeams adds each package-level variable of f bound to a claim
// (var claimX = model.ClaimX, or a func literal that calls one: a seam a test
// can swap) to seams, so a call through it holds that claim. A function
// declared in the package is not a seam: it is a unit of its own.
func checkThenActSeams(f *ast.File, seams map[string]string) {
	for _, decl := range f.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, spec := range g.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				switch v := vs.Values[i].(type) {
				case *ast.SelectorExpr:
					if checkThenActClaim(v.Sel.Name) {
						seams[name.Name] = v.Sel.Name
					}
				case *ast.FuncLit:
					ast.Inspect(v.Body, func(n ast.Node) bool {
						if call, ok := n.(*ast.CallExpr); ok {
							if c := checkThenActCallName(call); checkThenActClaim(c) {
								seams[name.Name] = c
							}
						}
						return true
					})
				}
			}
		}
	}
}

// checkThenActQueryTexts adds each package-level string constant or variable
// of a domain file to queries, keyed "importpath.Name".
func checkThenActQueryTexts(f *ast.File, importPath string, queries map[string]string) {
	for _, decl := range f.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || (g.Tok != token.CONST && g.Tok != token.VAR) {
			continue
		}
		for _, spec := range g.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					if s, ok := checkThenActString(vs.Values[i]); ok {
						queries[importPath+"."+name.Name] = s
					}
				}
			}
		}
	}
}

// checkThenActString is the value of a string literal or a sum of them.
func checkThenActString(e ast.Expr) (string, bool) {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(v.Value)
		return s, err == nil
	case *ast.ParenExpr:
		return checkThenActString(v.X)
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return "", false
		}
		a, ok := checkThenActString(v.X)
		if !ok {
			return "", false
		}
		b, ok := checkThenActString(v.Y)
		return a + b, ok
	}
	return "", false
}

const (
	ctaRead = iota + 1
	ctaWrite
	ctaInsert // a write that is an Insert*/Create* or an INSERT, which a Delete* before it makes a check-then-write
	ctaDelete
	ctaClaim
)

type checkThenActEvent struct {
	pos  token.Pos
	kind int
	name string
}

// checkThenActFile classifies every function declared in f, rel its path
// from the repository root.
func checkThenActFile(rel string, f *ast.File, queries, seams map[string]string) []checkThenActUnit {
	imports := map[string]string{}
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		name := path[strings.LastIndex(path, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = path
	}
	var units []checkThenActUnit
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		u := checkThenActUnit{key: rel + ":" + checkThenActFuncName(fn), calls: map[string]bool{}}
		var events []checkThenActEvent
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name := checkThenActCallName(call); name != "" {
				u.calls[name] = true
				if id, ok := call.Fun.(*ast.Ident); ok && seams[id.Name] != "" {
					events = append(events, checkThenActEvent{call.Rparen, ctaClaim, id.Name})
				}
				for _, kind := range checkThenActKinds(name) {
					events = append(events, checkThenActEvent{call.Rparen, kind, name})
				}
			}
			for _, arg := range call.Args {
				switch a := arg.(type) {
				case *ast.BasicLit:
					if s, ok := checkThenActString(a); ok {
						switch sql := strings.ToUpper(strings.TrimSpace(s)); {
						case strings.HasPrefix(sql, "INSERT "):
							events = append(events, checkThenActEvent{call.Rparen, ctaWrite, "INSERT"}, checkThenActEvent{call.Rparen, ctaInsert, "INSERT"})
						case strings.HasPrefix(sql, "DELETE "):
							events = append(events, checkThenActEvent{call.Rparen, ctaDelete, "DELETE"})
						}
					}
				case *ast.SelectorExpr:
					if x, ok := a.X.(*ast.Ident); ok {
						if text, ok := queries[imports[x.Name]+"."+a.Sel.Name]; ok && strings.Contains(strings.ToUpper(text), "ON CONFLICT") {
							events = append(events, checkThenActEvent{call.Rparen, ctaClaim, x.Name + "." + a.Sel.Name})
						}
					}
				}
			}
			return true
		})
		sort.SliceStable(events, func(i, j int) bool { return events[i].pos < events[j].pos })
		var check *checkThenActEvent
		var deleted *checkThenActEvent
		for i := range events {
			e := &events[i]
			switch e.kind {
			case ctaClaim:
				u.claimed = true
			case ctaRead:
				if check == nil {
					check = e
				}
			case ctaDelete:
				if deleted == nil {
					deleted = e
				}
			case ctaWrite:
				if check != nil && !u.matched {
					u.matched, u.read, u.write = true, check.name, e.name
				}
			case ctaInsert:
				if deleted != nil && !u.matched {
					u.matched, u.read, u.write = true, deleted.name, e.name
				}
			}
		}
		units = append(units, u)
	}
	return units
}

// checkThenActFuncName is Func, or Type.Method for a method.
func checkThenActFuncName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	typ := fn.Recv.List[0].Type
	for {
		switch v := typ.(type) {
		case *ast.StarExpr:
			typ = v.X
			continue
		case *ast.IndexExpr:
			typ = v.X
			continue
		case *ast.IndexListExpr:
			typ = v.X
			continue
		case *ast.Ident:
			return v.Name + "." + fn.Name.Name
		}
		return fn.Name.Name
	}
}

// checkThenActCallName is the called function's own name: f, pkg.F, x.M,
// pkg.F[T] all give their last name.
func checkThenActCallName(call *ast.CallExpr) string {
	fun := call.Fun
	for {
		switch v := fun.(type) {
		case *ast.ParenExpr:
			fun = v.X
			continue
		case *ast.IndexExpr:
			fun = v.X
			continue
		case *ast.IndexListExpr:
			fun = v.X
			continue
		case *ast.Ident:
			return v.Name
		case *ast.SelectorExpr:
			return v.Sel.Name
		}
		return ""
	}
}

// checkThenActKinds classifies a called name. Each spelling is a word at a
// camel-case boundary (Add, not Address; Claim, not Claims), and each has an
// example in TestCheckThenActClassifierExamples.
func checkThenActKinds(name string) []int {
	var kinds []int
	if checkThenActRead(name) {
		kinds = append(kinds, ctaRead)
	}
	if checkThenActWrite(name) {
		kinds = append(kinds, ctaWrite)
		if ctaWord(name, "Insert") || ctaWord(name, "Create") {
			kinds = append(kinds, ctaInsert)
		}
	}
	if ctaWord(name, "Delete") {
		kinds = append(kinds, ctaDelete)
	}
	if checkThenActClaim(name) {
		kinds = append(kinds, ctaClaim)
	}
	return kinds
}

// checkThenActRead: Count*, count*, Exists*, exists*, Get*By*,
// Running*Exists, and the two spellings the fixed sites read with:
// checkRunning* (the archive) and taken (the booking model's clash check).
func checkThenActRead(name string) bool {
	switch {
	case ctaWord(name, "Count"), ctaWord(name, "count"), ctaWord(name, "Exists"), ctaWord(name, "exists"):
		return true
	case ctaWord(name, "Get") && ctaHasWord(name[len("Get"):], "By"):
		return true
	case ctaWord(name, "Running") && strings.HasSuffix(name, "Exists"):
		return true
	case ctaWord(name, "checkRunning"), name == "taken":
		return true
	}
	return false
}

// checkThenActWrite: Create*, Insert*, Add*, Book*, make*Task.
func checkThenActWrite(name string) bool {
	switch {
	case ctaWord(name, "Create"), ctaWord(name, "Insert"), ctaWord(name, "Add"), ctaWord(name, "Book"):
		return true
	case ctaWord(name, "make") && strings.HasSuffix(name, "Task"):
		return true
	}
	return false
}

// checkThenActClaim: Capped, LockXact, TryAdvisoryLock, WithSeat, Claim*.
func checkThenActClaim(name string) bool {
	switch name {
	case "Capped", "LockXact", "TryAdvisoryLock", "WithSeat":
		return true
	}
	return ctaWord(name, "Claim")
}

// ctaWord says whether name starts with the word w: w is the whole name or is
// followed by an upper-case letter, a digit or an underscore.
func ctaWord(name, w string) bool {
	if !strings.HasPrefix(name, w) {
		return false
	}
	if len(name) == len(w) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(name[len(w):])
	return unicode.IsUpper(r) || unicode.IsDigit(r) || r == '_'
}

// ctaHasWord says whether s holds the word w at a camel-case boundary.
func ctaHasWord(s, w string) bool {
	for i := 0; i+len(w) <= len(s); i++ {
		if ctaWord(s[i:], w) {
			return true
		}
	}
	return false
}

// TestCheckThenActClassifierExamples is the guard's own test: each spelling,
// and a check-then-insert the guard must report.
func TestCheckThenActClassifierExamples(t *testing.T) {
	const src = `package fixture

import (
	"context"

	fixDomain "github.com/akashc777/OneCamp/domain/Fixture"
	"github.com/akashc777/OneCamp/models/pgexec"
)

func CheckThenInsert(ctx context.Context) error {
	n, err := store.CountInvites(ctx)
	if err != nil || n > 0 {
		return err
	}
	return store.InsertInvite(ctx)
}

func CheckThenInsertClaimed(ctx context.Context) error {
	return pgexec.InTx(ctx, func(ctx context.Context) error {
		if err := pgexec.LockXact(ctx, "invites:a"); err != nil {
			return err
		}
		if n, _ := store.CountInvites(ctx); n > 0 {
			return nil
		}
		return store.InsertInvite(ctx)
	})
}

func InsertThenCount(ctx context.Context) { store.InsertInvite(ctx); store.CountInvites(ctx) }

func GetByThenAdd(ctx context.Context) { u := store.GetUserByEmail(ctx); store.AddMember(ctx, u) }

func GetThenAddress(ctx context.Context) { u := store.GetUserByEmail(ctx); store.Address(ctx, u) }

func GetBytesThenAdd(ctx context.Context) { b := buf.GetBytes(); store.AddMember(ctx, b) }

func ExistsThenCreate(ctx context.Context) { if !store.ExistsByName(ctx) { store.CreateJob(ctx) } }

func RunningThenCreate(ctx context.Context) { if !store.RunningJobExists(ctx) { store.CreateJob(ctx) } }

func ArchiveSpelling(ctx context.Context) { checkRunningArchiveJob(ctx); store.CreateJob(ctx) }

func countThenTask(ctx context.Context) { countSince(ctx); makeTask(ctx) }

func countThenBook(ctx context.Context) { store.CountRecentByEmail(ctx); store.BookSlot(ctx) }

func countThenBooking(ctx context.Context) { store.CountRecentByEmail(ctx); store.BookingPage(ctx) }

func BookingSpelling(ctx context.Context) { taken(ctx); tx.QueryRowContext(ctx, ` + "`\n\t\tINSERT INTO bookings (id) VALUES ($1)`" + `) }

func PollSpelling(ctx context.Context) {
	tx.ExecContext(ctx, ` + "`DELETE FROM poll_votes WHERE poll_id = $1`" + `)
	tx.ExecContext(ctx, ` + "`INSERT INTO poll_votes (poll_id) VALUES ($1)`" + `)
}

func DeleteThenCreate(ctx context.Context) { store.DeleteVotes(ctx); store.CreateVote(ctx) }

func DeleteThenAdd(ctx context.Context) { store.DeleteVotes(ctx); store.AddVote(ctx) }

func OnConflictDomain(ctx context.Context) { store.CountInvites(ctx); pgexec.Exec(ctx, fixDomain.InsertOnce); store.AddMember(ctx) }

func OnConflictLiteral(ctx context.Context) { store.CountInvites(ctx); pgexec.Exec(ctx, "INSERT INTO t VALUES (1) ON CONFLICT DO NOTHING") }

func PlainDomain(ctx context.Context) { store.CountInvites(ctx); store.InsertInvite(ctx); pgexec.Exec(ctx, fixDomain.SelectAll) }

func ClaimedByModel(ctx context.Context) { store.ClaimRun(ctx); store.CountInvites(ctx); store.CreateJob(ctx) }

func claimFilesIsNotAClaim(ctx context.Context) { countSince(ctx); claimFiles(ctx); makeTask(ctx) }

func claimFiles(ctx context.Context) { store.Claim(ctx) }

var claimSeat = func(ctx context.Context) error { return store.ClaimSeat(ctx) }

var claimPlace = store.ClaimPlace

var countPlaces = store.CountPlaces

func SeamClaim(ctx context.Context) { claimSeat(ctx); store.GetUserByUUID(ctx); makeTask(ctx) }

func SeamAliasClaim(ctx context.Context) { claimPlace(ctx); store.CountInvites(ctx); store.CreateJob(ctx) }

func SeamNotAClaim(ctx context.Context) { countPlaces(ctx); store.GetUserByUUID(ctx); makeTask(ctx) }

func ClaimsIsNotAClaim(ctx context.Context) { jwt.Claims(); store.CountInvites(ctx); store.CreateJob(ctx) }

func CappedClaim(ctx context.Context) {
	pgexec.Capped(ctx, "k", 1, func(ctx context.Context) (int, error) { return store.CountInvites(ctx) }, func(ctx context.Context) error { return store.InsertInvite(ctx) })
}

func SeatClaim(ctx context.Context) { WithSeat(ctx); store.CountInvites(ctx); store.CreateJob(ctx) }

func TryClaim(ctx context.Context) { pgexec.TryAdvisoryLock(ctx, 1); store.CountInvites(ctx); store.CreateJob(ctx) }

func GenericClaim(ctx context.Context) { pgexec.LockXact[string](ctx, "k"); store.CountInvites(ctx); store.CreateJob(ctx) }

func ReadInsideWrite(ctx context.Context) { store.InsertInvite(ctx, store.GetUserByEmail(ctx)) }

func (s *Store) MethodCheck(ctx context.Context) { s.CountInvites(ctx); s.InsertInvite(ctx) }
`
	f, err := parser.ParseFile(token.NewFileSet(), "fixture.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	queries := map[string]string{
		checkThenActModule + "/domain/Fixture.InsertOnce": "INSERT INTO t VALUES (1) ON CONFLICT DO NOTHING",
		checkThenActModule + "/domain/Fixture.SelectAll":  "SELECT * FROM t",
	}
	got := map[string]checkThenActUnit{}
	seams := map[string]string{}
	checkThenActSeams(f, seams)
	for _, u := range checkThenActFile("fixture/fixture.go", f, queries, seams) {
		got[strings.TrimPrefix(u.key, "fixture/fixture.go:")] = u
	}
	// fails: matched and not claimed; passes: matched and claimed; none: not matched.
	want := map[string]string{
		"CheckThenInsert":        "fails",
		"CheckThenInsertClaimed": "passes",
		"InsertThenCount":        "none",
		"GetByThenAdd":           "fails",
		"GetThenAddress":         "none",
		"GetBytesThenAdd":        "none",
		"ExistsThenCreate":       "fails",
		"RunningThenCreate":      "fails",
		"ArchiveSpelling":        "fails",
		"countThenTask":          "fails",
		"countThenBook":          "fails",
		"countThenBooking":       "none",
		"BookingSpelling":        "fails",
		"PollSpelling":           "fails",
		"DeleteThenCreate":       "fails",
		"DeleteThenAdd":          "none",
		"OnConflictDomain":       "passes",
		"OnConflictLiteral":      "fails",
		"PlainDomain":            "fails",
		"ClaimedByModel":         "passes",
		"claimFilesIsNotAClaim":  "fails",
		"claimFiles":             "none",
		"SeamClaim":              "passes",
		"SeamAliasClaim":         "passes",
		"SeamNotAClaim":          "fails",
		"ClaimsIsNotAClaim":      "fails",
		"CappedClaim":            "passes",
		"SeatClaim":              "passes",
		"TryClaim":               "passes",
		"GenericClaim":           "passes",
		"ReadInsideWrite":        "fails",
		"Store.MethodCheck":      "fails",
	}
	if len(got) != len(want) {
		t.Errorf("fixture has %d functions, want lists %d", len(got), len(want))
	}
	for name, w := range want {
		u, ok := got[name]
		if !ok {
			t.Errorf("%s: not scanned", name)
			continue
		}
		g := "none"
		if u.matched {
			g = "fails"
			if u.claimed {
				g = "passes"
			}
		}
		if g != w {
			t.Errorf("%s: %s (read %q, write %q), want %s", name, g, u.read, u.write, w)
		}
	}
}
