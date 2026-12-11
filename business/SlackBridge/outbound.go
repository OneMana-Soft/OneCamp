package business

// OneCamp → Slack.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	postBusiness "github.com/akashc777/OneCamp/business/Post"
	webhookBusiness "github.com/akashc777/OneCamp/business/Webhook"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/SlackBridge"
	"github.com/google/uuid"
)

var startOnce sync.Once

// The post's words, the bridge's record of what it sent, and the writing and
// forgetting of it, read through seams for tests.
var (
	postText    = postBusiness.GetDgraphPostOnlyTextDgraph
	bridgedPost = model.MessageByPost
	recordSent  = model.RecordOneCampMessage
	forgetSent  = model.DeleteMessage
)

// The bridge's record of a post is read up to bridgedReads times, bridgedWait
// apart, while the read fails; bridgedWait is a seam so a test needn't sit
// through it.
const bridgedReads = 3

var bridgedWait = 200 * time.Millisecond

// readBridgedPost is bridgedPost, read again while it fails: at most
// bridgedReads reads, bridgedWait apart, stopping when ctx ends. The last
// read's answer is its answer; a read that succeeds is never repeated.
func readBridgedPost(ctx context.Context, postUUID uuid.UUID) (*model.Message, error) {
	var (
		sent *model.Message
		err  error
	)
	for read := 0; read < bridgedReads; read++ {
		if read > 0 && !helpers.SleepCtx(ctx, bridgedWait) {
			return nil, ctx.Err()
		}
		if sent, err = bridgedPost(ctx, postUUID); err == nil {
			return sent, nil
		}
	}
	return nil, err
}

// Start subscribes the bridge to workspace events. Inert until Slack is
// connected and a channel linked; safe to call more than once.
func Start() {
	startOnce.Do(func() { webhookBusiness.RegisterEventListener(handleEvent) })
}

func str(data map[string]interface{}, key string) string {
	s, _ := data[key].(string)
	return s
}

func handleEvent(ctx context.Context, eventType string, data map[string]interface{}) {
	switch eventType {
	case "post.created", "post.updated", "post.deleted", "post.comment.created":
	default:
		return
	}
	channelUUID, err := uuid.Parse(str(data, "channel_id"))
	if err != nil {
		return
	}
	st, err := loadState(ctx)
	if err != nil || st == nil {
		return
	}
	link, linked := st.byChannel[channelUUID]
	if !linked {
		return
	}
	// Only while whoever linked it can still read the channel (reach.go). A
	// deletion carries nothing out, so it still takes down what went before.
	if eventType != "post.deleted" && !creatorReads(ctx, link) {
		return
	}
	postUUID, err := uuid.Parse(str(data, "post_id"))
	if err != nil {
		return
	}
	switch eventType {
	case "post.created":
		sendPost(ctx, st, link, postUUID, authorOf(data))
	case "post.updated":
		sendEdit(ctx, st, link, postUUID)
	case "post.deleted":
		sendDelete(ctx, st, link, postUUID)
	case "post.comment.created":
		commentUUID, err := uuid.Parse(str(data, "comment_uuid"))
		if err != nil {
			return
		}
		sendReply(ctx, st, link, postUUID, commentUUID, authorOf(data), str(data, "text"))
	}
}

// authorOf is the name a OneCamp message is shown under in Slack.
func authorOf(data map[string]interface{}) string {
	for _, k := range []string{"author_name", "bot_name"} {
		if s := strings.TrimSpace(str(data, k)); s != "" {
			return s
		}
	}
	return "OneCamp"
}

// postMrkdwn is a post's current text as Slack mrkdwn.
func postMrkdwn(ctx context.Context, postUUID uuid.UUID) string {
	p, err := postText(ctx, postUUID.String())
	if err != nil || p == nil {
		return ""
	}
	return htmlToMrkdwn(p.Text)
}

