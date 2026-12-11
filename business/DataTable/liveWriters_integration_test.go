//go:build integration

package business_test

// Every writer tells an open table (notion-db-16, Live Rows): a person in
// the app, the API, an AI agent, an automation, an import and a form each
// make and change a row, and a batch, a move and a delete change rows too,
// against Postgres 12 with every migration. Each write publishes on the
// table's live topic, naming the rows by id and the change set the write
// answered, so the page that made it reads nothing back and every other
// reads the rows again with its own access. No cell's value rides the topic
// (each value written here is a sentinel no message may hold), and every
// key is an id, a kind of change or a time.
// Run: integ_rel.sh <worktree> <log> '^TestEveryWriterTellsAnOpenTable$' with PKGS='./business/DataTable/'

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	dataTable "github.com/akashc777/OneCamp/business/DataTable"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// liveMessageKeys is every key a table's live message may hold (the unit
// guard's liveKeys, in business/DataTable's own tests).
var liveMessageKeys = []string{"action", "row_id", "change_set", "fields", "created", "updated", "deleted", "restored", "more", "moved", "by", "at"}

// liveSaid is a table's live messages from the from'th on, each as a map,
// the raw text alongside.
func liveSaid(t *testing.T, rec *integration.MqttRecorder, table uuid.UUID, from int) ([]map[string]any, []string) {
	t.Helper()
	var out []map[string]any
	var raw []string
	for _, m := range rec.Messages(helpers.GetMqttTopicForTable(table.String()), mqttStruct.MESSAGE_TABLE_ROW)[from:] {
		var msg map[string]any
		if err := json.Unmarshal(m, &msg); err != nil {
			t.Fatalf("a live message that isn't JSON: %s", m)
		}
		out = append(out, msg)
		raw = append(raw, string(m))
	}
	return out, raw
}

