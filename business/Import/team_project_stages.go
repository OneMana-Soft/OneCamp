package business

import (
	"context"
	"fmt"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"strings"

	importProvider "github.com/akashc777/OneCamp/business/Import/provider"
	projectBusiness "github.com/akashc777/OneCamp/business/Project"
	teamBusiness "github.com/akashc777/OneCamp/business/Team"
	projectDomain "github.com/akashc777/OneCamp/domain/Project"
	teamDomain "github.com/akashc777/OneCamp/domain/Team"
	"github.com/akashc777/OneCamp/helpers"
	importModels "github.com/akashc777/OneCamp/models/postgres/Import"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// runTeamsStage walks every SourceTeam and ensures each has a OneCamp
// team. The team is created with the importing admin as creator+admin
// so the import never produces an unowned team.
//
// If the provider has no teams concept and emits zero entries, we
// still ensure a synthetic "default" team exists per workspace so
// projects always have a parent.
func runTeamsStage(ctx context.Context, prov importProvider.Provider,
	job *importModels.Job, opts importProvider.JobOptions, importingUser *userModels.UserInfo) error {

	teamCh, errCh := prov.IterTeams(ctx, job, opts)
	got := 0

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err, ok := <-errCh:
			if ok && err != nil {
				return err
			}
			errCh = nil
		case st, ok := <-teamCh:
			if !ok {
				if got == 0 {
					return ensureDefaultTeam(ctx, job, importingUser)
				}
				return nil
			}
			got++
			if err := resolveOneTeam(ctx, job, &st, importingUser); err != nil {
				importModels.LogImportError(ctx, job.Id, nil,
					importModels.EntityTeam, st.SourceID,
					importModels.SeverityError, "TEAM_CREATE_FAILED",
					err.Error(), nil)
			}
		}
	}
}

// ensureDefaultTeam creates a deterministic per-workspace team and
// records it in the id_map under the synthetic source id "__default__".
func ensureDefaultTeam(ctx context.Context, job *importModels.Job, importingUser *userModels.UserInfo) error {
	const defaultId = "__default__"
	if existing, _ := importModels.LookupIdMapping(ctx, job.Id,
		importModels.EntityTeam, defaultId); existing != uuid.Nil {
		return nil
	}
	if existing, _ := importModels.LookupWorkspaceMapping(ctx,
		job.Provider, job.SourceWorkspaceName,
		importModels.EntityTeam, defaultId); existing != uuid.Nil {
		return importModels.RecordMapping(ctx, job.Id, job.Provider, job.SourceWorkspaceName,
			importModels.EntityTeam, defaultId, existing, nil,
			mustMarshal(map[string]any{"matched_by": "workspace_map"}), false)
	}

	finalName, err := uniqueTeamName(ctx, teamNameFor(job, ""))
	if err != nil {
		return err
	}
	dgTeam, err := teamBusiness.CreateTeam(ctx, finalName, importingUser)
	if err != nil {
		return fmt.Errorf("CreateTeam %q: %w", finalName, err)
	}
	teamUUID, err := uuid.Parse(dgTeam.Uuid)
	if err != nil {
		return err
	}
	return importModels.RecordMapping(ctx, job.Id, job.Provider, job.SourceWorkspaceName,
		importModels.EntityTeam, defaultId, teamUUID, nil,
		mustMarshal(map[string]any{
			"name":       finalName,
			"synthetic":  true,
			"dgraph_uid": dgTeam.Uid,
		}), true)
}

func resolveOneTeam(ctx context.Context, job *importModels.Job,
	st *importProvider.SourceTeam, importingUser *userModels.UserInfo) error {

	if st.SourceID == "" {
		return nil
	}
	if existing, _ := importModels.LookupIdMapping(ctx, job.Id,
		importModels.EntityTeam, st.SourceID); existing != uuid.Nil {
		return nil
	}
	if existing, _ := importModels.LookupWorkspaceMapping(ctx,
		job.Provider, job.SourceWorkspaceName,
		importModels.EntityTeam, st.SourceID); existing != uuid.Nil {
		if err := importModels.RecordMapping(ctx, job.Id, job.Provider, job.SourceWorkspaceName,
			importModels.EntityTeam, st.SourceID, existing, nil,
			mustMarshal(map[string]any{
				"matched_by": "workspace_map",
				"name":       st.Name,
			}), false); err != nil {
			return err
		}
		addTeamMembers(ctx, job, existing, st)
		return nil
	}

	finalName, err := uniqueTeamName(ctx, teamNameFor(job, st.Name))
	if err != nil {
		return err
	}
	dgTeam, err := teamBusiness.CreateTeam(ctx, finalName, importingUser)
	if err != nil {
		return fmt.Errorf("CreateTeam %q: %w", finalName, err)
	}
	teamUUID, err := uuid.Parse(dgTeam.Uuid)
	if err != nil {
		return err
	}
	if err := importModels.RecordMapping(ctx, job.Id, job.Provider, job.SourceWorkspaceName,
		importModels.EntityTeam, st.SourceID, teamUUID, nil,
		mustMarshal(map[string]any{
			"name":        finalName,
			"source_name": st.Name,
			"description": st.Description,
			"dgraph_uid":  dgTeam.Uid,
		}), true); err != nil {
		return err
	}

	addTeamMembers(ctx, job, teamUUID, st)
	return nil
}

