//go:build integration

package integration

import (
	"strings"
	"testing"
)

// uniqueOverDeletedAllowed are the unique indexes on a table that deletes
// softly (deleted_at, or archived_at) that count deleted rows too, by index
// name, and why that is right. Each is an identity, a number or a secret, never
// a name a person picks again.
var uniqueOverDeletedAllowed = map[string]string{
	// A name kept on purpose.
	"channels_ch_name_key": "an archived channel keeps its name (Slack), product call 24 Nov: the app says so and offers its Restore (business/Channel nameTaken.go)",
	// Revived, not made again: the create brings the deleted row back.
	"admin_users_email_id_key": "a role taken away comes back on its own row (domain/User CreateAdminUser: ON CONFLICT (email_id) DO UPDATE SET deleted_at = NULL)",
	"booking_pages_slug_key":   "a public address: a deleted page's link must never open someone else's page, and its owner's new page at the address is that page again (models/postgres/Booking SavePage)",
	"users_email_id_key":       "a deactivated member is reactivated, never made again: an invitation to their address is refused (business/User refuseInvitingMember)",
	"users_username_key":       "a deactivated member's handle stays theirs: their old @mentions keep naming them, and a reactivation brings them back as they were",
	// Identities: the trashed row is the one a later write must find.
	"events_ical_uid_idx":      "an event's iCalendar UID: an import finds the event in the trash (models/postgres/CalendarV2 ByICalUIDs reads it) rather than making a twin",
	"events_override_idx":      "one override per instance: a deleted instance is its cancelled override in the trash (OverrideAt reads it back)",
	"messages_copied_from_idx": "a shared history is copied once: a copy someone deleted stays deleted",
	"messages_client_msg_idx":  "a send's idempotency key: a retry finds the first send, deleted or not",
	"unique_id_and_obj_key":    "leads with the primary key id: a new row never collides",
	"idx_data_table_rows_doc":  "a row's page id, made new for each row",
	"task_types_builtin_key":   "the seven built-in types, made once by migration 471; nothing makes another",
	// Numbers that are never given out again.
	"idx_data_table_rows_row_no":             "row numbers come from data_tables.next_row_no and never go back",
	"project_cycles_project_uuid_number_key": "a cycle's number is one past the project's highest, deleted ones counted (models/postgres/Cycle Create)",
	"tasks_project_number":                   "task numbers come from the project's counter: ENG-12 keeps meaning one task, deleted or not",
	// Random secrets: a collision is never a person's choice.
	"invitations_token_hash_key": "a random token's hash",
	"invitations_token_key":      "a random token (old rows)",
	"project_forms_token_key":    "a form's random public token",
	"webhooks_token_hash_key":    "a random token's hash",
	"webhooks_token_key":         "a random token (old rows)",
}

// Every unique index on a table that deletes softly keeps its rule among the
// live rows only (WHERE deleted_at IS NULL, or archived_at), or says here why
// a deleted row must keep its value taken.
//
// WHY. Every delete in OneCamp is soft, so a rule over every row keeps a
// deleted row's name taken for ever. V-1470: a project archived in a team
// left its name taken, and a new one of that name answered 409 "This team
// already has a project named ..." while the team's list showed none; teams
// did the same (migration 619). They were the first tables, made before the
// rest of the schema learned to say WHERE deleted_at IS NULL (labels,
// statuses, fields, templates, rooms, releases...). A channel keeps its name
// when archived, as Slack's does, on purpose (allowed below). A new unique
// index on such a table says it too, or its reason goes in
// uniqueOverDeletedAllowed.
func TestEveryUniqueIndexKeepsItsRuleAmongLiveRows(t *testing.T) {
	env := SetupEnv(t)
	rows, err := env.PG.Query(`
		SELECT t.relname, i.relname, pg_get_indexdef(x.indexrelid)
		FROM pg_index x
		JOIN pg_class i ON i.oid = x.indexrelid
		JOIN pg_class t ON t.oid = x.indrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace AND n.nspname = 'public'
		WHERE x.indisunique AND NOT x.indisprimary AND x.indisvalid
		  AND EXISTS (SELECT 1 FROM pg_attribute a
		              WHERE a.attrelid = t.oid AND NOT a.attisdropped AND a.attname IN ('deleted_at', 'archived_at'))
		  AND NOT EXISTS (SELECT 1 FROM pg_attribute a
		              WHERE a.attrelid = t.oid AND NOT a.attisdropped AND a.attname IN ('deleted_at', 'archived_at')
		                AND x.indpred IS NOT NULL
		                AND pg_get_expr(x.indpred, x.indrelid) ~ ('\m' || a.attname || ' IS NULL\M'))
		ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var table, index, def string
		if err := rows.Scan(&table, &index, &def); err != nil {
			t.Fatal(err)
		}
		seen[index] = true
		if _, ok := uniqueOverDeletedAllowed[index]; !ok {
			t.Errorf("%s on %s counts deleted rows, so a deleted row keeps its value taken: add WHERE deleted_at IS NULL (or archived_at), or a reason in uniqueOverDeletedAllowed\n\t%s", index, table, strings.TrimSpace(def))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for index := range uniqueOverDeletedAllowed {
		if !seen[index] {
			t.Errorf("%s is allowed to count deleted rows but is live-only or gone now; take it off uniqueOverDeletedAllowed", index)
		}
	}
}
