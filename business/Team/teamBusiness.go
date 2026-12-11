package business

import (
	"context"
	"errors"
	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	"sort"
	"strings"
	"time"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	globalSearchDomain "github.com/akashc777/OneCamp/domain/GlobalSearch"
	domain "github.com/akashc777/OneCamp/domain/Team"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	projectRoleModel "github.com/akashc777/OneCamp/models/postgres/ProjectRole"
	restrictionModel "github.com/akashc777/OneCamp/models/postgres/TaskRestriction"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/services/collab"
	"github.com/google/uuid"
)

func CreateTeam(ctx context.Context, teamName string, userInfo *userModels.UserInfo) (dgraphTeam *dgraphStruct.DgraphTeam, err error) {
	currentTime := time.Now()
	teamUUID := uuid.New()

	err = nameTaken(domain.CreateTeam(ctx, teamUUID, teamName, userInfo.UserPostgresInfo.Id, currentTime), teamName)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CreateTeam failed to create team in postgress err: %+v", err)

		return
	}
	zeroUnixTime := time.Time{}

	dgraphTeam = &dgraphStruct.DgraphTeam{
		Uid:   "uid(team)",
		DType: []string{"Team"},
		Uuid:  teamUUID.String(),
		Name:  teamName,
		CreatedBy: &dgraphStruct.DgraphUser{
			Uid: userInfo.UserDgraphInfo.Uid,
		},
		Members: []*dgraphStruct.DgraphUser{{
			Uid: userInfo.UserDgraphInfo.Uid,
		}},
		Admins: []*dgraphStruct.DgraphUser{{
			Uid: userInfo.UserDgraphInfo.Uid,
			Teams: []*dgraphStruct.DgraphTeam{{
				Uid: "uid(team)",
			}},
		}},
		UpdatedAt: &currentTime,
		CreatedAt: &currentTime,
		DeletedAt: &zeroUnixTime,
	}

	teamUid, err := domain.CreateOrUpdateDgraphTeam(ctx, dgraphTeam)

	if helpers.DgraphWriteFailed(teamUid, err) {
		// Was logged as "failed to create team in postgress", copied from the branch above, so
		// a Dgraph failure sent whoever read the log to the wrong datastore.
		helpers.LogErrorWithContext(ctx, "business/CreateTeam failed to create team in dgraph err: %+v", err)

		// An empty uid with a nil error is still a failure, and this used to return that error
		// unchanged — so the caller received a fully populated dgraphTeam and err == nil for a
		// team that does not exist in Dgraph, and reported success to the user. Name the failure
		// instead of inheriting whatever err happened to be.
		if err == nil {
			err = errors.New("dgraph returned no uid for the new team")
		}

		// Reverse the Postgres insert. Leaving it made this PERMANENTLY UNREPEATABLE: teams.
		// team_name is UNIQUE and team listings read Dgraph (GetAllTeamDgraphInfo returns
		// DgraphTeam), so the row was a team nobody could see that still owned the name, and
		// every retry failed on the constraint.
		//
		// Safe here because projects — the only thing referencing teams(id) — cannot exist yet.
		_ = helpers.CompensateOnFailure(ctx, "team row for "+teamName,
			func(undoCtx context.Context) error {
				return domain.HardDeleteTeam(undoCtx, teamUUID)
			})

		return
	}

	// The maker is a member now; their cached profile lists their teams,
	// and search is scoped by it.
	userDomain.InvalidateUserMemberships(ctx, userInfo.UserDgraphInfo.Uuid)

	helpers.GoSafeNamed("domain.CreateTeamInOpenSearch", func() {
		domain.CreateTeamInOpenSearch(&openSearchStruct.OpenSearchTeam{
			Uuid:          teamUUID.String(),
			TeamName:      teamName,
			TeamCreatedAt: currentTime.Unix(),
			TeamUpdatedAt: currentTime.Unix(),
			TeamDeletedAt: nil,
		})
	})

	return
}

func CheckIfTeamExistByTeamName(ctx context.Context, teamName string) (exist bool, err error) {
	exist, err = domain.CheckIfTeamExistByTeamName(ctx, teamName)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CheckIfTeamExistByTeamName failed to check if team name exist in postgress err: %+v", err)

		return
	}

	return
}

