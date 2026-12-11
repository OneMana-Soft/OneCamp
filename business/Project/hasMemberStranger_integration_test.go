//go:build integration

package business

import (
	"context"
	"errors"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// V-1286: a rule that names people checks each with HasMember, and the check
// tells a no from a read that failed (helpers.RefusedUnless): a no, or
// ErrNotFound, is the rule's refusal; any other error is ours, a 500. So
// someone who isn't there at all (no account by that id, or an id of no
// form) must be a no from HasMember, never another error, or naming a
// stranger in a rule would answer 500 where it answers 400 today.
func TestHasMemberOfSomeoneWhoIsntThereIsANo(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupDgraph(t)
	integration.StubMqttClient(t)

	project := uuid.NewString()
	for _, who := range []string{uuid.NewString(), "not-a-uuid", "0x1"} {
		ok, err := HasMember(ctx, who, project)
		if ok || (err != nil && !errors.Is(err, helpers.ErrNotFound)) {
			t.Errorf("HasMember(%q): (%v, %v), want a no: (false, nil) or not found", who, ok, err)
		}
	}
}
