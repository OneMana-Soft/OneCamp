package business

import (
	"context"
	"testing"

	userModels "github.com/akashc777/OneCamp/models/postgres/User"
)

// Onboarding's "email works" step is about invitations arriving. The public
// demo sends none whatever key is set (V-1261), so there the step is not done.
func TestOnTheDemoOnboardingSaysEmailDoesNotWork(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "re_test")
	t.Setenv("EMAIL_ESSENTIAL_ONLY", "")
	t.Setenv("DEMO_MODE", "")
	if !emailWorks(context.Background(), userModels.UserInfo{}) {
		t.Fatal("a key and not the demo: email works")
	}
	t.Setenv("DEMO_MODE", "true")
	if emailWorks(context.Background(), userModels.UserInfo{}) {
		t.Error("the demo sends no invitation, but onboarding says email works")
	}
}