// addTeamMembers wires team_members + team_admins: the team's members who
// take their place here (joiners). Members not yet in id_map are skipped —
// re-running the import picks them up.
func addTeamMembers(ctx context.Context, job *importModels.Job, teamUUID uuid.UUID, st *importProvider.SourceTeam) {
	in, err := joiners(ctx, job, importModels.EntityTeam, st.SourceID, st.MemberIds, st.AdminIds)
	addJoiners(ctx, job, teamJoins, teamUUID, st.SourceID, in, err)
}

// joinerAdds is how an import makes someone a member, and an admin, of a team
// or a project it made (entity): that business's own adds.
type joinerAdds struct {
	entity        string
	add, addAdmin func(ctx context.Context, id uuid.UUID, dgraphUid, userUUID string) error
}

var (
	teamJoins = joinerAdds{entity: importModels.EntityTeam, add: teamBusiness.AddMemberToTeam, addAdmin: func(ctx context.Context, id uuid.UUID, dgraphUid, userUUID string) error {
		return teamBusiness.AddAdminMemberToTeam(ctx, id, &dgraphStruct.DgraphUser{Uid: dgraphUid, Uuid: userUUID})
	}}
	projectJoins = joinerAdds{entity: importModels.EntityProject, add: projectBusiness.AddMemberToProject, addAdmin: projectBusiness.AddAdminMemberToProject}
	// dgraphUidOf is the graph user an import adds; noteImport writes lines
	// to its report. Tests stand in for both.
	dgraphUidOf = dgraphUidForUser
	noteImport  = importModels.LogImportErrors
)

// addJoiners makes who joins a team or a project the import made (in, from
// joiners, or the lookup's error) its members, and its admins as the source
// has them. An add that fails doesn't stop the import: the team or project is
// made and mapped, and a re-run skips it, so failing the stage would add no
// one. The import's report says who wasn't added instead, in one error line,
// for an admin to add them by hand; and if who came across couldn't be read,
// that none were.
func addJoiners(ctx context.Context, job *importModels.Job, adds joinerAdds, id uuid.UUID, sourceID string, in []sourceMember, lookupErr error) {
	what := "team"
	if adds.entity == importModels.EntityProject {
		what = "project"
	}
	note := func(msg string) {
		noteImport(ctx, job.Id, []importModels.ImportError{{EntityType: adds.entity, SourceID: sourceID,
			Severity: importModels.SeverityError, Code: "MEMBER_ADD_FAILED", Message: msg}})
	}
	if lookupErr != nil {
		helpers.LogWarnWithContext(ctx, "Import.addJoiners lookup failed %s=%s err=%+v", what, id, lookupErr)
		note(fmt.Sprintf("Couldn't read who of this %s's members came across, so none were added to it: add them by hand.", what))
		return
	}
	var missed []string
	for _, m := range in {
		if err := addJoiner(ctx, adds, id, m); err != nil {
			helpers.LogWarnWithContext(ctx, "Import.addJoiners %s=%s user=%s err=%+v", what, id, m.id, err)
			name := m.name
			if name == "" {
				name = m.id.String()
			}
			missed = append(missed, name)
		}
	}
	if len(missed) > 0 {
		note(fmt.Sprintf("Couldn't add %s to this %s: add them by hand.", strings.Join(missed, ", "), what))
	}
}