func UpdateTeamName(ctx context.Context, teamName string, teamUUID uuid.UUID) (err error) {

	currentTime := time.Now()

	err = nameTaken(domain.UpdateTeamNameByTeamUUID(ctx, teamName, teamUUID, currentTime), teamName)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTeamName failed to update team name in postgress err: %+v", err)

		return
	}

	dgraphTeam := dgraphStruct.DgraphTeam{
		Uid:       "uid(team)",
		Uuid:      teamUUID.String(),
		Name:      teamName,
		UpdatedAt: &currentTime,
	}

	_, err = domain.CreateOrUpdateDgraphTeam(ctx, &dgraphTeam)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTeamName failed to update team name in dgraph err: %+v", err)

		return
	}

	helpers.GoSafeNamed("domain.UpdateTeamInOpenSearch", func() {
		domain.UpdateTeamInOpenSearch(&openSearchStruct.OpenSearchTeam{
			Uuid:          teamUUID.String(),
			TeamName:      teamName,
			TeamUpdatedAt: currentTime.Unix(),
		})
	})

	return
}

// AddLiveMemberToTeam adds u (their graph node, as read with the team) to a
// team when someone asks to: a team's members are live members of the
// workspace (principalBusiness.MayBeGiven, Postgres deciding, asked before the
// edge is written). Someone deactivated is refused with a 409 that says so, and
// someone from outside or a bot with ErrNotAMember.
func AddLiveMemberToTeam(ctx context.Context, teamUUID uuid.UUID, u *dgraphStruct.DgraphUser) error {
	if err := principalBusiness.MayBeGiven(ctx, u, principalBusiness.Added); err != nil {
		return err
	}
	return AddMemberToTeam(ctx, teamUUID, u.Uid, u.Uuid)
}

// AddMemberToTeam adds someone (their graph uid, and their user uuid) to a
// team, unasked: a route adds through AddLiveMemberToTeam. An import copies
// who was on the team (a deactivated match keeps their history) and the demo
// seeds live people.
func AddMemberToTeam(ctx context.Context, teamUUID uuid.UUID, userDgraphUUID string, memberUUID string) (err error) {

	dgraphTeam := dgraphStruct.DgraphTeam{
		Uid:  "uid(team)",
		Uuid: teamUUID.String(),
		Members: []*dgraphStruct.DgraphUser{{
			Uid: userDgraphUUID,
			Teams: []*dgraphStruct.DgraphTeam{{
				Uid: "uid(team)",
			}},
		}},
	}

	_, err = domain.CreateOrUpdateDgraphTeam(ctx, &dgraphTeam)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AddMemberToTeam failed to add member to team in dgraph err: %+v", err)

		return
	}
	// Their cached profile lists the teams they had, and search covers only
	// what it lists.
	userDomain.InvalidateUserMemberships(ctx, memberUUID)

	return
}

// AddAdminMemberToTeam makes u (their graph node: uid and uuid, and as read
// with the team whether they are a bot, from outside or deactivated) an admin
// of a team, and so a member of it. A team's admin is a live member of the
// workspace (principalBusiness.MayBeGiven, asked before the edge is written).
func AddAdminMemberToTeam(ctx context.Context, teamUUID uuid.UUID, u *dgraphStruct.DgraphUser) (err error) {
	if err = principalBusiness.MayBeGiven(ctx, u, principalBusiness.Promoted); err != nil {
		return err
	}
	userDgraphUUID, memberUUID := u.Uid, u.Uuid

	dgraphTeam := dgraphStruct.DgraphTeam{
		Uid:  "uid(team)",
		Uuid: teamUUID.String(),
		Admins: []*dgraphStruct.DgraphUser{{
			Uid: userDgraphUUID,
		}},
		Members: []*dgraphStruct.DgraphUser{{
			Uid: userDgraphUUID,
		}},
	}

	_, err = domain.CreateOrUpdateDgraphTeam(ctx, &dgraphTeam)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AddAdminMemberToTeam failed to add admin member to team in dgraph err: %+v", err)

		return
	}
	userDomain.InvalidateUserMemberships(ctx, memberUUID)

	return
}

// BecomeAdmin makes someone (their graph uid, and their user uuid) an admin
// and a member of a team in one write: the team's admin and member edges, and
// theirs to the team.
func BecomeAdmin(ctx context.Context, teamUUID uuid.UUID, userDgraphUID string, userUUID string) error {
	dgraphTeam := dgraphStruct.DgraphTeam{
		Uid:    "uid(team)",
		Uuid:   teamUUID.String(),
		Admins: []*dgraphStruct.DgraphUser{{Uid: userDgraphUID}},
		Members: []*dgraphStruct.DgraphUser{{
			Uid:   userDgraphUID,
			Teams: []*dgraphStruct.DgraphTeam{{Uid: "uid(team)"}},
		}},
	}
	if _, err := domain.CreateOrUpdateDgraphTeam(ctx, &dgraphTeam); err != nil {
		helpers.LogErrorWithContext(ctx, "business/BecomeAdmin failed to make them an admin of the team in dgraph err: %+v", err)
		return err
	}
	userDomain.InvalidateUserMemberships(ctx, userUUID)
	return nil
}

