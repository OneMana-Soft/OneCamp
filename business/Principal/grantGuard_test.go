package business

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The one member check: every path that gives a person access to something
// asks OnlyMembers (a yes or no for the people it is given) or MembersAmong
// (its filter form, for a list of people to offer) of the people it admits.
//
// memberChecks names, for each such path, the function (or the package
// variable a seam keeps it in) that asks it. Its body must name the check.
var memberChecks = []struct{ file, name, path string }{
	{"business/Board/roles.go", "grantRefusal", "a board's roles"},
	{"business/Doc/docAccessApply.go", "MembersOnly", "a doc's levels, its invites and answered requests"},
	{"business/DataTable/editAccess.go", "checkEditingChange", "S1 a table's editors"},
	{"business/Access/resolver.go", "Transfer", "S2 a doc handed to a new owner"},
	{"business/Calendar/store.go", "membersNow", "S3 a calendar shared, laid over or fed"},
	{"business/Channel/channelBusiness.go", "MayAdd", "S4 a channel's members"},
	{"business/Doc/docBusiness.go", "SearchUsersForDoc", "S5 the people a doc's share picker offers"},
	{"business/Board/boardBusiness.go", "SearchUsersForBoard", "the people a board's share picker offers"},
	{"business/Departed/departed.go", "onlyMembers", "a departed person's docs and boards handed on"},
	{"business/Calendar/attendance.go", "invitable", "S7 an event's guests named by account"},
	{"business/User/userBusiness.go", "UsersListNotExistInGivenChannel", "S8 the people a channel's add picker offers"},
	{"business/Principal/grant.go", "IsAMember", "one person, by their id (no id is no one)"},
	{"business/Principal/grant.go", "MayBeGiven", "the one check a place or a role asks of the person given it"},
	{"business/Channel/channelBusiness.go", "AddChannelModeratorEdge", "T1 a channel's managers"},
	{"business/Project/roles.go", "setRole", "a project's roles, when one is raised or a workspace role is given"},
	{"business/Project/projectBusiness.go", "AddAdminMemberToProject", "an imported project's admins"},
	{"business/Team/teamBusiness.go", "AddAdminMemberToTeam", "a team's admins"},
	{"business/User/userBusiness.go", "MakeAdmin", "a workspace's admins"},
	{"business/Team/teamBusiness.go", "AddLiveMemberToTeam", "a team's members"},
	{"business/Project/projectBusiness.go", "AddLiveMemberToProject", "a project's members"},
	{"business/Conversation/groups.go", "peopleToAdd", "a group's new people"},
	{"business/Guest/invite.go", "addressRefusal", "a board guest's address: a member's goes on as a person, a deactivated one's is refused"},
}

// grantVerb is a function name that gives, offers or hands someone access.
var grantVerb = regexp.MustCompile(`^(Share[A-Z]?\w*|\w*Grant\w*|Invite\w*|Add\w*Member\w*|AddPeople|AddParticipant\w*|Transfer\w*|SetEditing|HandOver|Recover|SearchUsersFor\w*|UsersListNot\w*)$`)

// roleVerb is a function name that changes what someone may do with a thing
// or in a place: a role, an access level, a permission, a manager's, a
// lead's, a host's or an admin's place, or who a thing is shared with. Its
// verbs are every way this code says it (a role changed, assigned or toggled,
// access given, edited or answered among them), each named in
// TestTheGuardSeesEveryRoleChange.
var roleVerb = regexp.MustCompile(`^(Update|Set|Add|Promote|Make|Become|Create|Change|Assign|Give|Toggle|Edit|Answer)\w*(Permission|Access|Role|Moderator|Admin|Owner|Sharing|Manager|Lead|Host)\w*$`)

