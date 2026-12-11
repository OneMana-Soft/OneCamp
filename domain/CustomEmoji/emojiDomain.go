package domain

// Postgres access for a workspace's own emoji (migrations/642_custom_emoji):
// one custom_emoji row for each, its picture an attachments row of source
// "emoji". business/Emoji owns the rules (who may add or delete, the name,
// the picture's checks); this file holds the query text and runs it through
// models/pgexec.

import (
	"context"
	"errors"
	"time"

	"github.com/akashc777/OneCamp/models/pgexec"
	postgresStruct "github.com/akashc777/OneCamp/models/postgres"
	"github.com/google/uuid"
)

// Source is the attachments.src_key of an emoji's picture: no file route
// serves it (business/FileAccess refuses it), GET /emoji/{name}/picture does.
const Source = postgresStruct.ATTACHMENT_SRC_EMOJI

// lockKey serialises adds, so a name never becomes another live emoji's
// alias (or the other way round) between the check and the insert.
const lockKey = "custom_emoji.names"

var (
	// ErrTaken is a name or alias that a live emoji already has.
	ErrTaken = errors.New("a live custom emoji already has that name or alias")
	// ErrFull is a workspace that holds as many live custom emoji as it may.
	ErrFull = errors.New("the workspace holds as many custom emoji as it may")
)

// Emoji is one custom_emoji row.
type Emoji struct {
	ID           uuid.UUID
	Name         string
	Aliases      []string
	AttachmentID uuid.UUID
	CreatedBy    uuid.UUID
	CreatedAt    time.Time
}

// New is an emoji to add, with its stored picture.
type New struct {
	ID        uuid.UUID
	Name      string
	Aliases   []string
	PictureID uuid.UUID
	ObjKey    string
	By        uuid.UUID
}

func scan(r pgexec.Row) (e Emoji, err error) {
	err = r.Scan(&e.ID, &e.Name, pgexec.Array(&e.Aliases), &e.AttachmentID, &e.CreatedBy, &e.CreatedAt)
	return
}

const columns = `id, name, aliases, attachment_id, created_by, created_at`

// Taken is the first of names that a live emoji has as its name or an alias,
// "" when none has. One read.
func Taken(ctx context.Context, names []string) (string, error) {
	got, err := pgexec.Query(ctx, `
		SELECT n FROM unnest($1::text[]) AS n
		WHERE EXISTS (SELECT 1 FROM custom_emoji e WHERE e.deleted_at IS NULL AND (e.name = n OR e.aliases @> ARRAY[n]))
		LIMIT 1`, pgexec.Text, pgexec.Array(names))
	if err != nil || len(got) == 0 {
		return "", err
	}
	return got[0], nil
}

// Add writes e and its picture's attachments row together, unless a live
// emoji has one of its names (ErrTaken) or the workspace holds max live ones
// (ErrFull). Adds take one lock, so two at once can't both take a name.
func Add(ctx context.Context, e New, max int) error {
	names := append([]string{e.Name}, e.Aliases...)
	return pgexec.InTx(ctx, func(ctx context.Context) error {
		if err := pgexec.LockXact(ctx, lockKey); err != nil {
			return err
		}
		taken, err := Taken(ctx, names)
		if err != nil {
			return err
		}
		if taken != "" {
			return ErrTaken
		}
		live, err := pgexec.Scalar[int](ctx, `SELECT count(*) FROM custom_emoji WHERE deleted_at IS NULL`)
		if err != nil {
			return err
		}
		if live >= max {
			return ErrFull
		}
		_, err = pgexec.Exec(ctx, `
			WITH picture AS (
				INSERT INTO attachments (id, obj_key, src_key, src_value, created_by)
				VALUES ($1, $2, $3, $4, $5)
				RETURNING id
			)
			INSERT INTO custom_emoji (id, name, aliases, attachment_id, created_by)
			SELECT $6, $7, $8, picture.id, $5 FROM picture`,
			e.PictureID, e.ObjKey, Source, e.ID.String(), e.By, e.ID, e.Name, pgexec.Array(e.Aliases))
		return err
	})
}

// List is the live emoji in name order, at most limit of them. One read.
func List(ctx context.Context, limit int) ([]Emoji, error) {
	return pgexec.Query(ctx, `SELECT `+columns+` FROM custom_emoji WHERE deleted_at IS NULL ORDER BY name LIMIT $1`, scan, limit)
}

// Live is the live emoji with id, if there is one.
func Live(ctx context.Context, id uuid.UUID) (Emoji, bool, error) {
	return pgexec.QueryOne(ctx, `SELECT `+columns+` FROM custom_emoji WHERE id = $1 AND deleted_at IS NULL`, scan, id)
}

// Named is the live emoji whose name or one of whose aliases is name, if there
// is one. One read.
func Named(ctx context.Context, name string) (Emoji, bool, error) {
	return pgexec.QueryOne(ctx, `
		SELECT `+columns+` FROM custom_emoji
		WHERE deleted_at IS NULL AND (name = $1 OR aliases @> ARRAY[$1])
		ORDER BY name = $1 DESC LIMIT 1`, scan, name)
}

// PictureKey is the stored object of the picture of the live emoji called
// name (or with it as an alias), "" when there's none. One read.
func PictureKey(ctx context.Context, name string) (string, error) {
	got, err := pgexec.Query(ctx, `
		SELECT a.obj_key FROM custom_emoji e
		JOIN attachments a ON a.id = e.attachment_id AND a.src_key = $2 AND a.deleted_at IS NULL
		WHERE e.deleted_at IS NULL AND (e.name = $1 OR e.aliases @> ARRAY[$1])
		ORDER BY e.name = $1 DESC LIMIT 1`, pgexec.Text, name, Source)
	if err != nil || len(got) == 0 {
		return "", err
	}
	return got[0], nil
}

// Delete marks the live emoji id deleted: false when it wasn't live.
func Delete(ctx context.Context, id uuid.UUID) (bool, error) {
	n, err := pgexec.Exec(ctx, `UPDATE custom_emoji SET deleted_at = NOW() WHERE id = $1 AND deleted_at IS NULL`, id)
	return n > 0, err
}