// TeamsForNewProject is the teams the person (their graph uid) may start
// projects in, by the workspace's "Who can make projects" (Work Access's
// CanMakeProjectsIn, one read of the rule): the ones they admin, or every
// one they are in when members may. By name, each
// as the list of teams they admin carries it: what New project picks a team
// from (PROJECTS-19), which listed the teams they admin whatever the rule.
func TeamsForNewProject(ctx context.Context, userDgraphUID string) ([]*dgraphStruct.DgraphTeam, error) {
	teams, err := domain.GetDgraphTeamsOf(ctx, userDgraphUID)
	if err != nil {
		return nil, err
	}
	out := []*dgraphStruct.DgraphTeam{}
	for _, t := range workAccess.CanMakeProjectsIn(ctx, teams) {
		out = append(out, &dgraphStruct.DgraphTeam{Uid: t.Uid, Uuid: t.Uuid, Name: t.Name})
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

func GetDgraphTeamListByAdminDgraphUID(ctx context.Context, userDgraphUID string) (dgraphTeamList []*dgraphStruct.DgraphTeam, err error) {
	dgraphTeamList, err = domain.GetDgraphTeamListByAdminDgraphUID(ctx, userDgraphUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphTeamListByAdminDgraphUID failed to get project list err: %+v", err)

		return
	}

	return
}

func GetDgraphTeamListByUserDgraphUID(ctx context.Context, userDgraphUID string) (dgraphTeamList []*dgraphStruct.DgraphTeam, err error) {
	dgraphTeamList, err = domain.GetDgraphTeamListByUserDgraphUID(ctx, userDgraphUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphTeamListByUserDgraphUID failed to get project list err: %+v", err)

		return
	}

	return
}

func RemoveAdminMemberFromTeam(ctx context.Context, teamDgraphUID string, userDgraphUID string) (err error) {

	err = domain.DeleteTeamAdminMemberEdge(ctx, teamDgraphUID, userDgraphUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/RemoveAdminMemberFromTeam failed to remove member from team in dgraph err: %+v", err)

		return
	}

	return

}

// RemoveMemberFromTeam takes someone (their graph uid, and their user uuid)
// out of a team and the team's projects.
func RemoveMemberFromTeam(ctx context.Context, teamDgraph *dgraphStruct.DgraphTeam, userDgraphUID string, memberUUID string) (err error) {

	err = domain.DeleteTeamMemberEdge(ctx, teamDgraph, userDgraphUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/RemoveMemberFromTeam failed to remove member from team in dgraph err: %+v", err)

		return
	}
	// Their roles in the team's projects go with them. The graph edges just
	// removed are what let anyone in, so a row left behind gives nothing, and
	// the hourly parity sweep (projects.roles.parity) takes one this misses.
	// The rows are kept, marked by whoever took them off (V-184).
	by, _, _ := auditBusiness.ActorFromContext(ctx)
	if derr := projectRoleModel.DeleteIn(ctx, parseOr(memberUUID), teamProjectIDs(teamDgraph), by); derr != nil {
		helpers.LogErrorWithContext(ctx, "business/RemoveMemberFromTeam couldn't remove their project roles err: %+v", derr)
	}
	// And their grants on those projects' restricted tasks (WA2); one left
	// behind lets no one in, since reading a task needs its project. The
	// grants are marked, by the same person (V-179).
	if gerr := restrictionModel.DropGrantsIn(ctx, teamProjectIDs(teamDgraph), parseOr(memberUUID), by); gerr != nil {
		helpers.LogErrorWithContext(ctx, "business/RemoveMemberFromTeam couldn't remove their grants err: %+v", gerr)
	}
	// Their cached profile still lists the team and its projects, and search
	// covers what it lists.
	userDomain.InvalidateUserMemberships(ctx, memberUUID)
	// And the broker: their open apps hold the projects' topics, and the
	// broker never asks again about a topic a client holds.
	mqttBusiness.DropTeam(teamDgraph.Uuid, memberUUID, teamProjectIDs(teamDgraph))
	// And their open docs and boards: a doc the team's grant or space opened
	// was authorised when its socket connected. Closed, their tabs reconnect
	// and are authorised afresh.
	collab.ClosePeopleLater(memberUUID)

	return

}

// teamSearchCascades runs each team's search marks one at a time in the
// order the team was archived and restored. Each started on goroutines of
// their own, so an archive and a restore close together raced, and a restore
// whose clear finished before the archive's mark left a live team's projects,
// tasks and AI embeddings out of search.
var teamSearchCascades helpers.InOrder

// teamInSearch marks a team, its projects and tasks, and its AI embeddings,
// archived at archivedAt in search or, archivedAt nil, live again. A seam for
// tests.
var teamInSearch = func(teamUUID string, archivedAt *int64, dgraphTeamInfo *dgraphStruct.DgraphTeam) {
	if archivedAt != nil {
		domain.UpdateTeamProjectsAndTasksDeleteTimeForOpenSearch(dgraphTeamInfo, *archivedAt)
		_ = domain.DeleteTeamInOpenSearch(teamUUID, *archivedAt)
		// AI embeddings of all the team's content
		_ = globalSearchDomain.SyncCascadingDeletionInOpenSearch([]string{"team_uuid"}, teamUUID, *archivedAt, []string{"ai_embeddings"}, "cascade")
		return
	}
	domain.UpdateTeamProjectsAndTasksDeleteTimeForOpenSearch(dgraphTeamInfo, -1)
	_ = domain.DeleteTeamInOpenSearch(teamUUID, 0)
	_ = globalSearchDomain.SyncCascadingUnarchiveInOpenSearch([]string{"team_uuid"}, teamUUID, []string{"ai_embeddings"}, "cascade")
}

func ArchiveTeamByTeamUUID(ctx context.Context, teamUUID uuid.UUID, dgraphTeamInfo *dgraphStruct.DgraphTeam) (err error) {

	currentTime := time.Now()
	err = domain.UpdateTeamDeletedTimeByUUID(ctx, teamUUID, &currentTime, &currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/ArchiveTeamByTeamUUID failed to add delete time in team in postgres err: %+v", err)

		return
	}

	dgraphTeam := &dgraphStruct.DgraphTeam{
		Uid:       "uid(team)",
		Uuid:      teamUUID.String(),
		DeletedAt: &currentTime,
	}

	_, err = domain.CreateOrUpdateDgraphTeam(ctx, dgraphTeam)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/ArchiveTeamByTeamUUID failed to add delete time in team in dgraph err: %+v", err)

		return
	}

	teamID, archivedAt := teamUUID.String(), helpers.Int64Pointer(currentTime.Unix())
	teamSearchCascades.Go(teamID, "team.search-archive", func() { teamInSearch(teamID, archivedAt, dgraphTeamInfo) })
	return
}

func UnArchiveTeamByTeamUUID(ctx context.Context, teamUUID uuid.UUID, dgraphTeamInfo *dgraphStruct.DgraphTeam) (err error) {

	currentTime := time.Now()
	zeroUnixTime := time.Time{}

	err = restoreNameTaken(ctx, domain.UpdateTeamDeletedTimeToNullByUUID(ctx, teamUUID, currentTime), teamUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UnArchiveTeamByTeamUUID failed to remove delete time in team in postgress err: %+v", err)

		return
	}

	dgraphTeam := &dgraphStruct.DgraphTeam{
		Uid:       "uid(team)",
		Uuid:      teamUUID.String(),
		DeletedAt: &zeroUnixTime,
	}

	_, err = domain.CreateOrUpdateDgraphTeam(ctx, dgraphTeam)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UnArchiveTeamByTeamUUID failed to remove delete time in team in dgraph err: %+v", err)

		return
	}

	teamID := teamUUID.String()
	teamSearchCascades.Go(teamID, "team.search-restore", func() { teamInSearch(teamID, nil, dgraphTeamInfo) })
	return
}

