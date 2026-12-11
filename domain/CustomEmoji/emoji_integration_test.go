//go:build integration

package domain

// A workspace's own emoji against Postgres 12 with every migration (chat
// B25b, migration 642): an add writes the emoji and its picture's row
// together; a name or alias belongs to one live emoji (two adds at once
// can't both take one); the list is the live ones in name order; a picture
// is found by name or alias; a deleted one frees its names and is found no
// more; the cap holds.
// Run: go test -tags=integration ./domain/CustomEmoji/ -run TestACustomEmoji -v

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestACustomEmojisNamesAreOneLiveEmojisAtATime(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	maya := uuid.New()
	if _, err := pgexec.Exec(ctx, `INSERT INTO users (id, email_id, username, display_name) VALUES ($1, $2, $3, $4)`,
		maya, "maya@example.test", "maya", "Maya"); err != nil {
		t.Fatal(err)
	}
	emoji := func(name string, aliases ...string) New {
		id := uuid.New()
		return New{ID: id, Name: name, Aliases: aliases, PictureID: uuid.New(), ObjKey: maya.String() + "/" + id.String() + "_" + name + ".png", By: maya}
	}

	parrot := emoji("partyparrot", "birb", "pp")
	if err := Add(ctx, parrot, 10); err != nil {
		t.Fatal(err)
	}
	src, err := pgexec.Scalar[string](ctx, `SELECT src_key || ':' || src_value FROM attachments WHERE id = $1`, parrot.PictureID)
	if err != nil || src != "emoji:"+parrot.ID.String() {
		t.Fatalf("its picture's row: %q %v", src, err)
	}

	// A name or alias of a live emoji is taken, as a name or as an alias.
	for _, clash := range []New{emoji("birb"), emoji("other", "partyparrot"), emoji("third", "pp")} {
		if err := Add(ctx, clash, 10); !errors.Is(err, ErrTaken) {
			t.Fatalf("%s %v: %v", clash.Name, clash.Aliases, err)
		}
	}
	if got, _ := Taken(ctx, []string{"free", "pp"}); got != "pp" {
		t.Fatalf("taken: %q", got)
	}

	// Two adds of one alias at once: one takes it.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, e := range []New{emoji("racer-a", "shared"), emoji("racer-b", "shared")} {
		wg.Add(1)
		go func(i int, e New) { defer wg.Done(); errs[i] = Add(ctx, e, 10) }(i, e)
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !(errors.Is(errs[0], ErrTaken) || errors.Is(errs[1], ErrTaken)) {
		t.Fatalf("both or neither took it: %v", errs)
	}

	// Found by name or alias; a taken add wrote no picture row.
	for _, n := range []string{"partyparrot", "birb"} {
		e, ok, err := Named(ctx, n)
		if err != nil || !ok || e.ID != parrot.ID || !slices.Equal(e.Aliases, []string{"birb", "pp"}) {
			t.Fatalf("named %s: %+v %v %v", n, e, ok, err)
		}
		if key, err := PictureKey(ctx, n); err != nil || key != parrot.ObjKey {
			t.Fatalf("picture %s: %q %v", n, key, err)
		}
	}
	pictures, _ := pgexec.Scalar[int](ctx, `SELECT count(*) FROM attachments WHERE src_key = 'emoji'`)
	if pictures != 2 {
		t.Fatalf("%d picture rows, want the parrot's and one racer's", pictures)
	}

	listed, err := List(ctx, 10)
	if err != nil || len(listed) != 2 || listed[0].Name != "partyparrot" || !(listed[1].Name == "racer-a" || listed[1].Name == "racer-b") {
		t.Fatalf("list: %+v %v", listed, err)
	}

	// Deleted: not found, not listed, its names free again; a second delete
	// changes nothing.
	if gone, err := Delete(ctx, parrot.ID); err != nil || !gone {
		t.Fatalf("delete: %v %v", gone, err)
	}
	if gone, _ := Delete(ctx, parrot.ID); gone {
		t.Fatal("deleted twice")
	}
	if _, ok, _ := Named(ctx, "birb"); ok {
		t.Fatal("a deleted emoji's alias is found")
	}
	if key, _ := PictureKey(ctx, "partyparrot"); key != "" {
		t.Fatalf("a deleted emoji's picture: %q", key)
	}
	if _, ok, _ := Live(ctx, parrot.ID); ok {
		t.Fatal("a deleted emoji is live")
	}
	if err := Add(ctx, emoji("partyparrot", "birb"), 10); err != nil {
		t.Fatalf("its names again: %v", err)
	}

	// The cap: two live, at most two.
	if err := Add(ctx, emoji("one-too-many"), 2); !errors.Is(err, ErrFull) {
		t.Fatalf("over the cap: %v", err)
	}
}
