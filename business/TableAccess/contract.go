// Package business (TableAccess) decides what someone may do with a table
// (design/tables-vs-airtable/PROGRAM.md §4.2 #66; A5 builds it): read its rows,
// write them, and change the table itself, on the Access Resolver with
// Airtable's roles, field rules and row rules.
//
// DAY 0. The rule is today's (business/DataTable canView, canManage and the
// agent asker rule, opens): an admin, the table's creator, or anyone in the
// workspace for a table shown to the workspace may read it and write its rows;
// an admin or the creator may change it. business/DataTable registers that rule
// here at init, and the Access Resolver's "table" kind decides by it, so A5 can
// move the rule behind the same names without a caller changing. Nothing asks
// Tables yet, so nothing changes by its existing.
package business

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
)

// The Access Resolver's kinds for tables. KindTable is registered at day 0;
// A5 registers the others (a base, a table's field, a table's row).
const (
	KindTable      = "table"
	KindTableField = "table_field"
	KindTableRow   = "table_row"
	KindBase       = "base"
)

// Who is the person a decision is for, never taken from what a client sends:
// the signed-in member or the token's owner, and the agent acting for them.
type Who struct {
	User  uuid.UUID
	Admin bool
	// Agent is the agent acting for User; uuid.Nil when they act themselves.
	Agent uuid.UUID
}

// Decision is what someone may do with one table.
type Decision struct {
	// View is reading the table, its fields and its rows.
	View bool
	// Edit is writing its rows: cells, new rows, deleting rows.
	Edit bool
	// Manage is changing the table itself: fields, views, its settings,
	// deleting it.
	Manage bool
}

// Rules decides tables.
type Rules interface {
	// Resolve is what who may do with table. A table that isn't there, or is
	// deleted, is ErrNotFound.
	Resolve(ctx context.Context, who Who, table uuid.UUID) (Decision, error)
}

var (
	// ErrNotFound is a table that isn't there, or is in the trash.
	ErrNotFound = errors.New("table access: that table isn't there")
	// ErrNotRegistered is a decision asked for before any rule was registered:
	// nothing is allowed by it.
	ErrNotRegistered = errors.New("table access: no rule is registered")
)

// AnswerForbidden is what a member who can open a table but not change it is
// told, the hint on the public API's 403 and MCP's refusal alike. A table they
// can't open reads as one that isn't there, in the public API mapper's words
// for a 404 (business/PublicAPI Refuse(Unseen)): one set of words, so no
// answer tells which tables exist.
const AnswerForbidden = "you can't change this table"

// Refusal is a write a table's edit rules refused (gsheets-collab-05), in
// words that say what is locked and who can change it (ColumnLocked,
// RowLocked). Every surface shows them as they are: the grid, the public
// API, MCP and an agent's answer, and a form.
type Refusal struct{ Words string }

func (r *Refusal) Error() string { return r.Words }

// RefusalWords is err's Refusal's words, when an edit rule refused it.
func RefusalWords(err error) (string, bool) {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Words, true
	}
	return "", false
}

// namesList is names as a sentence lists them: "A", "A and B", "A, B and C".
func namesList(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// whoChanges is who changes a table's rules: its owner, by name when known,
// or an admin.
func whoChanges(owner string) string {
	if owner == "" {
		return "The table's owner or an admin can change that."
	}
	return owner + " (the table's owner) or an admin can change that."
}

// ColumnLocked is the refusal of a change to a locked column: the column, the
// members its rule names (none: only the owner and admins edit it) and the
// table's owner's name ("" when unknown).
func ColumnLocked(column string, editors []string, owner string) string {
	if len(editors) == 0 {
		return `The "` + column + `" column is locked: only the table's owner and admins edit it. They can change that.`
	}
	return `The "` + column + `" column is locked: only ` + namesList(editors) + ` edit it. ` + whoChanges(owner)
}

// RowLocked is the refusal of a change to a row a row rule leaves to others:
// its assignee column's name ("" for none) and the table's owner's name.
func RowLocked(assignee string, owner string) string {
	if assignee == "" {
		return "This row is locked: only the person who added it edits it. " + whoChanges(owner)
	}
	return `This row is locked: only the person who added it, or the people in its "` + assignee + `" column, edit it. ` + whoChanges(owner)
}

// InTable is a refusal (ColumnLocked's, RowLocked's) as someone writing in
// another table reads it: it names the table whose rule refused, since the
// column or row is that table's, reached through a link.
func InTable(table, words string) string {
	if words == "" {
		return words
	}
	return `In "` + table + `", ` + strings.ToLower(words[:1]) + words[1:]
}

// Tables is the rule everything asks. business/DataTable registers today's
// at init.
var Tables Rules = noRule{}

// noRule allows nothing: a binary without business/DataTable has no tables.
type noRule struct{}

func (noRule) Resolve(context.Context, Who, uuid.UUID) (Decision, error) {
	return Decision{}, ErrNotRegistered
}
