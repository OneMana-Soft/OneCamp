//go:build integration

package notification_test

// The send-time re-check's tests take people out of a channel with the app's
// own removal (V-1329): the re-check reads a person's level row in a channel
// as their membership, and only the real removal shows that row goes with
// the graph edge (V-1438). business/Channel imports business/Notification, so
// the removal is handed over from here, outside the package, before any test
// runs.

import (
	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	notification "github.com/akashc777/OneCamp/business/Notification"
)

func init() { notification.LeaveChannel = channelBusiness.DeleteChannelMemberEdge }
