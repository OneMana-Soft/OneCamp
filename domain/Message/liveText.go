package domain

// A message's text written alone, and only while the message is live: a link
// card taken off a message (business/LinkPreview) changes one attribute of
// its HTML, which is no edit, so nothing else of the message moves (no edit
// time, its mentions and search entry as they were). The message may have
// been deleted since it was read: the write is one conditional upsert, so a
// deleted message keeps its text, and no write ever makes a node (an empty
// uid(var) would be a new, untyped node carrying the text).

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/models/dgexec"
	"github.com/google/uuid"
)

// TextOf is where a kind of message keeps its text: its type, and the
// predicates of its uuid, its deletion time and its text.
type TextOf struct {
	Type, ID, Deleted, Text string
}

// The three kinds of message whose text SetLiveText writes.
var (
	PostText    = TextOf{Type: "Post", ID: "post_uuid", Deleted: "post_deleted_at", Text: "post_text"}
	ChatText    = TextOf{Type: "Chat", ID: "chat_uuid", Deleted: "chat_deleted_at", Text: "chat_body_text"}
	CommentText = TextOf{Type: "Comment", ID: "comment_uuid", Deleted: "comment_deleted_at", Text: "comment_text"}
)

// errNoLiveMessage is a write that found no live message by its id.
var errNoLiveMessage = helpers.NotFound("That message isn't there any more.")

// SetLiveText writes text as the message's text and nothing else, in one
// upsert that matches the live message of that kind by its id and writes
// only when it matched exactly one. A message deleted (or never there) is a
// helpers.ErrNotFound, with nothing written.
func SetLiveText(ctx context.Context, of TextOf, id uuid.UUID, text string) error {
	q := `query SetText($id: string) {
				m as var(func: eq(` + of.ID + `, $id)) @filter(type(` + of.Type + `) AND ` + dgraphquery.Live(of.Deleted) + `)
				written(func: uid(m)) { uid }
			}`
	res, err := dgexec.Mutate(ctx, q, map[string]string{"$id": id.String()},
		dgexec.Mutation{Set: map[string]string{"uid": dgexec.Var("m"), of.Text: text}, Cond: "@if(eq(len(m), 1))"})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/SetLiveText Failed to write a %s's text err: %+v", of.Type, err)
		return err
	}
	var found struct {
		Written []struct {
			UID string `json:"uid"`
		} `json:"written"`
	}
	if err := json.Unmarshal(res.GetJson(), &found); err != nil {
		return err
	}
	if len(found.Written) != 1 {
		return errNoLiveMessage
	}
	return nil
}

// GetText reads the text of the message of that kind with id as it is
// stored now (an edit carries what it must keep of it, business/LinkPreview
// KeepOff): one read by its indexed id. A message that isn't there is a
// helpers.ErrNotFound.
func GetText(ctx context.Context, of TextOf, id uuid.UUID) (string, error) {
	q := `query GetText($id: string) {
				m(func: eq(` + of.ID + `, $id), first: 1) @filter(type(` + of.Type + `)) { ` + of.Text + ` }
			}`
	got, err := dgexec.First[map[string]any](ctx, q, map[string]string{"$id": id.String()}, "m")
	if errors.Is(err, dgexec.ErrNotFound) {
		return "", errNoLiveMessage
	}
	if err != nil {
		return "", err
	}
	text, _ := (*got)[of.Text].(string)
	return text, nil
}