func GetTeamDgraphInfo(ctx context.Context, teamUUID string, userDgraphUID string) (dgraphTeam *dgraphStruct.DgraphTeam, err error) {

	dgraphTeam, err = domain.GetDgraphTeamInfoByUUID(ctx, teamUUID, userDgraphUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetTeamDgraphInfo failed to get team info from dgraph err: %+v", err)
		return
	}

	return
}

func GetDgraphAllProjectListByTeamUUID(ctx context.Context, teamUUID string, userDgraphUID string) (dgraphTeam *dgraphStruct.DgraphTeam, err error) {
	dgraphTeam, err = domain.GetDgraphAllProjectListByTeamUUID(ctx, teamUUID, userDgraphUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphAllProjectListByTeamUUID failed to get team info from dgraph err: %+v", err)
		return
	}

	return
}

func GetDgraphAllProjectListByTeamUUIDInWhichUserIsMember(ctx context.Context, teamUUID string, userDgraphUID string) (dgraphTeam *dgraphStruct.DgraphTeam, err error) {

	dgraphTeam, err = domain.GetDgraphAllProjectListByTeamUUIDInWhichUserIsMember(ctx, teamUUID, userDgraphUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphAllProjectListByTeamUUIDInWhichUserIsMember failed to get team info from dgraph err: %+v", err)
		return
	}

	return
}