// grantFuncs is every function in business/ and controllers/ whose name is a
// grant verb or a role verb, and why it is safe: "checked" when it is a memberChecks entry
// or reaches one along the calls reaches names (both proved on the syntax
// tree), otherwise the reason it admits no one the check would refuse. A new
// one must be added here, with its reason, before it can land.
var grantFuncs = map[string]string{
	"business/Access/expiry.go EndDueGrants":                                       "takes access away",
	"business/Access/expiry.go endGrant":                                           "takes access away",
	"business/Access/invite.go Invite":                                             "checked: the resolver's change (MembersOnly)",
	"business/Access/level/level.go InviteRefusal":                                 "pure words for a level",
	"business/Access/recover.go Recover":                                           "the write behind its one caller, HandOver, which asks onlyMembers first",
	"business/Access/resolver.go Transfer":                                         "checked",
	"business/Calendar/calendars.go Share":                                         "checked: membersNow",
	"business/Calendar/calendars.go Shares":                                        "reads who a calendar is shared with",
	"business/Calendar/rsvp.go InviteeAt":                                          "reads an invitee's answer",
	"business/CallInvite/callInvite.go Invite":                                     "rings a place's own people",
	"business/CallState/board.go BoardGrant":                                       "a call's board for the people in the call",
	"business/CallState/board.go MemberBoardGrant":                                 "a call's board for the people in the call",
	"business/Channel/channelBusiness.go AddChannelBotMemberEdge":                  "an agent's own bot, placed by its admin's scope",
	"business/Channel/channelBusiness.go AddChannelMemberEdge":                     "the write: its callers check (MayAdd, a join by the asker, imports)",
	"business/Channel/buttons.go AddMember":                                        "checked: MayAdd (the add button and /invite)",
	"business/Conversation/groups.go AddPeople":                                    "checked: peopleToAdd asks MembersOf of the batch",
	"business/Conversation/groups.go ShareChoices":                                 "reads where a conversation may be shared",
	"business/DataTable/editAccess.go needsGrant":                                  "pure",
	"business/DataTable/editAccess.go SetEditing":                                  "checked: checkEditingChange",
	"business/Departed/departed.go HandOver":                                       "checked: onlyMembers",
	"business/Doc/docReaders.go withEndedGrants":                                   "reads ended grants",
	"business/Doc/docBusiness.go SearchUsersForDoc":                                "checked",
	"business/Board/boardBusiness.go SearchUsersForBoard":                          "checked",
	"business/Guest/guestBusiness.go ForgetGrantsOf":                               "takes access away",
	"business/Guest/guestBusiness.go ListActiveGrants":                             "reads guests' grants",
	"business/Guest/guestBusiness.go RevokeGrant":                                  "takes access away",
	"business/Guest/guestBusiness.go RevokeGrants":                                 "takes access away",
	"business/Guest/guestResourceBusiness.go CreateResourceGrant":                  "a guest link: outside guests on purpose, under the guest policy",
	"business/Guest/invite.go InviteDays":                                          "pure: how long an invite lasts, gives no one anything",
	"business/Guest/invite.go InviteToBoard":                                       "checked: addressRefusal asks MembersAmong of the address's own accounts; an outsider is a guest on purpose",
	"business/Board/guestInvite.go InviteRoleRefusal":                              "pure: the status an asked guest role gets (level's words), gives no one anything",
	"business/Guest/guestResourceBusiness.go SharedTitle":                          "reads a title",
	"business/Guest/guestResourceBusiness.go ValidateCollabGrant":                  "checks a guest's link",
	"business/Guest/guestResourceBusiness.go ValidateResourceGrant":                "checks a guest's link",
	"business/MCPServer/oauth/oauth.go endGrant":                                   "takes access away",
	"business/Milestone/milestone.go Share":                                        "shows a milestone in another project: no person",
	"business/Poll/call.go ShareResults":                                           "posts results to the call: no person",
	"business/Project/projectBusiness.go AddAdminMemberToProject":                  "checked: an import's project admins ask MayBeGiven",
	"business/Project/projectBusiness.go AddMemberToProject":                       "unasked: the route adds through AddLiveMemberToProject; an import copies who was on the project on purpose (a deactivated match keeps their history); the demo seeds live people",
	"business/Project/projectBusiness.go AddLiveMemberToProject":                   "checked: asks MayBeGiven before the row and the edges",
	"business/Team/teamBusiness.go AddAdminMemberToTeam":                           "checked: asks MayBeGiven before the admin edge",
	"business/Team/teamBusiness.go AddMemberToTeam":                                "unasked: the route adds through AddLiveMemberToTeam; an import copies who was on the team on purpose (a deactivated match keeps their history); the demo seeds live people",
	"business/Team/teamBusiness.go AddLiveMemberToTeam":                            "checked: asks MayBeGiven before the member edge",
	"business/User/invitationEmail.go InviterName":                                 "email words",
	"business/User/invitationEmail.go InviteSender":                                "email words",
	"business/User/invitationEmail.go InviteSubject":                               "email words",
	"business/User/invitationEmail.go InviteTemplate":                              "email words",
	"controllers/Calendar/eventsController.go ShareCalendar":                       "checked: Calendar Share",
	"controllers/Calls/callsInvite.go InviteToCall":                                "rings a place's own people",
	"controllers/Channel/channelController.go AddChannelMember":                    "checked: AddMember, the add button's one path with /invite",
	"controllers/Conversation/conversationController.go AddParticipantToGroupChat": "checked: through the business's AddPeople",
	"controllers/Conversation/conversationController.go AddPeople":                 "checked: through the business's AddPeople",
	"controllers/Departed/departedController.go HandOver":                          "checked: HandOver",
	"controllers/Doc/docAccessController.go TransferDoc":                           "checked: Transfer",
	"controllers/Doc/docChromeController.go InviteToDoc":                           "checked: the resolver's change (MembersOnly)",
	"controllers/Doc/docController.go SearchUsersForDoc":                           "checked: SearchUsersForDoc",
	"controllers/Board/boardController.go SearchUsersForBoard":                     "checked: SearchUsersForBoard",
	"controllers/Guest/guestController.go channelGrant":                            "a guest link: outside guests on purpose",
	"controllers/Guest/guestBoardInvite.go InviteBoardGuest":                       "checked: through the business's InviteToBoard",
	"controllers/Guest/guestController.go ListGuestGrants":                         "reads guests' grants",
	"controllers/Guest/guestController.go RevokeGuestGrant":                        "takes access away",
	"controllers/Milestone/milestoneController.go ShareMilestone":                  "shows a milestone in another project: no person",
	"controllers/Project/projectController.go AddAdminMemberToProject":             "checked: through SetRole, which asks MayBeGiven of a raise",
	"controllers/Project/projectController.go AddMemberToProject":                  "checked: through the business's AddLiveMemberToProject",
	"controllers/Team/teamController.go AddAdminMemberToTeam":                      "checked: through the business's AddAdminMemberToTeam",
	"controllers/Team/teamController.go AddMemberToTeam":                           "checked: through the business's AddLiveMemberToTeam",
	"business/User/userBusiness.go UsersListNotExistInGivenChannel":                "checked",
	"controllers/User/userController.go UsersListNotBelongToChannelId":             "checked: UsersListNotExistInGivenChannel",
	// Role verbs (roleVerb).
	"business/App/app.go SetAccess":                                 "an app's scopes and places: gives no person anything",
	"business/Board/boardBusiness.go UpdateBoardPermissions":        "checked: grantRefusal",
	"business/Calendar/bookingTeam.go AnswerBookingHost":            "the person answers their own host row on a booking page (accept or leave): it seats no one new, and the owner's host list is read through EligibleHosts",
	"business/CallState/changes.go SetRole":                         "a live call's part, for someone already connected to the call (CallControl's rule): no workspace role",
	"business/Channel/channelBusiness.go AddChannelModeratorEdge":   "checked: asks MayBeGiven before the manager edge",
	"business/Doc/docAccessApply.go SettleAccessIndexes":            "takes away: search entries settled after access is taken",
	"business/Doc/docBusiness.go UpdateDocPermissions":              "checked: MembersOnly",
	"business/Doc/docHost.go SetHostRule":                           "the doc host rule, set once from business/Access's init: gives no person anything",
	"business/Project/roles.go SetRole":                             "checked: through setRole, which asks MayBeGiven (its seam) of a raise; a role taken down asks nothing",
	"business/Project/roles.go SetCustomRole":                       "checked: through setRole, which asks MayBeGiven (its seam) of every workspace role given, whatever the person held",
	"controllers/WorkRole/workRoleController.go CreateWorkRole":     "a workspace admin's new role: what a member holding it may do, never above a member; it admits no one (SetCustomRole gives it, through setRole's MayBeGiven)",
	"controllers/WorkRole/workRoleController.go UpdateWorkRole":     "a workspace admin's change to what a role adds, never above a member; it admits no one: only those it was given to hold it, each asked MayBeGiven by setRole",
	"business/Project/roles.go SettleRoles":                         "takes away: brings rows and edges toward the lower",
	"business/Settings/settingsBusiness.go SetGuestAccessEnabled":   "a workspace setting: gives no person anything",
	"business/Team/teamBusiness.go BecomeAdmin":                     "the asker themself, a signed-in workspace admin (a session is a live member's)",
	"business/User/userBusiness.go CreateAdminUser":                 "the first admin's setup and the directory's sign-in: the signed-in person; the admin screen goes through MakeAdmin",
	"business/User/userBusiness.go MakeAdmin":                       "checked: asks MayBeGiven before the admin row",
	"controllers/App/appIdentityController.go SetAccess":            "an app's scopes and places: gives no person anything",
	"controllers/Board/boardController.go UpdateBoardPermissions":   "checked: through the business's UpdateBoardPermissions",
	"controllers/Channel/channelController.go AddChannelModerators": "checked: through AddChannelModeratorEdge",
	"controllers/Doc/docAccessController.go AnswerDocAccess":        "checked: through accessBusiness.Answer's apply",
	"controllers/Doc/docAccessController.go UpdateDocAccess":        "checked: through accessBusiness.Apply",
	"controllers/Doc/docAccessController.go UpdateDocSharing":       "checked: through accessBusiness.Apply",
	"controllers/Doc/docController.go UpdateDocPermissions":         "checked: hands the request to UpdateDocSharing",
	"controllers/Project/roleController.go SetMemberRole":           "checked: through SetRole, which asks MayBeGiven of a raise",
	"controllers/Team/stewardController.go MakeMeTeamAdmin":         "the asker themself (BecomeAdmin), a signed-in workspace admin",
	"controllers/User/userController.go CreateAdmin":                "checked: through MakeAdmin",
}

