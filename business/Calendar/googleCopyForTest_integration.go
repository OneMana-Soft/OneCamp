//go:build integration

package Calendar

import (
	"context"

	adapter "github.com/akashc777/OneCamp/adapter/Calendar"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// SwapGoogleEventCopyForTest sets what makes the one-event copy at Google
// that "Add to Google Calendar too" asks for, and returns what puts the real
// one back. It exists only in the integration build, so no product code can
// reach it.
func SwapGoogleEventCopyForTest(f func(context.Context, uuid.UUID, adapter.CreateOrUpdateEventInput, *model.UserInfo, bool) error) (restore func()) {
	was := copyToGoogle
	copyToGoogle = f
	return func() { copyToGoogle = was }
}

// SwapGoogleCopyWritesForTest sets what sends the one-event copy's later
// writes to Google (an edit, a delete, a guest leaving), and returns what
// puts the real ones back. It exists only in the integration build, so no
// product code can reach it.
func SwapGoogleCopyWritesForTest(
	change func(context.Context, string, adapter.CreateOrUpdateEventInput, *model.UserInfo, bool) error,
	del func(context.Context, string, *model.UserInfo) error,
	leave func(context.Context, string, string, *model.UserInfo) error,
) (restore func()) {
	wasChange, wasDelete, wasLeave := changeAtGoogle, deleteAtGoogle, leaveAtGoogle
	changeAtGoogle, deleteAtGoogle, leaveAtGoogle = change, del, leave
	return func() { changeAtGoogle, deleteAtGoogle, leaveAtGoogle = wasChange, wasDelete, wasLeave }
}
