package business

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
)

// V-1286: a table check whose read failed (helpers.RefusedUnless) carries the
// refusal's words, but nothing was refused, so a table tool tells the agent
// the table couldn't be read, never that the person has no access.
func TestATableToolsFailedCheckIsNoRefusal(t *testing.T) {
	failed := helpers.RefusedUnless(context.Background(), "business/AI test", false,
		errors.New("pq: connection refused"), errors.New("not authorized for this table"))
	got := mapTableErr(failed, "change the links").Error()
	if got != "failed to change the links: the table couldn't be read just now, try again" {
		t.Errorf("a check that failed reads %q", got)
	}
	if strings.Contains(got, "access") || strings.Contains(got, "authorized") || strings.Contains(got, "pq:") {
		t.Errorf("a check that failed reads as a refusal or its cause: %q", got)
	}
}
