package business

import (
	"context"
	"strings"

	"github.com/google/uuid"

	activityBusiness "github.com/akashc777/OneCamp/business/Activity"
	activityDomain "github.com/akashc777/OneCamp/domain/Activity"
	"github.com/akashc777/OneCamp/helpers"
)

// Seams for the tests: domain/Activity ReadNotices, and the Inbox's teller.
var (
	readNotices    = activityDomain.ReadNotices
	tellInboxMoved = activityBusiness.TellInboxMoved
)

// Opened is a member opening a doc or a board they may read: their own Inbox
// notices about it are read (however they came to it: its push, the Inbox,
// a link), and the view is recorded (RecordView), unless they chose not to
// be. The read is theirs alone and shown to nobody, so it holds with views
// not recorded. The caller must have already verified they can read it (as
// for RecordView). A read that fails is logged and the view still recorded.
func Opened(ctx context.Context, resourceType, resourceUUID, userUUID string) error {
	if user, err := uuid.Parse(userUUID); err == nil {
		if n, err := readNotices(ctx, user, resourceType, strings.ToLower(resourceUUID), now()); err != nil {
			helpers.LogErrorWithContext(ctx, "business/ResourceView Opened: %s notices couldn't be read for %s: %+v", resourceType, helpers.HashString(userUUID), err)
		} else if n > 0 {
			// Their badge moved: their other tabs and devices read it again (V-1401).
			tellInboxMoved(user.String(), "", 0)
		}
	}
	return RecordView(ctx, resourceType, resourceUUID, userUUID)
}
