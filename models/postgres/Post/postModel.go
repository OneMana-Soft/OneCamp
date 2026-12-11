package models

import (
	"context"
	"database/sql"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/google/uuid"
)

type Post struct {
	Id          uuid.UUID `gorm:"type:uuid;default:uuid_generate_v4()"`
	ChannelUUID uuid.UUID `gorm:"unique" json:"email_id"`
	CreatedBy   uuid.UUID `json:"user_name"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   time.Time
}

type ChannelPostCount struct {
	ChannelId uuid.UUID
	PostCount uint64
}

func GetPostByUUID(query string, postUUID uuid.UUID) (postInfo *Post, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
	defer cancel()

	var postData Post
	var createdAt sql.NullTime
	var updatedAt sql.NullTime
	var deletedAt sql.NullTime

	row := postgresInit.DBConn.SqlDB.QueryRowContext(ctx, query, postUUID)
	err = row.Scan(
		&postData.Id,
		&postData.ChannelUUID,
		&postData.CreatedBy,
		&createdAt,
		&updatedAt,
		&deletedAt,
	)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetPostByUUID Failed to get post err: %+v",
			err)
		return
	}

	if createdAt.Valid {
		postData.CreatedAt = createdAt.Time
	}

	if updatedAt.Valid {
		postData.UpdatedAt = updatedAt.Time
	}

	if deletedAt.Valid {
		postData.DeletedAt = deletedAt.Time
	}

	return &postData, nil
}

func UpdatePostByUUID(query string, currentTime time.Time, postUUID uuid.UUID) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
	defer cancel()
	_, err = postgresInit.DBConn.SqlDB.ExecContext(
		ctx,
		query,
		currentTime,
		postUUID,
	)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/UpdatePostByUUID Failed to update post err: %+v",
			err)
		return
	}

	return
}

func HardDeletePstByUUID(query string, postUUID uuid.UUID) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
	defer cancel()
	_, err = postgresInit.DBConn.SqlDB.ExecContext(
		ctx,
		query,
		postUUID,
	)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/HardDeletePstByUUID Failed to hard delete post err: %+v",
			err)
		return
	}

	return
}