// addJoiner adds one who joins (addJoiners), as a member and, when the source
// makes them one, as an admin, and answers the first add that failed. Not
// principalBusiness.CanBeAssigned: an import copies who was on the team or
// project, as deactivating someone keeps their places, so a deactivated match
// keeps their history (their tasks keep them too).
func addJoiner(ctx context.Context, adds joinerAdds, id uuid.UUID, m sourceMember) error {
	dgUid, err := dgraphUidOf(ctx, m.id)
	if err == nil && dgUid == "" {
		err = fmt.Errorf("no graph user for %s", m.id)
	}
	if err != nil {
		return err
	}
	err = adds.add(ctx, id, dgUid, m.id.String())
	if m.admin {
		if adminErr := adds.addAdmin(ctx, id, dgUid, m.id.String()); err == nil {
			err = adminErr
		}
	}
	return err
}

// runProjectsStage walks every SourceProject and creates a OneCamp
// project under the right team. Project members are wired and a
// per-project task chunk is enqueued.
//
// Project ordering: projects whose TeamSourceID hasn't been mapped yet
// fall back to the synthetic default team. This makes the stage
// resilient to providers that emit projects before teams.
func runProjectsStage(ctx context.Context, prov importProvider.Provider,
	job *importModels.Job, opts importProvider.JobOptions, importingUser *userModels.UserInfo) error {

	projCh, errCh := prov.IterProjects(ctx, job, opts)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err, ok := <-errCh:
			if ok && err != nil {
				return err
			}
			errCh = nil
		case sp, ok := <-projCh:
			if !ok {
				return nil
			}
			if err := resolveOneProject(ctx, job, &sp, importingUser); err != nil {
				importModels.LogImportError(ctx, job.Id, nil,
					importModels.EntityProject, sp.SourceID,
					importModels.SeverityError, "PROJECT_CREATE_FAILED",
					err.Error(), nil)
			}
		}
	}
}

func resolveOneProject(ctx context.Context, job *importModels.Job,
	sp *importProvider.SourceProject, importingUser *userModels.UserInfo) error {

	if sp.SourceID == "" {
		return nil
	}
	if existing, _ := importModels.LookupIdMapping(ctx, job.Id,
		importModels.EntityProject, sp.SourceID); existing != uuid.Nil {
		return nil
	}
	if existing, _ := importModels.LookupWorkspaceMapping(ctx,
		job.Provider, job.SourceWorkspaceName,
		importModels.EntityProject, sp.SourceID); existing != uuid.Nil {
		if err := importModels.RecordMapping(ctx, job.Id, job.Provider, job.SourceWorkspaceName,
			importModels.EntityProject, sp.SourceID, existing, nil,
			mustMarshal(map[string]any{
				"matched_by": "workspace_map",
				"name":       sp.Name,
			}), false); err != nil {
			return err
		}
		addProjectMembers(ctx, job, existing, sp)
		newProjectFields(job, nil, sp.SourceID, existing, importingUser.UserPostgresInfo.Id).ensure(ctx, sp.Fields)
		keepNumbersFree(ctx, sp, existing)
		_ = scheduleProjectTaskChunk(ctx, job.Id, sp.SourceID)
		return nil
	}

	teamSrc := sp.TeamSourceID
	if teamSrc == "" {
		teamSrc = "__default__"
	}
	teamUUID, _ := importModels.LookupIdMapping(ctx, job.Id, importModels.EntityTeam, teamSrc)
	if teamUUID == uuid.Nil {
		teamUUID, _ = importModels.LookupIdMapping(ctx, job.Id, importModels.EntityTeam, "__default__")
		if teamUUID == uuid.Nil {
			if err := ensureDefaultTeam(ctx, job, importingUser); err != nil {
				return fmt.Errorf("ensure default team: %w", err)
			}
			teamUUID, _ = importModels.LookupIdMapping(ctx, job.Id,
				importModels.EntityTeam, "__default__")
		}
	}
	if teamUUID == uuid.Nil {
		return fmt.Errorf("no team available for project %s", sp.SourceID)
	}

	dgTeam, err := teamDomain.GetBasicDgraphTeamInfoByUUID(ctx, teamUUID.String(),
		importingUser.UserDgraphInfo.Uid)
	if err != nil || dgTeam == nil {
		return fmt.Errorf("get team dgraph: %w", err)
	}

	finalName, err := uniqueProjectName(ctx, sp.Name, teamUUID)
	if err != nil {
		return err
	}

	dgProject, err := projectBusiness.CreateProject(ctx, finalName,
		importingUser.UserDgraphInfo.Uid,
		importingUser.UserPostgresInfo.Id,
		dgTeam, teamUUID,
		&importingUser.UserDgraphInfo,
	)
	if err != nil {
		return fmt.Errorf("CreateProject %q: %w", finalName, err)
	}
	projectUUID, err := uuid.Parse(dgProject.Uuid)
	if err != nil {
		return err
	}
	keepSourceKey(ctx, job, sp, projectUUID, importingUser.UserPostgresInfo.Id)
	keepNumbersFree(ctx, sp, projectUUID)

	if err := importModels.RecordMapping(ctx, job.Id, job.Provider, job.SourceWorkspaceName,
		importModels.EntityProject, sp.SourceID, projectUUID, nil,
		mustMarshal(map[string]any{
			"name":        finalName,
			"source_name": sp.Name,
			"description": sp.Description,
			"team_uuid":   teamUUID.String(),
			"team_src_id": sp.TeamSourceID,
			"dgraph_uid":  dgProject.Uid,
		}), true); err != nil {
		return err
	}

	addProjectMembers(ctx, job, projectUUID, sp)
	newProjectFields(job, nil, sp.SourceID, projectUUID, importingUser.UserPostgresInfo.Id).ensure(ctx, sp.Fields)
	keepEstimateScale(ctx, job, sp, projectUUID, importingUser.UserPostgresInfo.Id)
	makeCycles(ctx, job, sp, projectUUID, importingUser.UserPostgresInfo.Id)
	keepPlan(ctx, job, sp, projectUUID, importingUser)
	return scheduleProjectTaskChunk(ctx, job.Id, sp.SourceID)
}