// reaches is the call path behind every "checked" grantFuncs entry that is
// not a memberChecks entry itself: the call its code makes (a selector chain,
// or a plain name it calls) and the function, method or seam variable that
// call lands in, "file name" as grantFuncs spells it. Each hop is read from
// the syntax tree, the call's package must be the one that declares where it
// lands, and every path ends at a memberChecks entry.
var reaches = map[string]struct{ call, to string }{
	"business/Access/invite.go Invite":                                             {"apply", "business/Access/resolver.go apply"},
	"business/Access/resolver.go apply":                                            {"docBusiness.MembersOnly", "business/Doc/docAccessApply.go MembersOnly"},
	"business/Calendar/calendars.go Share":                                         {"s.store.membersNow", "business/Calendar/store.go membersNow"},
	"business/DataTable/editAccess.go SetEditing":                                  {"checkEditingChange", "business/DataTable/editAccess.go checkEditingChange"},
	"business/Departed/departed.go HandOver":                                       {"onlyMembers", "business/Departed/departed.go onlyMembers"},
	"controllers/Calendar/eventsController.go ShareCalendar":                       {"business.Events.Share", "business/Calendar/calendars.go Share"},
	"controllers/Channel/channelController.go AddChannelMember":                    {"business.AddMember", "business/Channel/buttons.go AddMember"},
	"business/Channel/buttons.go AddMember":                                        {"addMember", "business/Channel/buttons.go addMember"},
	"business/Channel/buttons.go addMember":                                        {"MayAdd", "business/Channel/channelBusiness.go MayAdd"},
	"controllers/Departed/departedController.go HandOver":                          {"handOver", "controllers/Departed/departedController.go handOver"},
	"controllers/Departed/departedController.go handOver":                          {"departedBusiness.HandOver", "business/Departed/departed.go HandOver"},
	"controllers/Doc/docAccessController.go TransferDoc":                           {"accessBusiness.Rules.Transfer", "business/Access/resolver.go Transfer"},
	"controllers/Doc/docChromeController.go InviteToDoc":                           {"accessBusiness.Invite", "business/Access/invite.go Invite"},
	"controllers/Doc/docController.go SearchUsersForDoc":                           {"business.SearchUsersForDoc", "business/Doc/docBusiness.go SearchUsersForDoc"},
	"controllers/Board/boardController.go SearchUsersForBoard":                     {"business.SearchUsersForBoard", "business/Board/boardBusiness.go SearchUsersForBoard"},
	"controllers/User/userController.go UsersListNotBelongToChannelId":             {"business.UsersListNotExistInGivenChannel", "business/User/userBusiness.go UsersListNotExistInGivenChannel"},
	"controllers/Channel/channelController.go AddChannelModerators":                {"business.AddChannelModeratorEdge", "business/Channel/channelBusiness.go AddChannelModeratorEdge"},
	"business/SlackImport/tidy.go handOn":                                          {"channelBusiness.AddChannelModeratorEdge", "business/Channel/channelBusiness.go AddChannelModeratorEdge"},
	"business/Channel/channelBusiness.go MayAdd":                                   {"principalBusiness.MayBeGiven", "business/Principal/grant.go MayBeGiven"},
	"controllers/Project/roleController.go SetMemberRole":                          {"business.SetRole", "business/Project/roles.go SetRole"},
	"controllers/Project/projectController.go AddAdminMemberToProject":             {"business.SetRole", "business/Project/roles.go SetRole"},
	"business/Project/roles.go SetRole":                                            {"setRole", "business/Project/roles.go setRole"},
	"business/Project/roles.go SetCustomRole":                                      {"setRole", "business/Project/roles.go setRole"},
	"business/Import/team_project_stages.go projectJoins":                          {"projectBusiness.AddAdminMemberToProject", "business/Project/projectBusiness.go AddAdminMemberToProject"},
	"controllers/Team/teamController.go AddAdminMemberToTeam":                      {"business.AddAdminMemberToTeam", "business/Team/teamBusiness.go AddAdminMemberToTeam"},
	"controllers/Team/teamController.go AddMemberToTeam":                           {"business.AddLiveMemberToTeam", "business/Team/teamBusiness.go AddLiveMemberToTeam"},
	"controllers/Project/projectController.go AddMemberToProject":                  {"business.AddLiveMemberToProject", "business/Project/projectBusiness.go AddLiveMemberToProject"},
	"business/Conversation/groups.go AddPeople":                                    {"peopleToAdd", "business/Conversation/groups.go peopleToAdd"},
	"controllers/Conversation/conversationController.go AddPeople":                 {"conversationBusiness.AddPeople", "business/Conversation/groups.go AddPeople"},
	"controllers/Conversation/conversationController.go AddParticipantToGroupChat": {"conversationBusiness.AddPeople", "business/Conversation/groups.go AddPeople"},
	"business/Import/team_project_stages.go teamJoins":                             {"teamBusiness.AddAdminMemberToTeam", "business/Team/teamBusiness.go AddAdminMemberToTeam"},
	"controllers/User/userController.go CreateAdmin":                               {"business.MakeAdmin", "business/User/userBusiness.go MakeAdmin"},
	"controllers/Board/boardController.go UpdateBoardPermissions":                  {"business.UpdateBoardPermissions", "business/Board/boardBusiness.go UpdateBoardPermissions"},
	"business/Board/boardBusiness.go UpdateBoardPermissions":                       {"grantRefusal", "business/Board/roles.go grantRefusal"},
	"controllers/Doc/docController.go UpdateDocPermissions":                        {"UpdateDocSharing", "controllers/Doc/docAccessController.go UpdateDocSharing"},
	"controllers/Doc/docAccessController.go UpdateDocSharing":                      {"accessBusiness.Apply", "business/Access/resolver.go Apply"},
	"controllers/Doc/docAccessController.go UpdateDocAccess":                       {"accessBusiness.Apply", "business/Access/resolver.go Apply"},
	"business/Access/resolver.go Apply":                                            {"apply", "business/Access/resolver.go apply"},
	"business/Doc/docBusiness.go UpdateDocPermissions":                             {"MembersOnly", "business/Doc/docAccessApply.go MembersOnly"},
	"business/Conversation/groups.go MakePrivateChannel":                           {"peopleToAdd", "business/Conversation/groups.go peopleToAdd"},
	"controllers/Conversation/conversationController.go MakePrivateChannel":        {"conversationBusiness.MakePrivateChannel", "business/Conversation/groups.go MakePrivateChannel"},
	"controllers/Doc/docAccessController.go AnswerDocAccess":                       {"accessBusiness.Answer", "business/Access/requests.go Answer"},
	"business/Access/requests.go Answer":                                           {"apply", "business/Access/resolver.go apply"},
	"business/Guest/invite.go InviteToBoard":                                       {"addressRefusal", "business/Guest/invite.go addressRefusal"},
	"controllers/Guest/guestBoardInvite.go InviteBoardGuest":                       {"guestBusiness.InviteToBoard", "business/Guest/invite.go InviteToBoard"},
}

