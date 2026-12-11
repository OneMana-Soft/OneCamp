package helpers

import (
	"context"
	"testing"
)

// A member's door is told without marking the work a stranger's, and a
// stranger's door wins where both are set.
func TestAnArrivalDoorIsNeverAStrangersMark(t *testing.T) {
	ctx := WithArrivalDoor(context.Background(), "chat")
	if ArrivalDoor(ctx) != "chat" || IsPublicSubmission(ctx) || SubmissionDoor(ctx) != "" {
		t.Errorf("the chat door: %q, public %v", ArrivalDoor(ctx), IsPublicSubmission(ctx))
	}
	if got := ArrivalDoor(WithSubmissionDoor(ctx, "mail")); got != "mail" {
		t.Errorf("a stranger's door under a member's: %q", got)
	}
	if ArrivalDoor(context.Background()) != "" || ArrivalDoor(WithArrivalDoor(context.Background(), "")) != "" {
		t.Error("no door names one")
	}
	//lint:ignore SA1012 a nil ctx is what the helpers guard against
	if ArrivalDoor(nil) != "" { //nolint:staticcheck
		t.Error("a nil ctx names a door")
	}
}
