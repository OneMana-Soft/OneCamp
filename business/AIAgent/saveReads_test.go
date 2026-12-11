package business

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	aiModels "github.com/akashc777/OneCamp/models/postgres/AI"
	"github.com/google/uuid"
)

// V-1285: saving an agent reads twice before it may refuse: the model it is
// pinned to, and whether whoever added its remote is an admin. A no (no such
// model, not an admin) is the person's to change: a 400 refusal in its words.
// A read that failed is ours: it still refuses (nothing is saved), in the same
// words, but is no Refusal, so an install answers it 500, and the cause is
// logged where the check is. Each is the real CreateAgent, on paths that read
// nothing else.

// errStoreDown is a read that failed.
var errStoreDown = errors.New("pq: connection refused")

// refusedInWords is whether err is a 400 refusal in exactly these words.
func refusedInWords(err error, words string) bool {
	var r *helpers.Refusal
	return errors.As(err, &r) && r.Status == http.StatusBadRequest && r.Msg == words
}

// failedRead checks that err is a failed read's answer: no Refusal, the
// refusal's words, the cause logged at where.
func failedRead(t *testing.T, name string, err error, words, where string, logs *lockedBuffer) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: saved on a read that failed", name)
		return
	}
	var r *helpers.Refusal
	if errors.As(err, &r) {
		t.Errorf("%s: answered as the refusal %#v, want a failure an install answers 500", name, err)
	}
	if err.Error() != words {
		t.Errorf("%s: the form would read %q, want %q", name, err.Error(), words)
	}
	if line := logs.String(); !strings.Contains(line, errStoreDown.Error()) || !strings.Contains(line, where) {
		t.Errorf("%s: the cause isn't logged at the check: %q", name, line)
	}
}

func TestAPinnedModelThatIsntThereIsRefusedAndAFailedLookupIsOurs(t *testing.T) {
	prev := authorizedModel
	t.Cleanup(func() { authorizedModel = prev })
	in := AgentInput{Name: "Triage", ModelPref: uuid.NewString()}
	const words = "selected model is not available"

	authorizedModel = func(context.Context, uuid.UUID) (*aiModels.AuthorizedModel, error) {
		return nil, aiModels.ErrAuthorizedModelNotFound
	}
	if _, err := CreateAgent(context.Background(), in, uuid.New()); !refusedInWords(err, words) {
		t.Errorf("a model that isn't there: %#v, want the 400 refusal %q", err, words)
	}

	authorizedModel = func(context.Context, uuid.UUID) (*aiModels.AuthorizedModel, error) { return nil, errStoreDown }
	logs := captureErrorLogs(t)
	_, err := CreateAgent(context.Background(), in, uuid.New())
	failedRead(t, "a model lookup that failed", err, words, "validateAgentModelPref", logs)
}

func TestARemoteOnThisNetworkIsAnAdminsAndAFailedAdminReadIsOurs(t *testing.T) {
	prev := creatorIsAdmin
	t.Cleanup(func() { creatorIsAdmin = prev })
	in := AgentInput{Name: "Remote", AGUIEndpoint: "https://10.0.0.5/agent"}
	const words = "That address is on this server's own network. Only an admin can add a server or agent there."

	creatorIsAdmin = func(context.Context, *uuid.UUID) (bool, error) { return false, nil }
	if _, err := CreateAgent(context.Background(), in, uuid.New()); !refusedInWords(err, words) {
		t.Errorf("a member adding a remote on this network: %#v, want the 400 refusal", err)
	}

	creatorIsAdmin = func(context.Context, *uuid.UUID) (bool, error) { return false, errStoreDown }
	logs := captureErrorLogs(t)
	_, err := CreateAgent(context.Background(), in, uuid.New())
	// A failed read is never "not an admin", not even in the words of an
	// error a form masks (V-1399): plain words, the cause in the log.
	failedRead(t, "an admin read that failed", err, "Couldn't check whether that address can be used. Please try again.", "remoteReach", logs)

	// An address even an admin may not reach (cloud metadata) doesn't hang
	// on the read: it is refused whatever the read said, the 400 refusal,
	// never the 500, and in the words that hold for everyone, not as if the
	// person weren't an admin (the CR-542 LOW).
	metadata := AgentInput{Name: "Remote", AGUIEndpoint: "http://169.254.169.254/agent"}
	const everyone = "That address can't be reached from here: it is a cloud metadata, link-local or other special address."
	if _, err := CreateAgent(context.Background(), metadata, uuid.New()); !refusedInWords(err, everyone) {
		t.Errorf("an admin read that failed, on an address no one may reach: %#v, want the 400 refusal %q", err, everyone)
	}
}
