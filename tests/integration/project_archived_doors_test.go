//go:build integration
// +build integration

package integration_test

// V-1692: on an archived project, the update, AI-update and files doors told
// a viewer or commenter "archived, restore it first", though restoring it
// wouldn't let them post an update or add a file; so did the task doors, to
// a viewer changing a task or logging time on it and to a member changing a
// task not theirs under "Members on tasks assigned to them"; and the plan's
// lead choice told its admins its plan "stays as it was". Whoever only its
// archive refuses is told it is archived, in the one sentence for that need;
// everyone else is told what the door needs, as while it was live; someone
// outside it finds nothing, exactly as while it was live. Who may act is the
// same, live or archived, as before V-1692: a "DECISION" failure is a changed
// answer, a "WORDS" failure changed words.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestAnArchivedProjectsDoorsTellEachRoleTheWordsThatFitIt$' -v

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	aiController "github.com/akashc777/OneCamp/controllers/AI"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	planController "github.com/akashc777/OneCamp/controllers/ProjectPlan"
	projectUpdateController "github.com/akashc777/OneCamp/controllers/ProjectUpdate"
	taskController "github.com/akashc777/OneCamp/controllers/Task"
	timeEntryController "github.com/akashc777/OneCamp/controllers/TimeEntry"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestAnArchivedProjectsDoorsTellEachRoleTheWordsThatFitIt(t *testing.T) {
	env := integration.ConnectServerPostgres(t)
	integration.StubMqttClient(t)
	s := newWA2Scale(t, env, integration.SetupDgraph(t))
	// Ana is the project's admin and Ben a member, who changes only the tasks
	// assigned to him; Vic views it, Cal comments on it, and Oz is outside it.
	s.exec(`INSERT INTO policy_scoped_values (scope_kind, scope_id, key, value) VALUES ('project', $1, 'projects.edit.who', 'assigned')`, s.project)
	s.person("vic", true)
	s.person("cal", true)
	s.exec(`UPDATE project_roles SET role = 'commenter' WHERE project_id = $1 AND user_id = $2`, s.project, s.people["cal"])
	s.person("oz", false)
	// A task Ana made, assigned to no one: not Ben's, Vic's or Cal's.
	s.addTasks(2)
	task := s.tasks[1]

	card, err := json.Marshal(map[string]any{
		"project_uuid": s.project,
		"project_attachments": []map[string]any{{
			"attachment_file_name": "brief.txt", "attachment_obj_key": "brief", "attachment_uuid": "00000000-0000-0000-0000-0000000016a2",
			"attachment_size": 9, "attachment_type": "document", "attachment_raw_type": "text/plain",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rename, err := json.Marshal(map[string]any{"task_uuid": task, "task_project_uuid": s.project, "task_name": "Renamed"})
	if err != nil {
		t.Fatal(err)
	}
	span, err := json.Marshal(map[string]any{"started_at": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), "minutes": 15})
	if err != nil {
		t.Fatal(err)
	}
	const (
		noUpdates = "This project is archived, so it takes no new updates. Restore it first."
		noFiles   = "This project is archived, so it takes no new files. Restore it first."
		noChange  = "This project is archived, so its tasks can't change. Restore it first."
		posters   = "Only the people who work in this project post its updates."
		adders    = "Only the people who work in this project add files to it."
		loggers   = "Only the people who work in this project log time on its tasks."
		seeTask   = "You can see this task but not change it."
		onlyMine  = "In this project you can change only the tasks assigned to you."
		planners  = "Only the project's admins and the members who post its updates can change its plan."
		leaders   = "Only the project's admins choose its lead."
	)
	type answer struct {
		code int
		msg  string
	}
	// in is an answer that lets them in; skip, one not asked for while it is
	// live (it would post an update or a file for real, or ask an AI).
	in, skip := answer{code: http.StatusOK}, answer{}
	no := func(words string) answer { return answer{http.StatusForbidden, words} }
	project := map[string]string{"project_uuid": s.project}
	doors := []struct {
		name   string
		h      http.HandlerFunc
		params map[string]string
		body   string
		// What Ana, Ben, Vic and Cal are told: [while it is live, once it
		// is archived].
		want map[string][2]answer
	}{
		{"posts an update", projectUpdateController.PostUpdate, project, `{"health":"on_track","body":"<p>All good</p>"}`,
			map[string][2]answer{"ana": {skip, no(noUpdates)}, "ben": {skip, no(noUpdates)},
				"vic": {no(posters), no(posters)}, "cal": {no(posters), no(posters)}}},
		{"drafts an update with AI", aiController.DraftProjectUpdate, nil, `{"project_uuid":"` + s.project + `"}`,
			map[string][2]answer{"ana": {skip, no(noUpdates)}, "ben": {skip, no(noUpdates)},
				"vic": {no(posters), no(posters)}, "cal": {no(posters), no(posters)}}},
		{"adds a file", projectController.AddAttachmentToProjectDgraph, nil, string(card),
			map[string][2]answer{"ana": {skip, no(noFiles)}, "ben": {skip, no(noFiles)},
				"vic": {no(adders), no(adders)}, "cal": {no(adders), no(adders)}}},
		// Changing a task is the role rule's alone: its admin changes it,
		// archived or not; the others keep the words they had while it was live.
		{"renames Ana's task", taskController.UpdateTaskName, project, string(rename),
			map[string][2]answer{"ana": {in, in}, "ben": {no(onlyMine), no(onlyMine)},
				"vic": {no(seeTask), no(seeTask)}, "cal": {no(seeTask), no(seeTask)}}},
		{"logs time on Ana's task", timeEntryController.AddTime, map[string]string{"task_uuid": task}, string(span),
			map[string][2]answer{"ana": {in, no(noChange)}, "ben": {in, no(noChange)},
				"vic": {no(loggers), no(loggers)}, "cal": {no(loggers), no(loggers)}}},
		{"changes the plan", planController.SetPlan, project, `{"priority":"urgent"}`,
			map[string][2]answer{"ana": {in, no(noUpdates)}, "ben": {in, no(noUpdates)},
				"vic": {no(planners), no(planners)}, "cal": {no(planners), no(planners)}}},
		// Choosing the lead is its admins' need, which an archive doesn't
		// refuse: the plan door refuses its admin, in the updates' sentence.
		{"chooses the lead", planController.SetPlan, project, `{"lead_uuid":"` + s.people["ben"].String() + `"}`,
			map[string][2]answer{"ana": {in, no(noUpdates)}, "ben": {no(leaders), no(leaders)},
				"vic": {no(leaders), no(leaders)}, "cal": {no(leaders), no(leaders)}}},
	}
	knock := func(who string, d int) (int, string) {
		t.Helper()
		return s.call(who, http.MethodPost, "/", doors[d].h, doors[d].params, []byte(doors[d].body))
	}
	// ask knocks as each of Ana, Ben, Vic and Cal, and checks the answer
	// (i: 0 live, 1 archived).
	ask := func(i int, state string) {
		t.Helper()
		for d, door := range doors {
			for _, who := range []string{"ana", "ben", "vic", "cal"} {
				want := door.want[who][i]
				if want == skip {
					continue
				}
				code, out := knock(who, d)
				switch {
				case code != want.code:
					t.Errorf("DECISION %s %s on %s project: %d %s, want %d %q", who, door.name, state, code, out, want.code, want.msg)
				case want.code != http.StatusOK && msgFromBody(out) != want.msg:
					t.Errorf("WORDS %s %s on %s project: told %q, want %q", who, door.name, state, msgFromBody(out), want.msg)
				}
			}
		}
	}

	// While it is live; someone outside it finds nothing.
	ask(0, "a live")
	live := map[string]answer{}
	for d, door := range doors {
		code, out := knock("oz", d)
		live[door.name] = answer{code, out}
		if code != http.StatusNotFound {
			t.Errorf("DECISION oz %s on a live project he is outside: %d %s, want 404", door.name, code, out)
		}
	}

	// Archived (project_deleted_at, the one marker archiving sets).
	s.dg.Mutate(t, []map[string]any{{"uid": s.uids["p"], "project_deleted_at": "2026-10-01T00:00:00Z"}})
	ask(1, "an archived")
	// Someone outside it still finds nothing, word for word as before: never
	// that it is archived.
	for d, door := range doors {
		code, out := knock("oz", d)
		switch was := live[door.name]; {
		case code != was.code:
			t.Errorf("DECISION oz %s on an archived project he is outside: %d %s, want %d as while it was live", door.name, code, out, was.code)
		case out != was.msg:
			t.Errorf("WORDS oz %s on an archived project he is outside: %s, want %s as while it was live", door.name, out, was.msg)
		}
	}
}
