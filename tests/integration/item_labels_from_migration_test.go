//go:build integration
// +build integration

package integration_test

// Migration 620 lets the label an item carries remember the item it came with
// (a copy takes its source's label): from_kind and from_uuid, both or
// neither. Its down must leave a database the binary before it runs on: the
// two columns and their check gone, every label an item carries still on it,
// and that binary's own statement for setting a label working. Up again
// brings the columns and the check back; a label set with its source
// remembers it again.
//
// Run: go test -tags=integration ./tests/integration/ -run TestItemLabelsFromMigrationUpDownUp -v

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	labelModel "github.com/akashc777/OneCamp/models/postgres/Label"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestItemLabelsFromMigrationUpDownUp(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}

	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(file), "..", "..", "migrations")
	matches, err := filepath.Glob(filepath.Join(dir, "*_item_labels_from.up.sql"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("the migration: %v %v", matches, err)
	}
	n, err := strconv.Atoi(strings.SplitN(filepath.Base(matches[0]), "_", 2)[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strings.TrimSuffix(matches[0], ".up.sql") + ".down.sql"); err != nil {
		t.Fatal(err)
	}

	const kind = "doc"
	by, now := uuid.New(), time.Now()
	label := &labelModel.Label{ID: uuid.New(), Name: "Confidential", Colour: "red", Rank: 10, Rules: []string{"no_export"}, CreatedBy: by}
	if err := labelModel.Insert(ctx, label, now); err != nil {
		t.Fatal(err)
	}
	source, copied, later := uuid.New(), uuid.New(), uuid.New()
	came := labelModel.Source{Kind: kind, Item: source}

	set := func(item uuid.UUID, from *labelModel.Source) {
		t.Helper()
		if err := labelModel.Set(ctx, kind, item, label.ID, by, now, from); err != nil {
			t.Fatalf("set the label on %s: %v", item, err)
		}
	}
	sourceOf := func(item uuid.UUID) *labelModel.Source {
		t.Helper()
		s, err := labelModel.SourceOf(ctx, kind, item)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	count := func(query string) (n int) {
		t.Helper()
		if err := env.PG.QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	columns := func() int {
		return count(`SELECT COUNT(*) FROM information_schema.columns
			WHERE table_name = 'item_labels' AND column_name IN ('from_kind', 'from_uuid')`)
	}
	checks := func() int {
		return count(`SELECT COUNT(*) FROM pg_constraint
			WHERE conname = 'item_labels_from_check' AND conrelid = 'item_labels'::regclass`)
	}
	carries := func(step string, items ...uuid.UUID) {
		t.Helper()
		for _, item := range items {
			if l, err := labelModel.OfItem(ctx, kind, item); err != nil || l == nil || l.ID != label.ID {
				t.Errorf("%s: %s carries %v (%v), want the label", step, item, l, err)
			}
		}
	}
	// halfSource stores a label with a source kind and no source item.
	halfSource := func() error {
		_, err := env.PG.Exec(`INSERT INTO item_labels (id, kind, item_uuid, label_id, set_by, set_at, from_kind)
			VALUES ($1, $2, $3, $4, $5, NOW(), $2)`, uuid.New(), kind, uuid.New(), label.ID, by)
		return err
	}

	// Up: the database the harness migrated from blank.
	set(source, nil)
	set(copied, &came)
	if s := sourceOf(copied); s == nil || *s != came {
		t.Fatalf("up: the copy's label came with %v, want %v", s, came)
	}
	if s := sourceOf(source); s != nil {
		t.Errorf("up: the source's own label came with %v, want none", s)
	}
	if halfSource() == nil {
		t.Error("up: a label was stored with a source kind and no source item")
	}

	m, err := migrate.New("file://"+dir, env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for v, _, _ := m.Version(); v >= uint(n); v, _, _ = m.Version() {
		if err := m.Steps(-1); err != nil {
			t.Fatal(err)
		}
	}

	// Down: the binary before 620 reads labels (OfItem is the same in both
	// binaries) and sets one with the statement it shipped.
	if c := columns(); c != 0 {
		t.Errorf("down: %d source columns left on item_labels, want 0", c)
	}
	if c := checks(); c != 0 {
		t.Errorf("down: the source check left on item_labels")
	}
	carries("down", source, copied)
	if _, err := env.PG.Exec(`INSERT INTO item_labels (id, kind, item_uuid, label_id, set_by, set_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, uuid.New(), kind, later, label.ID, by, now); err != nil {
		t.Errorf("down: the binary before sets a label: %v", err)
	}
	carries("down", later)

	if err := m.Up(); err != nil {
		t.Fatal(err)
	}

	// Up again: the columns and their check are back, every label stays on its
	// item, and the sources the down dropped stay unknown (the binary before
	// kept none) until a label is set with its source again.
	if c := columns(); c != 2 {
		t.Errorf("up again: %d source columns on item_labels, want 2", c)
	}
	if c := checks(); c != 1 {
		t.Errorf("up again: %d source checks on item_labels, want 1", c)
	}
	carries("up again", source, copied, later)
	if s := sourceOf(copied); s != nil {
		t.Errorf("up again: the copy's label came with %v after the down, want none", s)
	}
	set(copied, &came)
	if s := sourceOf(copied); s == nil || *s != came {
		t.Errorf("up again: the copy's label came with %v, want %v", s, came)
	}
	if halfSource() == nil {
		t.Error("up again: a label was stored with a source kind and no source item")
	}
}