// sendPost posts a new post to Slack once: a message's events run again until
// they are queued (the outbox's events sink), so the same post.created can be
// heard again, and a post the bridge has a record of is already there (or
// came from Slack). The bridge is a listener nobody runs again, so a record
// that can't be read is read again (readBridgedPost), and one that still
// can't be read sends the post anyway: a rare second copy in Slack while
// Postgres is failing beats a post lost for good. The log names the post by
// its hash, never its id.
func sendPost(ctx context.Context, st *state, link model.Link, postUUID uuid.UUID, author string) {
	sent, err := readBridgedPost(ctx, postUUID)
	if sent != nil || ctx.Err() != nil {
		return
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "SlackBridge outbound: whether post %s is in Slack already couldn't be read, so it is sent anyway: %v", helpers.HashString(postUUID.String()), err)
	}
	text := postMrkdwn(ctx, postUUID)
	if text == "" {
		return
	}
	ts, err := st.client().postMessage(ctx, link.SlackChannelID, text, author, "")
	noteDelivery(ctx, err, link.SlackChannelName)
	if err != nil {
		return
	}
	if err := recordSent(ctx, model.Message{
		SlackChannelID: link.SlackChannelID, SlackTs: ts, ChannelUUID: link.ChannelUUID, PostUUID: &postUUID,
	}); err != nil {
		helpers.LogErrorWithContext(ctx, "SlackBridge outbound: record: %v", err)
	}
}

// bridgedCopy is the post's Slack copy for a reply, an edit or a delete, read
// as sendPost reads it (readBridgedPost). A record that still can't be read is
// logged by the post's hash, never its id, and is nil: with no Slack ts to
// hang the call on, nothing can be sent, so the call is skipped.
func bridgedCopy(ctx context.Context, postUUID uuid.UUID, what string) *model.Message {
	m, err := readBridgedPost(ctx, postUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "SlackBridge outbound: post %s's Slack copy couldn't be read, so its %s isn't sent: %v", helpers.HashString(postUUID.String()), what, err)
		return nil
	}
	return m
}

func sendReply(ctx context.Context, st *state, link model.Link, postUUID, commentUUID uuid.UUID, author, plain string) {
	parent := bridgedCopy(ctx, postUUID, "reply")
	if parent == nil {
		// The thread started before the channels were linked, or its Slack
		// copy couldn't be read (logged): Slack has no message to hang the
		// reply on.
		return
	}
	text := slackEscape(strings.TrimSpace(plain))
	if text == "" {
		return
	}
	ts, err := st.client().postMessage(ctx, link.SlackChannelID, text, author, parent.SlackTs)
	noteDelivery(ctx, err, link.SlackChannelName)
	if err != nil {
		return
	}
	_ = recordSent(ctx, model.Message{
		SlackChannelID: link.SlackChannelID, SlackTs: ts, ChannelUUID: link.ChannelUUID,
		PostUUID: &postUUID, CommentUUID: &commentUUID,
	})
}

func sendEdit(ctx context.Context, st *state, link model.Link, postUUID uuid.UUID) {
	m := bridgedCopy(ctx, postUUID, "edit")
	if m == nil || m.Origin != model.OriginOneCamp {
		return
	}
	text := postMrkdwn(ctx, postUUID)
	if text == "" {
		return
	}
	err := st.client().update(ctx, m.SlackChannelID, m.SlackTs, text)
	noteDelivery(ctx, err, link.SlackChannelName)
}

func sendDelete(ctx context.Context, st *state, link model.Link, postUUID uuid.UUID) {
	m := bridgedCopy(ctx, postUUID, "delete")
	if m == nil {
		return
	}
	_ = forgetSent(ctx, m.SlackChannelID, m.SlackTs)
	if m.Origin != model.OriginOneCamp {
		// A Slack person's message removed in OneCamp stays in Slack: the app
		// cannot delete what someone else wrote there.
		return
	}
	err := st.client().delete(ctx, m.SlackChannelID, m.SlackTs)
	var se *SlackError
	if err != nil && errors.As(err, &se) && se.Code == "message_not_found" {
		err = nil
	}
	noteDelivery(ctx, err, link.SlackChannelName)
}