// The floors keep the guard from going blind: a scan that finds fewer grant
// functions, or a table that names fewer checks or call paths, has stopped
// looking.
const (
	memberChecksFloor = 21
	grantFuncsFloor   = 88
	reachesFloor      = 41
)

const repoRoot = "../.."

// declSelectors gives the selector chains (a.b, a.b.c) and the plain names
// it calls (f(...)) the function, method or package variable named name in
// file uses in its code, read
// from the syntax tree, so a comment or a string that names a check
// never counts as asking it; declared is false when file declares none.
func declSelectors(t *testing.T, file, name string) (sels map[string]bool, declared bool) {
	t.Helper()
	path := filepath.Join(repoRoot, file)
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	sels = map[string]bool{}
	collect := func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if chain := selectorChain(n); chain != "" {
					sels[chain] = true
				}
			case *ast.CallExpr:
				// A plain name called: a function or seam of the same package.
				if id, ok := n.Fun.(*ast.Ident); ok {
					sels[id.Name] = true
				}
			}
			return true
		})
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Name.Name == name {
				declared = true
				collect(d)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				if v, ok := s.(*ast.ValueSpec); ok {
					for _, n := range v.Names {
						if n.Name == name {
							declared = true
							collect(v)
						}
					}
				}
			}
		}
	}
	return sels, declared
}

