package business

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
)

// Named versions (tables B1, gsheets-collab-03 item 3; plan release-1011/logs/
// tables-198/b1v285/PLAN-b1.md): a name on a time of a table's row ledger. No
// values are copied, as every point is kept already: putting the table back
// to a version is PutBackTable (restore-to) with its At, under that route's
// own rule (those who manage the table). A name is not a ledgered row write:
// no change set, no live message; the list is read when it is opened.
//
// Who may: list, whoever opens the table (loadViewable); name, whoever edits
// its rows (loadEditable); rename and delete, whoever manages it, or named
// that version, the actor and AlsoFor's person each (versionChange). A token
// acts as its member (apiActor), so an admin's token is a member's.

const (
	// maxVersions is the versions a table keeps not deleted, and
	// maxVersionsEver all it has had, deleted ones too: abuse bounds, counted
	// in the naming statement, which two names at the same moment may each
	// pass by one.
	maxVersions     = 1000
	maxVersionsEver = 5000
	// versionPage is the versions a page lists.
	versionPage = 50
)

var (
	errVersionNotFound = errors.New("version not found")
	errTooManyVersions = badInput("This table keeps 1,000 named versions at most: delete one you no longer need, then name this one")
	errVersionsEver    = badInput("This table has had 5,000 named versions, deleted ones included, the most one table keeps: the table can still be put back to a time without naming it")
)

// IsVersionNotFound is errVersionNotFound: no such version of the table, or
// one deleted already (404).
func IsVersionNotFound(err error) bool { return errors.Is(err, errVersionNotFound) }

// VersionInput is a version's name and, when naming one, its time: none is
// now.
type VersionInput struct {
	Name string     `json:"name"`
	At   *time.Time `json:"at,omitempty"`
}

// VersionItem is a listed version and its namer's name.
type VersionItem struct {
	*model.Version
	ByName string `json:"by_name,omitempty"`
}

// VersionsPage is a page of a table's versions, newest first; Next, when
// there are more, is the cursor the next page is asked for with (the last
// version's at and id, helpers.TimeCursor).
type VersionsPage struct {
	Items []VersionItem `json:"items"`
	More  bool          `json:"more"`
	Next  string        `json:"next,omitempty"`
}

// versionName is a version's name, as itemName has it.
func versionName(s string) (string, error) { return itemName("version", s) }

// itemName is the name of a table's what (a version, a row template)
// trimmed: 1 to maxNameLen runes, as a table's name, of valid UTF-8 without
// NUL (which Postgres's text refuses); refused in words naming what.
func itemName(what, s string) (string, error) {
	name := strings.TrimSpace(s)
	switch {
	case name == "":
		return "", badInput("Give the %s a name", what)
	case !utf8.ValidString(name) || strings.ContainsRune(name, 0):
		return "", badInput("A %s's name can't hold that character", what)
	case tooLong(name, maxNameLen):
		return "", badInput("A %s's name is %d characters at most", what, maxNameLen)
	}
	return name, nil
}

// ListVersions is a page of a table's versions, newest first (cursor: the
// Next of the page before, "" for the first), for whoever may open the table.
// A cursor no page handed out is refused (400) before anything is read.
func ListVersions(ctx context.Context, tableId uuid.UUID, cursor string, actor Actor) (*VersionsPage, error) {
	beforeAt, beforeID, err := helpers.ParseTimeCursor(cursor)
	if err != nil {
		return nil, badInput("Send the cursor the page before handed out")
	}
	if _, err := loadViewable(ctx, tableId, actor); err != nil {
		return nil, err
	}
	got, err := model.Versions(ctx, tableId, beforeAt, beforeID, versionPage+1)
	if err != nil {
		return nil, storeFailed("failed to load versions")
	}
	page := &VersionsPage{Items: make([]VersionItem, 0, min(len(got), versionPage))}
	if len(got) > versionPage {
		got, page.More = got[:versionPage], true
		page.Next = helpers.TimeCursor(got[versionPage-1].At, got[versionPage-1].Id)
	}
	people := make([]uuid.UUID, 0, len(got))
	for _, v := range got {
		people = append(people, v.CreatedBy)
	}
	names, _ := model.PeopleNames(ctx, people)
	for _, v := range got {
		page.Items = append(page.Items, VersionItem{Version: v, ByName: names[v.CreatedBy]})
	}
	return page, nil
}

// NameVersion names a time of a table, now or one that has passed since the
// table was made, for whoever may edit its rows.
func NameVersion(ctx context.Context, tableId uuid.UUID, in VersionInput, actor Actor) (*model.Version, error) {
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	name, err := versionName(in.Name)
	if err != nil {
		return nil, err
	}
	at := time.Now()
	if in.At != nil {
		at = *in.At
	}
	// What Postgres keeps, so restore-to is sent the very time stored.
	at = at.Truncate(time.Microsecond)
	if err := pointInTable(at, t.CreatedAt); err != nil {
		return nil, err
	}
	v, n, err := model.NameVersion(ctx, model.Version{Id: uuid.New(), TableId: tableId, Name: name, At: at, CreatedBy: actor.UserID}, maxVersions, maxVersionsEver)
	switch {
	case err != nil:
		return nil, storeFailed("failed to name the version")
	case v != nil:
		return v, nil
	case n.Live >= maxVersions:
		return nil, errTooManyVersions
	}
	return nil, errVersionsEver
}

// RenameVersion renames a version, for those versionChange allows.
func RenameVersion(ctx context.Context, tableId, versionId uuid.UUID, in VersionInput, actor Actor) (*model.Version, error) {
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	name, err := versionName(in.Name)
	if err != nil {
		return nil, err
	}
	v, err := model.RenameVersion(ctx, tableId, versionId, name, versionChange(ctx, t, actor))
	return versionChanged(ctx, tableId, versionId, v, err)
}

// DeleteVersion deletes a version, softly, for those versionChange allows.
func DeleteVersion(ctx context.Context, tableId, versionId uuid.UUID, actor Actor) (*model.Version, error) {
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	v, err := model.DeleteVersion(ctx, tableId, versionId, versionChange(ctx, t, actor))
	return versionChanged(ctx, tableId, versionId, v, err)
}

// versionChange is who renames or deletes a version: one who manages the
// table changes anyone's, one who named it their own, and an agent asked by
// someone (AlsoFor) only what both of them may.
func versionChange(ctx context.Context, t *model.DataTable, a Actor) model.VersionChange {
	also, has := ctx.Value(alsoKey{}).(Actor)
	if !has {
		also = a
	}
	return model.VersionChange{
		Manages:     canManage(t, a),
		AlsoManages: canManage(t, also),
		Namer:       uuid.NullUUID{UUID: a.UserID, Valid: a.UserID != uuid.Nil},
		AlsoNamer:   uuid.NullUUID{UUID: also.UserID, Valid: also.UserID != uuid.Nil},
	}
}

// versionChanged answers a rename or a delete: the version, or, when nothing
// changed, one read to say why: one that is there wasn't the caller's to
// change (403), else there is no such version of the table (404).
func versionChanged(ctx context.Context, tableId, versionId uuid.UUID, v *model.Version, err error) (*model.Version, error) {
	if err != nil {
		return nil, storeFailed("failed to change the version")
	}
	if v != nil {
		return v, nil
	}
	there, err := model.VersionIsLive(ctx, tableId, versionId)
	switch {
	case err != nil:
		return nil, storeFailed("failed to load the version")
	case there:
		return nil, fmt.Errorf("only who named a version, or who manages the table, changes it: %w", errForbidden)
	}
	return nil, errVersionNotFound
}
