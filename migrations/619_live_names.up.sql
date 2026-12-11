-- A deleted project or team no longer keeps its name (V-1470, V-1480).
--
-- Every delete is soft: archiving a project or a team sets deleted_at and
-- keeps the row, so it can be restored. Their names were unique over every
-- row (migration 2, and 320 for a project's name within its team), so an
-- archived one kept its name taken for ever: a new "Website" in the team
-- answered 409 "This team already has a project named ..." while the team's
-- list showed none. The rest of the schema keeps names unique among live rows
-- only (idx_project_labels_live_name, task_statuses_project_name_idx,
-- idx_calendar_rooms_live_name, ...); these two now do too. A restore into a
-- name a live one has taken since is refused in words (409 name_taken).
--
-- A channel keeps its name when archived (Slack; V-1479, product call 24
-- Nov): channels_ch_name_key stays, and the app says the name belongs to an
-- archived channel and offers its Restore.
--
-- Small tables (a workspace's projects and teams), so one transaction and no
-- CONCURRENTLY: each live index is built before the whole-name key goes, so
-- no duplicate can land in between, and the build can't fail: the live rows
-- are a subset of rows that were already unique. The keys are the ones they
-- replace, whole text and case kept (L5 excused for that reason: no new limit).
CREATE UNIQUE INDEX IF NOT EXISTS uq_projects_team_name_live ON projects (project_name, team_id) WHERE deleted_at IS NULL;
ALTER TABLE projects DROP CONSTRAINT IF EXISTS unique_project_name_and_team_id;

CREATE UNIQUE INDEX IF NOT EXISTS uq_teams_name_live ON teams (team_name) WHERE deleted_at IS NULL;
ALTER TABLE teams DROP CONSTRAINT IF EXISTS teams_team_name_key;
