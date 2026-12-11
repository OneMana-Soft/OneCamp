-- Names go back to being unique over every row, deleted ones too, only while
-- no archived project or team shares its name with another row. Otherwise
-- this refuses before anything is undone, and says which names repeat:
-- renaming someone's archived project to make room is theirs to decide, not a
-- migration's (as migration 320's down refuses). A project with no team never
-- clashed (NULLs are distinct in a unique key), so it isn't counted.
DO $$
DECLARE
    repeated text;
BEGIN
    SELECT string_agg(what, '; ' ORDER BY what) INTO repeated FROM (
        SELECT format('project %L in team %s', project_name, team_id) AS what
          FROM projects WHERE team_id IS NOT NULL GROUP BY project_name, team_id HAVING COUNT(*) > 1
        UNION ALL
        SELECT format('team %L', team_name) FROM teams GROUP BY team_name HAVING COUNT(*) > 1
        ORDER BY 1 LIMIT 20) names;
    IF repeated IS NOT NULL THEN
        RAISE EXCEPTION 'names can''t be unique over archived projects and teams again, because these names are used more than once: %. Rename all but one of each (an archived one too), then undo this migration again.', repeated;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'unique_project_name_and_team_id') THEN
        ALTER TABLE projects ADD CONSTRAINT unique_project_name_and_team_id UNIQUE (project_name, team_id);
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'teams_team_name_key') THEN
        ALTER TABLE teams ADD CONSTRAINT teams_team_name_key UNIQUE (team_name);
    END IF;
END $$;

DROP INDEX IF EXISTS uq_projects_team_name_live;
DROP INDEX IF EXISTS uq_teams_name_live;