func GetDgraphTeamMemberListByTeamUUID(ctx context.Context, teamUUID string, userDgraphUid string) (dgraphTeam *dgraphStruct.DgraphTeam, err error) {
	dgraphTeam, err = domain.GetDgraphTeamMemberListByTeamUUID(ctx, teamUUID, userDgraphUid)

	if err != nil || dgraphTeam == nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphTeamMemberListByTeamUUID failed to get team from dgraph err: %+v", err)
		return
	}

	dgraphStruct.MarkAdmins(dgraphTeam.Members, dgraphTeam.Admins)

	dgraphTeam.Admins = nil

	return

}

func GetBasicDgraphTeamInfoByUUID(ctx context.Context, teamUUID string, userDgraphUid string) (dgraphTeam *dgraphStruct.DgraphTeam, err error) {
	dgraphTeam, err = domain.GetBasicDgraphTeamInfoByUUID(ctx, teamUUID, userDgraphUid)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetBasicDgraphTeamInfoByUUID failed to get team info from dgraph err: %+v", err)
		return
	}

	return

}

func GetBasicDgraphTeamInfoAndMemberInfoByUUID(ctx context.Context, teamUUID string, userDgraphUid string, memberUUID string) (dgraphTeam *dgraphStruct.DgraphTeam, err error) {

	dgraphTeam, err = domain.GetBasicDgraphTeamInfoAndMemberInfoByUUID(ctx, teamUUID, userDgraphUid, memberUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetBasicDgraphTeamInfoAndMemberInfoByUUID failed to get team info from dgraph err: %+v", err)
		return
	}

	return

}

func GetBasicDgraphTeamInfoAndAdminMemberInfoByUUID(ctx context.Context, teamUUID string, userDgraphUid string, memberUUID string) (dgraphTeam *dgraphStruct.DgraphTeam, err error) {
	dgraphTeam, err = domain.GetBasicDgraphTeamInfoAndAdminMemberInfoByUUID(ctx, teamUUID, userDgraphUid, memberUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetBasicDgraphTeamInfoAndAdminMemberInfoByUUID failed to get team info from dgraph err: %+v", err)
		return
	}

	return
}

func GetDgraphTeamInfoByUUIDForArchivingAndUnarchivingTeam(ctx context.Context, teamUUID string) (dgraphTeam *dgraphStruct.DgraphTeam, err error) {
	dgraphTeam, err = domain.GetDgraphTeamInfoByUUIDForArchivingAndUnarchivingTeam(ctx, teamUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphTeamInfoByUUIDForArchivingAndUnarchivingTeam failed to get team info from dgraph err: %+v", err)
		return
	}

	return
}

func GetAllTeamDgraphInfo(ctx context.Context, userDgraphUid string, pageIndex int, pageSize int) (dgraphTeam []*dgraphStruct.DgraphTeam, hasMore bool, err error) {
	dgraphTeam, actualLen, err := domain.GetAllTeamDgraphInfo(ctx, userDgraphUid, pageIndex, pageSize)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetAllTeamDgraphInfo failed to get team list from dgraph err: %+v", err)
		return
	}

	if actualLen > pageSize {
		hasMore = true
		dgraphTeam = dgraphTeam[:pageSize]
	}

	return
}

// teamProjectIDs is the ids of the team's projects, as read. Pure.
func teamProjectIDs(t *dgraphStruct.DgraphTeam) []uuid.UUID {
	if t == nil {
		return nil
	}
	out := make([]uuid.UUID, 0, len(t.Projects))
	for _, p := range t.Projects {
		if p == nil {
			continue
		}
		if id, err := uuid.Parse(p.Uuid); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// parseOr is id as a uuid, or the nil uuid. Pure.
func parseOr(id string) uuid.UUID {
	u, err := uuid.Parse(id)
	if err != nil {
		return uuid.Nil
	}
	return u
}
