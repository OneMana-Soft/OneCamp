//go:build integration

package business

// A walk over a base past MaxBaseTables (CODE-REVIEWER-885 item 6): only the
// Tables base, which has no cap, gets there.

import (
	"testing"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/google/uuid"
)

// refusedIn is err's words, when err is a refusal in words.
func refusedIn(t *testing.T, err error) string {
	t.Helper()
	ref, ok := RefusalOf(err)
	if !ok {
		t.Fatalf("not refused in words: %v", err)
	}
	return ref.Words
}

// Past MaxBaseTables (only the Tables base gets there), the home lists the
// first by name and counts them all, and every walk that must cover them
// all refuses in words naming the count.
func TestEveryWalkOverABasePastItsCapSaysSo(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	n := tableBusiness.MaxBaseTables + 1
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `
		INSERT INTO data_tables (id, name, visibility, created_by, general_level, base_id)
		SELECT md5('at17-cap-' || i)::uuid, 'Table ' || lpad(i::text, 4, '0'), 'workspace', $1, 'edit', $2
		FROM generate_series(1, $3) i`, w.member.UserID, DefaultBase, n); err != nil {
		t.Fatal(err)
	}
	home, err := Get(ctx, DefaultBase, w.member)
	if err != nil || len(home.TableList) != tableBusiness.MaxBaseTables || home.Tables != n {
		t.Fatalf("the home lists %d and counts %d (%v), want %d of %d", len(home.TableList), home.Tables, err, tableBusiness.MaxBaseTables, n)
	}
	words := func(what string) string { return "This base has 501 tables; " + what + " at most 500." }
	_, err = TakeSnapshot(ctx, DefaultBase, SnapshotInput{Name: "All"}, w.member)
	if got := refusedIn(t, err); got != words("a snapshot takes") {
		t.Errorf("a snapshot past the cap: %q", got)
	}
	_, err = Duplicate(ctx, DefaultBase, DuplicateInput{}, w.member)
	if got := refusedIn(t, err); got != words("a copy takes") {
		t.Errorf("a copy past the cap: %q", got)
	}
	_, err = Snapshots(ctx, DefaultBase, w.member)
	if got := refusedIn(t, err); got != words("its snapshots are listed for") {
		t.Errorf("the snapshots past the cap: %q", got)
	}
	_, err = RestoreSnapshot(ctx, DefaultBase, uuid.New(), RestoreInput{Preview: true}, w.member)
	if got := refusedIn(t, err); got != words("a restore puts back") {
		t.Errorf("a restore past the cap: %q", got)
	}
}
