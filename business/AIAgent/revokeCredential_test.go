package business

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/google/uuid"
)

// CR-738 F2: the inventory's revoke answers "nothing live by that id" with a
// 404 only when the error is a not-found (errors.Is helpers.ErrNotFound), so
// the store's not-found, as RevokeCredential names it, must be one, in the
// words the 404 has always said.
func TestNothingToRevokeIsANotFound(t *testing.T) {
	if !errors.Is(errNothingToRevoke, helpers.ErrNotFound) {
		t.Errorf("errNothingToRevoke isn't a helpers.ErrNotFound, so a credential already gone would answer 503")
	}
	if got := errNothingToRevoke.Error(); got != "that credential is already revoked or expired" {
		t.Errorf("errNothingToRevoke reads %q, want its words unchanged", got)
	}
}

// CR-786 F1: a store that fails is not "nothing live by that id". With no
// database to reach, RevokeCredential must hand back the store's failure, not
// the not-found the controller answers 404, so the inventory says "try again"
// rather than "already revoked" for a credential that may still be live.
func TestRevokeCredentialPassesAFailedStoreOnAsAFailure(t *testing.T) {
	nowhere, err := sql.Open("postgres", "host=127.0.0.1 port=1 user=none dbname=none sslmode=disable connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	oldDB := postgresInit.DBConn
	t.Cleanup(func() { postgresInit.DBConn = oldDB; nowhere.Close() })
	postgresInit.DBConn = &postgresInit.DB{SqlDB: nowhere, DBTimeout: time.Second}

	tok, err := RevokeCredential(context.Background(), uuid.New(), Actor{IsAdmin: true})
	if err == nil {
		t.Fatalf("RevokeCredential with no database returned no error (token %v), want the store's failure", tok)
	}
	if errors.Is(err, helpers.ErrNotFound) {
		t.Errorf("RevokeCredential with no database returned a not-found (%v), so a failed store would answer 404 \"already revoked\"", err)
	}
}