func TestEveryWriterTellsAnOpenTable(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	integration.SetupDgraph(t)
	rec := integration.RecordMqtt(t)
	maya := uuid.New()
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `
		INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'maya-nd16@example.test', 'maya-nd16', 'Maya', NOW(), NOW())`, maya); err != nil {
		t.Fatalf("seed maya: %v", err)
	}
	owner := dataTable.Actor{UserID: maya}
	table, err := dataTable.CreateTable(ctx, dataTable.TableInput{Name: "Pipeline", Visibility: "private"}, owner)
	if err != nil {
		t.Fatal(err)
	}
	name, err := dataTable.CreateField(ctx, table.Id, dataTable.FieldInput{Name: "Name", Type: "text"}, owner)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "nd16-secret"
	var written []string // every value written: none may ride the topic
	value := func(what string) map[string]interface{} {
		v := secret + "-" + what
		written = append(written, v)
		return map[string]interface{}{name.Id.String(): v}
	}

	// heard is the one live message a write published since from: its
	// action, the rows it names, and the change set it names, which must be
	// the one the write answered.
	heard := func(what string, from int, action string, set *uuid.UUID) map[string]any {
		t.Helper()
		said, _ := liveSaid(t, rec, table.Id, from)
		if len(said) != 1 {
			t.Fatalf("%s published %d live messages, want 1: %v", what, len(said), said)
		}
		msg := said[0]
		if msg["action"] != action {
			t.Fatalf("%s's live message is %v, want %q", what, msg, action)
		}
		if set == nil || msg["change_set"] != set.String() {
			t.Fatalf("%s's live message names change set %v, the write answered %v", what, msg["change_set"], set)
		}
		return msg
	}
	names := func(msg map[string]any, key string, id uuid.UUID) bool {
		if msg[key] == id.String() {
			return true
		}
		list, _ := msg[key].([]any)
		return slices.Contains(list, any(id.String()))
	}

	var rows []uuid.UUID
	for _, kind := range []rowLedger.ActorKind{"", rowLedger.ActorAPI, rowLedger.ActorAgent, rowLedger.ActorAutomation, rowLedger.ActorImport, rowLedger.ActorForm} {
		who := dataTable.Actor{UserID: maya, Kind: kind}
		what := "a row made by " + string(kind)
		from := len(rec.Messages(helpers.GetMqttTopicForTable(table.Id.String()), mqttStruct.MESSAGE_TABLE_ROW))
		made, err := dataTable.CreateRow(ctx, table.Id, dataTable.RowInput{Values: value("made-" + string(kind))}, who)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if msg := heard(what, from, "created", made.ChangeSet); !names(msg, "row_id", made.Id) {
			t.Fatalf("%s's live message doesn't name it: %v", what, msg)
		}
		rows = append(rows, made.Id)

		what = "a cell changed by " + string(kind)
		from = len(rec.Messages(helpers.GetMqttTopicForTable(table.Id.String()), mqttStruct.MESSAGE_TABLE_ROW))
		patched, err := dataTable.PatchRow(ctx, table.Id, made.Id, value("changed-"+string(kind)), who)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if msg := heard(what, from, "updated", patched.ChangeSet); !names(msg, "row_id", made.Id) || !names(msg, "fields", name.Id) {
			t.Fatalf("%s's live message doesn't name its row and cell: %v", what, msg)
		}
	}

	// A batch (the grid's paste, the API's tables.rows.batch): one message
	// naming every row it made and changed.
	from := len(rec.Messages(helpers.GetMqttTopicForTable(table.Id.String()), mqttStruct.MESSAGE_TABLE_ROW))
	batch, err := dataTable.Batch(ctx, table.Id, dataTable.BatchInput{
		Create: []dataTable.RowInput{{Values: value("batch-made")}},
		Patch:  []dataTable.PatchInput{{Row: rows[0], Values: value("batch-changed")}},
	}, dataTable.Actor{UserID: maya, Kind: rowLedger.ActorAPI})
	if err != nil || len(batch.Created) != 1 {
		t.Fatalf("batch: %v %v", batch, err)
	}
	if msg := heard("a batch", from, "changed", batch.ChangeSet); !names(msg, "created", batch.Created[0].Id) || !names(msg, "updated", rows[0]) {
		t.Fatalf("a batch's live message doesn't name its rows: %v", msg)
	}

	// A move: its rows, read again whole where they now are.
	from = len(rec.Messages(helpers.GetMqttTopicForTable(table.Id.String()), mqttStruct.MESSAGE_TABLE_ROW))
	moved, err := dataTable.MoveRows(ctx, table.Id, []uuid.UUID{rows[2]}, dataTable.PlaceInput{Before: &rows[0]}, owner)
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if msg := heard("a move", from, "changed", moved); msg["moved"] != true || !names(msg, "updated", rows[2]) {
		t.Fatalf("a move's live message: %v", msg)
	}

	// A delete: the row, gone, with no read.
	from = len(rec.Messages(helpers.GetMqttTopicForTable(table.Id.String()), mqttStruct.MESSAGE_TABLE_ROW))
	deleted, err := dataTable.DeleteRow(ctx, table.Id, rows[1], owner)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if msg := heard("a delete", from, "deleted", deleted); !names(msg, "row_id", rows[1]) {
		t.Fatalf("a delete's live message: %v", msg)
	}

	// Not one message on the table's topic, of any writer, holds a value
	// written, or a key that isn't an id, a kind of change or a time.
	said, raw := liveSaid(t, rec, table.Id, 0)
	if len(said) < 15 {
		t.Fatalf("the table's topic heard %d messages, want one a write (15)", len(said))
	}
	for i, msg := range said {
		for _, v := range written {
			if strings.Contains(raw[i], v) {
				t.Errorf("a live message carries the value %q: %s", v, raw[i])
			}
		}
		for k := range msg {
			if !slices.Contains(liveMessageKeys, k) {
				t.Errorf("a live message has %q, not an id: %s", k, raw[i])
			}
		}
	}
}
