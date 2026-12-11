//go:build integration
// +build integration

package integration_test

// V-1493: what an admin chooses in an import's plan dialog is saved, or the
// import says it wasn't and doesn't start. Plan and Run saved the options,
// the status map and the priority map with `_ =`: a map with an Urgent or a
// No priority row was refused whole by the store's check, the error was
// dropped, the dialog said "Import started", and the run used the provider's
// defaults. A store that fails any of the three writes was answered the same.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestAnImportKeepsEveryPriorityTheWizardOffers|TestAChoiceThatIsNotSavedStopsTheImport|TestAChoiceOffTheScaleIsRefused' -v

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	importController "github.com/akashc777/OneCamp/controllers/Import"
	slackImportController "github.com/akashc777/OneCamp/controllers/SlackImport"
	importModels "github.com/akashc777/OneCamp/models/postgres/Import"
)

const choicesKey = "slackImport/x/raw.zip"

func TestAnImportKeepsEveryPriorityTheWizardOffers(t *testing.T) {
	ctx := context.Background()
	e := newRaceEnv(t, map[string][]byte{"raw.zip": slackExport(t)})
	job := e.job(t, "racesource", "Keeps", "validating", choicesKey)
	code, out := e.send(importController.HandlePlan, map[string]string{"jobId": job.String()}, `{
		"status_mappings": {"open": "todo", "doing": "inProgress"},
		"priority_mappings": {"highest": "urgent", "high": "high", "lowest": "low", "none": ""}}`)
	if code != http.StatusOK {
		t.Fatalf("planning with every priority the wizard offers: %d %v, want 200", code, out)
	}
	got, err := importModels.GetPriorityMappings(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"highest": "urgent", "high": "high", "lowest": "low", "none": ""}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the priority map saved is %v, want %v", got, want)
	}
	statuses, err := importModels.GetStatusMappings(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 2 || statuses["doing"] != "inProgress" {
		t.Errorf("the status map saved is %v, want open->todo and doing->inProgress", statuses)
	}
}

// refuseWrites makes the store fail the write that saves one of a job's
// choices: what a lost connection or a full disk does to it.
func refuseWrites(t *testing.T, e *raceEnv, choice string, job uuid.UUID) {
	t.Helper()
	on := map[string]string{
		"options":    `BEFORE UPDATE OF options ON import_jobs FOR EACH ROW WHEN (NEW.id = '%s')`,
		"statuses":   `BEFORE INSERT ON import_status_mappings FOR EACH ROW WHEN (NEW.import_id = '%s')`,
		"priorities": `BEFORE INSERT ON import_priority_mappings FOR EACH ROW WHEN (NEW.import_id = '%s')`,
	}[choice]
	for _, stmt := range []string{
		`CREATE OR REPLACE FUNCTION c4b_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'the store refused the write'; END $$`,
		fmt.Sprintf(`CREATE TRIGGER c4b_refuse_%s `+on+` EXECUTE FUNCTION c4b_refuse()`, strings.ReplaceAll(job.String(), "-", ""), job),
	} {
		if _, err := e.PG.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAChoiceThatIsNotSavedStopsTheImport(t *testing.T) {
	e := newRaceEnv(t, map[string][]byte{"raw.zip": slackExport(t)})
	bodies := map[string]string{
		"options":    `{"options": {"include_archived": true}}`,
		"statuses":   `{"status_mappings": {"open": "todo"}}`,
		"priorities": `{"priority_mappings": {"p1": "high"}}`,
	}
	type step struct {
		name     string
		handler  http.HandlerFunc
		provider string
		status   string
		key      string
	}
	plan := step{"planning", importController.HandlePlan, "racesource", "validating", choicesKey}
	// A provider nobody registered: a run started anyway ends at once.
	run := step{"starting", importController.HandleRun, "ghostsource", "planned", choicesKey}
	slackPlan := step{"planning a Slack import", slackImportController.HandlePlan, "slack", "validating", choicesKey}
	slackRun := step{"starting a Slack import", slackImportController.HandleRun, "slack", "planned", "slackImport/y/missing.zip"}

	for i, c := range []struct {
		step
		choice string
	}{
		{plan, "options"}, {plan, "statuses"}, {plan, "priorities"},
		{run, "options"}, {run, "statuses"}, {run, "priorities"},
		{slackPlan, "options"}, {slackRun, "options"},
	} {
		name := fmt.Sprintf("%s with its %s not saved", c.name, c.choice)
		job := e.job(t, c.provider, fmt.Sprintf("Lost %d", i), c.status, c.key)
		refuseWrites(t, e, c.choice, job)
		code, out := e.send(c.handler, map[string]string{"jobId": job.String()}, bodies[c.choice])
		msg, _ := out["msg"].(string)
		if code != http.StatusServiceUnavailable || out["code"] != "choice_not_saved" {
			t.Errorf("%s: answered %d %v, want 503 choice_not_saved", name, code, out)
		} else if !strings.Contains(msg, c.choice) || !strings.Contains(msg, "Try again") {
			t.Errorf("%s: %q doesn't say which choice wasn't saved, and to try again", name, msg)
		}
		if status, chunks := e.state(t, job); status != c.status || chunks != 0 {
			t.Errorf("%s: the import is %s with %d chunks, want it left %s with none", name, status, chunks, c.status)
		}
	}
}

func TestAChoiceOffTheScaleIsRefused(t *testing.T) {
	e := newRaceEnv(t, map[string][]byte{"raw.zip": slackExport(t)})
	for i, c := range []struct {
		name, body, value string
	}{
		{"a status no task can have", `{"status_mappings": {"open": "todo", "stuck": "blocked"}}`, "blocked"},
		{"a priority no task can have", `{"priority_mappings": {"p0": "critical", "p1": "high"}}`, "critical"},
	} {
		for _, h := range []struct {
			name    string
			handler http.HandlerFunc
			status  string
		}{
			{"planning", importController.HandlePlan, "validating"},
			{"starting", importController.HandleRun, "planned"},
		} {
			job := e.job(t, "ghostsource", fmt.Sprintf("Off %d %s", i, h.name), h.status, choicesKey)
			code, out := e.send(h.handler, map[string]string{"jobId": job.String()}, c.body)
			msg, _ := out["msg"].(string)
			if code != http.StatusBadRequest || out["code"] != "choice_refused" || !strings.Contains(msg, c.value) {
				t.Errorf("%s with %s: answered %d %v, want 400 choice_refused naming %q", h.name, c.name, code, out, c.value)
			}
			if status, _ := e.state(t, job); status != h.status {
				t.Errorf("%s with %s: the import is %s, want it left %s", h.name, c.name, status, h.status)
			}
		}
	}
}