// selectorChain spells a selector made of plain names (a.b, a.b.c), or
// "" when the chain holds anything else (a call, an index).
func selectorChain(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if x := selectorChain(e.X); x != "" {
			return x + "." + e.Sel.Name
		}
	}
	return ""
}

// callPackageDir is the repo directory of the package a call starting with
// first lands in, from file's imports (an alias, or the imported package's
// own name); a name that is no import is file's own package (a function, a
// seam variable, a method on a value of its own).
func callPackageDir(t *testing.T, file, first string) string {
	t.Helper()
	const module = "github.com/akashc777/OneCamp/"
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(repoRoot, file), nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	for _, imp := range f.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		dir, ok := strings.CutPrefix(path, module)
		if !ok {
			continue
		}
		name := ""
		if imp.Name != nil {
			name = imp.Name.Name
		} else {
			srcs, _ := filepath.Glob(filepath.Join(repoRoot, dir, "*.go"))
			for _, src := range srcs {
				if strings.HasSuffix(src, "_test.go") {
					continue
				}
				if pf, err := parser.ParseFile(token.NewFileSet(), src, nil, parser.PackageClauseOnly); err == nil {
					name = pf.Name.Name
					break
				}
			}
		}
		if name == first {
			return dir
		}
	}
	return filepath.ToSlash(filepath.Dir(file))
}

