package domain

import (
	"context"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	models "github.com/akashc777/OneCamp/models/postgres/UserChannelNotification"
)

func CreateChannelNotificationType(ctx context.Context, userId string, channelId string, notificationType string, updatedTime time.Time) (err error) {
	query := `
		INSERT INTO users_channel_notification 
		(user_id, channel_id, notification_type, updated_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING
	`
	// The default for someone joining a channel. Someone rejoining already has a
	// row, and it holds the choice they made, which a default must not replace.

	err = models.CreateChannelNotificationType(query, userId, channelId, notificationType, updatedTime)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateChannelNotificationType Failed to create user's channel notification type err: %+v",
			err)
		return
	}
	return
}

func UpdateChannelNotificationType(ctx context.Context, userId string, channelId string, notificationType string, updatedTime time.Time) (err error) {
	query := `
		UPDATE users_channel_notification
        SET notification_type = $1, updated_at = $2
		WHERE user_id = $3 AND channel_id = $4
	`

	err = models.UpdateChannelNotificationType(query, userId, channelId, notificationType, updatedTime)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateChannelNotificationType Failed to update user's channel notification type err: %+v",
			err)
		return
	}
	return
}

// Level is one person's notification level row in a channel.
type Level = models.Level

// DeleteNotificationTypeWhenUserIsRemovedFormChannel takes a person's level
// row in a channel away as they leave it, and answers the row as it was (nil
// when they had none), in the same round trip, so a removal the graph then
// refuses can put it back with CreateChannelNotificationType.
func DeleteNotificationTypeWhenUserIsRemovedFormChannel(ctx context.Context, userId string, channelId string) (was *Level, err error) {
	query := `
		DELETE FROM users_channel_notification
		WHERE user_id = $1 AND channel_id = $2
		RETURNING notification_type, updated_at
	`

	was, err = models.DeleteNotificationTypeWhenUserIsRemovedFormChannel(ctx, query, userId, channelId)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/DeleteNotificationTypeWhenUserIsRemovedFormChannel Failed to delete user's channel notification type err: %+v",
			err)
		return
	}
	return
}

func GetNotificationTypeByUserIdAndChannelId(ctx context.Context, userId string, channelId string) (notificationType string, err error) {
	query := `
		SELECT notification_type
		FROM users_channel_notification
		WHERE user_id = $1 AND channel_id = $2
	`

	notificationType, err = models.GetNotificationTypeByUserIdAndChannelId(query, userId, channelId)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetNotificationTypeByUserIdAndChannelId Failed to user's notification err: %+v",
			err)
		return
	}
	return

}

// GetLevelsInChannel is the notification setting for the channel of each of
// the people (by user id) who are in it, keyed by lower-case user id. Someone
// with no setting isn't in the channel: a member has one from joining
// (business/Channel AddChannelMemberEdge) until they leave or are removed
// (DeleteChannelMemberEdge), which is why this is how a notice knows who is
// in a channel now.
func GetLevelsInChannel(ctx context.Context, channelId string, userIds []string) (map[string]string, error) {
	if len(userIds) == 0 {
		return map[string]string{}, nil
	}
	query := `
		SELECT lower(user_id::text), notification_type
		FROM users_channel_notification
		WHERE channel_id = $1 AND user_id = ANY($2)
	`
	levels, err := models.GetLevelsInChannel(query, channelId, userIds)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetLevelsInChannel Failed to get the members' settings for the channel err: %+v",
			err)
		return nil, err
	}
	return levels, nil
}

// MemberIDs is Members' ids alone: who a broadcast reaches (business/Reach),
// the "@" list's "Not in #launch" and a keyword's reach (business/Post).
func MemberIDs(ctx context.Context, channelID string, limit int) ([]string, error) {
	ids, _, err := Members(ctx, channelID, limit)
	return ids, err
}

// Members is the user ids of the people in a channel now, up to limit (0:
// every one of them), and each one's setting for it, by the same rows
// GetLevelsInChannel reads: each member has a setting for the channel from
// joining until they leave. The Notification Router's all_posts and call
// candidates (business/Notify, every one, with the levels its access step
// would read again: whether each hears is business/NotifyLevel Lets').
func Members(ctx context.Context, channelID string, limit int) (ids []string, levels map[string]string, err error) {
	query := `
		SELECT lower(user_id::text), notification_type::text
		FROM users_channel_notification
		WHERE channel_id = $1
		ORDER BY user_id
		LIMIT NULLIF($2, 0)
	`
	ids, levels, err = models.GetMembers(ctx, query, channelID, limit)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/Members Failed to get the channel's members err: %+v",
			err)
		return nil, nil, err
	}
	return ids, levels, nil
}
