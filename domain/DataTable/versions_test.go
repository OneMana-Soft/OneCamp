package tableDomain

import (
	"strings"
	"testing"
)

// Every statement on a table's named versions is scoped to the table the
// route names and to versions not deleted: a version id from the client is
// never trusted on its own (another table's answers as none).
func TestVersionQueriesNameTheirTableAndLiveRows(t *testing.T) {
	for name, q := range map[string]string{
		"VersionNameSQL":    VersionNameSQL,
		"VersionsSQL":       VersionsSQL,
		"VersionsBeforeSQL": VersionsBeforeSQL,
		"VersionRenameSQL":  VersionRenameSQL,
		"VersionDeleteSQL":  VersionDeleteSQL,
		"VersionLiveSQL":    VersionLiveSQL,
	} {
		if !strings.Contains(q, "table_id = $") || !strings.Contains(q, "deleted_at IS NULL") {
			t.Errorf("%s doesn't name its table and live rows: %s", name, q)
		}
	}
	// The cursor carries the last version's (at, id): the next page compares
	// with it and looks nothing up.
	if !strings.Contains(VersionsBeforeSQL, "(at, id) < ($3::timestamptz, $4::uuid)") || strings.Count(VersionsBeforeSQL, "SELECT") != 1 {
		t.Errorf("VersionsBeforeSQL should compare (at, id) with the cursor's and look nothing up: %s", VersionsBeforeSQL)
	}
	// Both caps are counted inside the one INSERT.
	if !strings.Contains(VersionNameSQL, "INSERT INTO data_table_versions") || strings.Count(VersionNameSQL, "LIMIT") != 2 {
		t.Errorf("VersionNameSQL doesn't count both caps, bounded, in its insert: %s", VersionNameSQL)
	}
}