// theCheck is the one member check and its filter form; an entry asks
// it by calling it or by keeping it in a seam variable.
var theCheck = []string{"principalBusiness.OnlyMembers", "principalBusiness.MembersAmong", "principalBusiness.MembersOf", "principalBusiness.IsAMember", "principalBusiness.MayBeGiven"}

// throughASeam is a check asked through its package's own seam, which
// memberChecks proves asks the one check itself: the calendar's store
// membersNow (S3's entry).
var throughASeam = map[string]string{
	"invitable": "s.store.membersNow",
	"setRole":   "mayBeGiven",
}

// seamIs is a seam variable a throughASeam check is asked through, and the
// one check it must be set to (a test may swap it; shipped code may not).
var seamIs = map[string]string{
	"business/Project/roles.go mayBeGiven": "principalBusiness.MayBeGiven",
}

// seamValue is what file's package variable name is set to, as a call chain.
func seamValue(t *testing.T, file, name string) string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(repoRoot, file), nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, spec := range g.Specs {
			v := spec.(*ast.ValueSpec)
			for i, n := range v.Names {
				if n.Name == name && i < len(v.Values) {
					return selectorChain(v.Values[i])
				}
			}
		}
	}
	return ""
}

func TestEveryGrantGoesThroughOneMemberCheck(t *testing.T) {
	if len(memberChecks) < memberChecksFloor {
		t.Fatalf("memberChecks names %d checks, under its floor of %d", len(memberChecks), memberChecksFloor)
	}
	for _, c := range memberChecks {
		sels, declared := declSelectors(t, c.file, c.name)
		asks := false
		for _, check := range theCheck {
			// The check's own package calls it by its bare name.
			asks = asks || sels[check] || (filepath.Dir(c.file) == "business/Principal" && sels[strings.TrimPrefix(check, "principalBusiness.")])
		}
		switch {
		case !declared:
			t.Errorf("%s (%s): %s declares no %s", c.path, c.name, c.file, c.name)
		case throughASeam[c.name] != "" && !sels[throughASeam[c.name]]:
			t.Errorf("%s: %s in %s doesn't ask the check through its seam (%s)", c.path, c.name, c.file, throughASeam[c.name])
		case seamIs[c.file+" "+throughASeam[c.name]] != "" && seamValue(t, c.file, throughASeam[c.name]) != seamIs[c.file+" "+throughASeam[c.name]]:
			t.Errorf("%s: %s's seam %s in %s isn't %s", c.path, c.name, throughASeam[c.name], c.file, seamIs[c.file+" "+throughASeam[c.name]])
		case throughASeam[c.name] == "" && !asks:
			t.Errorf("%s: %s in %s doesn't ask principalBusiness.OnlyMembers or MembersAmong", c.path, c.name, c.file)
		}
	}

	// "checked" means reached: every hop's call is in its code, lands in the
	// package that declares where it goes, and the path ends at a check.
	if len(reaches) < reachesFloor {
		t.Fatalf("reaches names %d call paths, under its floor of %d", len(reaches), reachesFloor)
	}
	isCheck := map[string]bool{}
	for _, c := range memberChecks {
		isCheck[c.file+" "+c.name] = true
	}
	for from, hop := range reaches {
		file, name, _ := strings.Cut(from, " ")
		if sels, declared := declSelectors(t, file, name); !declared {
			t.Errorf("reaches: %s declares no %s", file, name)
		} else if !sels[hop.call] {
			t.Errorf("%s no longer calls %s (%s): it doesn't reach its member check", from, hop.call, hop.to)
		}
		toFile, toName, _ := strings.Cut(hop.to, " ")
		if _, declared := declSelectors(t, toFile, toName); !declared {
			t.Errorf("reaches: %s's call lands in %s, which declares no %s", from, toFile, toName)
		}
		chain := strings.Split(hop.call, ".")
		if chain[len(chain)-1] != toName {
			t.Errorf("reaches: %s calls %s, which can't land in %s", from, hop.call, hop.to)
		}
		if dir := callPackageDir(t, file, chain[0]); dir != filepath.ToSlash(filepath.Dir(toFile)) {
			t.Errorf("reaches: %s's %s is in package %s, not where %s is", from, hop.call, dir, hop.to)
		}
		at := hop.to
		for steps := 0; !isCheck[at] && steps <= len(reaches); steps++ {
			next, ok := reaches[at]
			if !ok {
				break
			}
			at = next.to
		}
		if !isCheck[at] {
			t.Errorf("reaches: %s's path ends at %s, which is no memberChecks entry", from, at)
		}
	}
	for k, why := range grantFuncs {
		if _, ok := reaches[k]; strings.HasPrefix(why, "checked") && !isCheck[k] && !ok {
			t.Errorf("grantFuncs says %s is checked: name the call that reaches its check in reaches", k)
		}
	}

	found := grantFuncsIn(t, repoRoot)
	if len(found) < grantFuncsFloor {
		t.Fatalf("the scan found %d grant functions, under its floor of %d: it has stopped looking", len(found), grantFuncsFloor)
	}
	seen := map[string]bool{}
	for _, k := range found {
		seen[k] = true
		if _, ok := grantFuncs[k]; !ok {
			t.Errorf("%s gives, offers or hands access: ask principalBusiness.OnlyMembers (or MembersAmong) of whom it admits and add it to memberChecks, or add it to grantFuncs with why it admits no one the check refuses", k)
		}
	}
	for k := range grantFuncs {
		if !seen[k] {
			t.Errorf("grantFuncs names %s, which the scan no longer finds: take it out", k)
		}
	}
}