// scheduleProjectTaskChunk enqueues exactly one project_tasks chunk per
// project. Idempotent on the unique chunk index.
func scheduleProjectTaskChunk(ctx context.Context, importId uuid.UUID, projectSrcId string) error {
	return importModels.CreateChunks(ctx, []*importModels.Chunk{{
		Id:             uuid.New(),
		ImportId:       importId,
		ChunkType:      importModels.ChunkProjectTasks,
		ParentSourceId: strPtr(projectSrcId),
		Status:         importModels.ChunkStatusPending,
		MaxAttempts:    5,
	}})
}

// addProjectMembers wires the project's members and admins as the team's
// are (addTeamMembers).
func addProjectMembers(ctx context.Context, job *importModels.Job,
	projectUUID uuid.UUID, sp *importProvider.SourceProject) {

	in, err := joiners(ctx, job, importModels.EntityProject, sp.SourceID, sp.MemberIds, sp.AdminIds)
	addJoiners(ctx, job, projectJoins, projectUUID, sp.SourceID, in, err)
}

// teamNameFor builds a human-readable team name with a provider tag so
// re-imports of multiple workspaces don't collide.
func teamNameFor(job *importModels.Job, sourceName string) string {
	if sourceName == "" {
		return strings.TrimSpace(job.SourceWorkspaceName + " (from " + job.Provider + ")")
	}
	return strings.TrimSpace(sourceName + " (from " + job.Provider + ")")
}

// uniqueTeamName resolves collisions by suffixing -2, -3 …
func uniqueTeamName(ctx context.Context, desired string) (string, error) {
	if exists, _ := teamBusiness.CheckIfTeamExistByTeamName(ctx, desired); !exists {
		return desired, nil
	}
	for i := 2; i < 1000; i++ {
		c := fmt.Sprintf("%s-%d", desired, i)
		if exists, _ := teamBusiness.CheckIfTeamExistByTeamName(ctx, c); !exists {
			return c, nil
		}
	}
	return "", fmt.Errorf("could not find a free team name from base %q", desired)
}

// uniqueProjectName resolves collisions within the given team.
func uniqueProjectName(ctx context.Context, desired string, teamUUID uuid.UUID) (string, error) {
	desired = strings.TrimSpace(desired)
	if desired == "" {
		desired = "Imported project"
	}
	exists, err := projectDomain.CheckIfProjectExistByProjectNameAndTeamID(ctx, desired, teamUUID)
	if err == nil && !exists {
		return desired, nil
	}
	for i := 2; i < 1000; i++ {
		c := fmt.Sprintf("%s-%d", desired, i)
		exists, err := projectDomain.CheckIfProjectExistByProjectNameAndTeamID(ctx, c, teamUUID)
		if err == nil && !exists {
			return c, nil
		}
	}
	return "", fmt.Errorf("could not find a free project name from base %q", desired)
}

// dgraphUidForUser caches a single oc-uuid → dgraph-uid lookup.
func dgraphUidForUser(ctx context.Context, ocUUID uuid.UUID) (string, error) {
	dgUser, err := getDgraphUserDirect(ctx, ocUUID)
	if err != nil || dgUser == nil {
		return "", err
	}
	return dgUser.Uid, nil
}
