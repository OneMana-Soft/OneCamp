package business

import (
	"context"
	"time"

	domain "github.com/akashc777/OneCamp/domain/UserChannelNotification"
	"github.com/akashc777/OneCamp/helpers"
	postgressStruct "github.com/akashc777/OneCamp/models/postgres"
)

// DefaultLevel is the notification level joining a channel gives a member
// (business/Channel AddChannelMemberEdge), and the one unmuting puts back.
const DefaultLevel = postgressStruct.NOTIFICATION_TYPE_ALL

func CreateChannelNotificationType(userId string, channelId string, notificationType string) {
	ctx := context.Background()
	currentTime := time.Now()
	err := domain.CreateChannelNotificationType(ctx, userId, channelId, notificationType, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/CreateChannelNotificationType Failed to create channel notification err: %+v",
			err)
		return
	}
}

func UpdateChannelNotificationType(userId string, channelId string, notificationType string) (err error) {
	ctx := context.Background()

	currentTime := time.Now()
	err = domain.UpdateChannelNotificationType(ctx, userId, channelId, notificationType, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/UpdateChannelNotificationType Failed to update channel notification err: %+v",
			err)
		return
	}
	return
}

// RetireLevel takes a person's level row in a channel away as they leave it,
// and answers the row as it was (nil when they had none) for PutBackLevel.
func RetireLevel(ctx context.Context, userId string, channelId string) (*domain.Level, error) {
	return domain.DeleteNotificationTypeWhenUserIsRemovedFormChannel(ctx, userId, channelId)
}

// PutBackLevel restores a row RetireLevel took, level and updated_at as they
// were, when the removal it was part of didn't happen. A row made since then
// stays as it is.
func PutBackLevel(ctx context.Context, was *domain.Level) error {
	if was == nil {
		return nil
	}
	return domain.CreateChannelNotificationType(ctx, was.UserID, was.ChannelID, was.Type, was.UpdatedAt)
}

func GetNotificationTypeByUserIdAndChannelId(userId string, channelId string) (notificationType string, err error) {
	ctx := context.Background()

	notificationType, err = domain.GetNotificationTypeByUserIdAndChannelId(ctx, userId, channelId)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/UpdateChannelNotificationType Failed to delete user's channel notification err: %+v",
			err)
		return
	}
	return
}