// grantFuncsIn is every function in root's business/ and controllers/ whose
// name the guard reads as giving, offering or handing someone access, as
// "file name", sorted.
func grantFuncsIn(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	for _, dir := range []string{"business", "controllers"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, perr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if perr != nil {
				return perr
			}
			rel, _ := filepath.Rel(root, path)
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && (grantVerb.MatchString(fn.Name.Name) || roleVerb.MatchString(fn.Name.Name)) {
					found = append(found, filepath.ToSlash(rel)+" "+fn.Name.Name)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(found)
	return found
}

// A function that changes someone's role or permission on something, named
// the way this code names them, is one the guard's scan finds: it can't land
// without asking the member check or saying why it needn't. Each verb and
// each noun the scan reads has a name here: a channel's manager, a role
// changed, assigned or toggled, access given, edited or answered, a lead and
// a host.
func TestTheGuardSeesEveryRoleChange(t *testing.T) {
	names := []string{"UpdateWidgetPermissions", "UpdateWidgetAccess", "SetRole", "SetMemberRole",
		"AddChannelModerators", "AddWidgetModeratorEdge", "PromoteToModerator",
		"AddChannelManager", "ChangeMemberRole", "AssignMemberRole", "GiveWidgetAccess", "ToggleWidgetAdmin",
		"EditWidgetPermissions", "AnswerWidgetAccess", "SetWidgetLead", "AddWidgetHost"}
	files := []string{"business/Widget/widget.go", "controllers/Widget/widgetController.go"}
	root := t.TempDir()
	for _, file := range files {
		var src strings.Builder
		src.WriteString("package widget\n")
		for _, n := range names {
			src.WriteString("func " + n + "() {}\n")
		}
		path := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for _, k := range grantFuncsIn(t, root) {
		seen[k] = true
	}
	for _, file := range files {
		for _, n := range names {
			if !seen[file+" "+n] {
				t.Errorf("the guard's scan doesn't see %s in %s: a role change so named could skip the member check", n, file)
			}
		}
	}
}

// memberReads are the SQL texts that decide who is a live member: each one
// builds from the one rule's text (userDomain.MemberWhere) rather than
// spelling it again.
var memberReads = []struct{ file, name, why string }{
	{"domain/User/membersAmong.go", "membersAmongQuery", "OnlyMembers and MembersAmong"},
	{"domain/Departed/handoverPeople.go", "handoverPeopleQuery", "a departed person's work handed on"},
	{"domain/Booking/bookingQueries.go", "EligibleHosts", "a booking page's hosts"},
}

// memberReadsFloor keeps memberReads from going blind.
const memberReadsFloor = 3

// spellsTheRule is a SQL text that spells the member rule itself: a live row
// (deleted_at IS NULL), not from outside, not a bot, in any order or form.
var spellsTheRule = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bdeleted_at\s+IS\s+NULL`),
	regexp.MustCompile(`(?i)(NOT\s+(\w+\.)?is_external\b|\b(\w+\.)?is_external\s*(=\s*false|IS\s+FALSE|IS\s+NOT\s+TRUE|<>\s*true))`),
	regexp.MustCompile(`(?i)(NOT\s+(\w+\.)?is_bot\b|\b(\w+\.)?is_bot\s*(=\s*false|IS\s+FALSE|IS\s+NOT\s+TRUE|<>\s*true))`),
}

// spelledBefore is every text that spelled the member rule itself before the
// scan below was written, by "file declaration": the rule (MemberWhere), and
// the rule's own package's older reads, which take MemberWhere when next
// changed. A new spelling builds from userDomain.MemberWhere instead.
var spelledBefore = map[string]string{
	"domain/User/membersAmong.go MemberWhere":                "the rule",
	"domain/User/userDomian.go MemberIDsWithHandleLike":      "the rule's package: the mention picker's handles",
	"domain/User/userDomian.go MembersWithoutHandle":         "the rule's package: handles backfilled",
	"domain/User/userDomian.go GetDgraphUserInfoByEmailId":   "the rule's package: a member by address",
	"domain/User/userDomian.go GetUserByEmailIdWithPassword": "the rule's package: sign-in by password",
	"domain/User/userDomian.go MemberAccountState":           "the rule's package: whether an address is a member's, and deactivated",
	"domain/User/userDomian.go MembersByEmail":               "the rule's package: members by address",
	"domain/User/seats.go activeMembersQuery":                "the rule's package: the seats counted",
}

// No new SQL text spells the member rule again: every one in domain/,
// models/, business/ and controllers/ builds from userDomain.MemberWhere, or
// is one spelledBefore names (CR-614 N8).
func TestNoNewSpellingOfTheMemberRule(t *testing.T) {
	if len(memberReads) < memberReadsFloor {
		t.Fatalf("memberReads names %d reads, under its floor of %d", len(memberReads), memberReadsFloor)
	}
	seen := map[string]bool{}
	for _, dir := range []string{"domain", "models", "business", "controllers"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(repoRoot, path)
			for _, decl := range f.Decls {
				names := declNames(decl)
				ast.Inspect(decl, func(n ast.Node) bool {
					lit, ok := n.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						return true
					}
					for _, re := range spellsTheRule {
						if !re.MatchString(lit.Value) {
							return true
						}
					}
					key := filepath.ToSlash(rel) + " " + strings.Join(names, ",")
					seen[key] = true
					if _, ok := spelledBefore[key]; !ok {
						t.Errorf("%s spells the member rule again: build it from userDomain.MemberWhere", key)
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for k := range spelledBefore {
		if !seen[k] {
			t.Errorf("spelledBefore names %s, which no longer spells the rule: take it out", k)
		}
	}
}

// declNames is what a top-level declaration declares: a function's name, or
// the names a const or var declaration gives.
func declNames(decl ast.Decl) []string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		return []string{d.Name.Name}
	case *ast.GenDecl:
		var out []string
		for _, s := range d.Specs {
			if v, ok := s.(*ast.ValueSpec); ok {
				for _, n := range v.Names {
					out = append(out, n.Name)
				}
			}
		}
		return out
	}
	return nil
}

func TestEveryMemberReadBuildsFromTheOneRule(t *testing.T) {
	for _, r := range memberReads {
		path := filepath.Join(repoRoot, r.file)
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", r.file, err)
		}
		declared, uses := false, false
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, s := range g.Specs {
				v, ok := s.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, n := range v.Names {
					if n.Name != r.name || i >= len(v.Values) {
						continue
					}
					declared = true
					ast.Inspect(v.Values[i], func(n ast.Node) bool {
						switch n := n.(type) {
						case *ast.Ident:
							// The rule's own package spells it bare.
							uses = uses || (n.Name == "MemberWhere" && filepath.ToSlash(filepath.Dir(r.file)) == "domain/User")
						case *ast.SelectorExpr:
							if x, ok := n.X.(*ast.Ident); ok && n.Sel.Name == "MemberWhere" {
								uses = uses || callPackageDir(t, r.file, x.Name) == "domain/User"
							}
							return false
						}
						return true
					})
				}
			}
		}
		switch {
		case !declared:
			t.Errorf("%s (%s) declares no %s", r.file, r.why, r.name)
		case !uses:
			t.Errorf("%s in %s (%s) doesn't build from userDomain.MemberWhere: it spells the member rule again", r.name, r.file, r.why)
		}
	}
}
