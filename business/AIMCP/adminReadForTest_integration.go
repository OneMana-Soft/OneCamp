//go:build integration

package business

import (
	"context"

	"github.com/google/uuid"
)

// FailAdminReadsForTest makes every read of whether a server's creator is an
// admin fail with err, until restore is called, so an integration test can
// show what a person sees when that read fails against a real store. It
// exists only in the integration build: the tag keeps it out of the shipped
// binary.
func FailAdminReadsForTest(err error) (restore func()) {
	old := creatorIsAdmin
	creatorIsAdmin = func(context.Context, *uuid.UUID) (bool, error) { return false, err }
	return func() { creatorIsAdmin = old }
}
