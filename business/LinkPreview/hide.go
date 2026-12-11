package business

import (
	"context"
	"errors"

	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	chatDomain "github.com/akashc777/OneCamp/domain/Chat"
	commentDomain "github.com/akashc777/OneCamp/domain/Comment"
	messageDomain "github.com/akashc777/OneCamp/domain/Message"
	postDomain "github.com/akashc777/OneCamp/domain/Post"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	"github.com/google/uuid"
)

// The kinds of message a link card hangs off: a channel's post, a DM's or a
// group's message, and a thread reply to either.
const (
	KindPost    = "post"
	KindChat    = "chat"
	KindComment = "comment"
)

// What Hide answers besides a fault of the graph: the request named no message
// or link it can read, the message isn't there (or was deleted, or its place
// is gone), or the person may not change it.
var (
	ErrBadRequest = errors.New("linkpreview: give a kind (post, chat or comment), a message id and an http(s) link")
	ErrNotFound   = helpers.NotFound("That message isn't there any more.")
	ErrRefused    = errors.New("linkpreview: only the message's sender, or an admin of its channel, can remove its preview")
)

// Viewer is who asks: their graph uid (for the place's membership counts)
// and their user uuid (to match the message's sender).
type Viewer struct {
	UID  string
	UUID string
}

// held is what Hide knows of a message from the graph, the same for every
// kind: its HTML, whether the asker may change it, whether it is gone, and how
// to write the new HTML and tell its readers.
type held struct {
	html string
	// sender: the asker wrote it and is still in its place (the edit rule).
	sender bool
	// admin: the asker is an admin of its channel (the delete rule). DMs and
	// groups have none.
	admin bool
	// gone: the message, or the place it is in, was deleted.
	gone bool
	// serverWritten: a system line or a call's post, which nobody changes.
	serverWritten bool
	// save writes html as the message's text, and nothing else, and sends
	// readers the update without an edit time. A message deleted since it
	// was read is a helpers.ErrNotFound, with nothing written or sent.
	save func(ctx context.Context, html string) error
	// copy is a channel reply's live copy in its channel, when the reply was
	// also sent there: the hide takes the card off both, and the asker must
	// be allowed by the rules of both places (the stricter decides).
	copy *held
}

// may is whether the asker may change the message.
func (m *held) may() bool { return !m.serverWritten && (m.sender || m.admin) }

// readers by kind. A seam: tests stand in for the graph.
var readers = map[string]func(ctx context.Context, v Viewer, id uuid.UUID) (*held, error){
	KindPost:    readPost,
	KindChat:    readChat,
	KindComment: readComment,
}

// Hide takes the card off one link of a message: every link in the message's
// HTML to url's page gains data-preview="off" (MarkOff), so every reader's
// link finder skips it from now on. It answers whether the HTML changed: a
// link already marked, or not in the message, is no write.
//
// The message's sender, while still in its place, or an admin of its channel
// (as with deletes) may; nobody may for a deleted message or a server-written
// one. Every fact is read from the graph by the message's id, never taken
// from the request. The write sets the text alone: no edit time, so the
// message shows no "edited" mark, and its mentions, search entry and links
// stay as they were (only an attribute changed). A thread reply also sent to
// its channel loses the card on its copy there too, when the asker may change
// both.
func Hide(ctx context.Context, v Viewer, kind, id, url string) (bool, error) {
	read, ok := readers[kind]
	parsed, err := uuid.Parse(id)
	if !ok || err != nil || v.UUID == "" {
		return false, ErrBadRequest
	}
	if _, ok := samePage(url); !ok {
		return false, ErrBadRequest
	}
	m, err := read(ctx, v, parsed)
	if errors.Is(err, helpers.ErrNotFound) || (err == nil && (m == nil || m.gone)) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if !m.may() || (m.copy != nil && !m.copy.may()) {
		return false, ErrRefused
	}
	changed := false
	for _, h := range []*held{m, m.copy} {
		if h == nil {
			continue
		}
		next, ok := MarkOff(h.html, url)
		if !ok {
			continue
		}
		switch err := h.save(ctx, next); {
		case err == nil:
			changed = true
		case h == m && errors.Is(err, helpers.ErrNotFound):
			// Deleted since it was read: nothing written, nothing sent.
			return false, ErrNotFound
		case h == m.copy && errors.Is(err, helpers.ErrNotFound):
			// The copy was deleted since it was read: the reply's hide holds.
		default:
			return changed, err
		}
	}
	return changed, nil
}

// Seams: the graph's write and the live updates, which the tests record.
var (
	// writeText writes a live message's text alone (messageDomain.SetLiveText).
	writeText = messageDomain.SetLiveText
	publish   = struct {
		post        func(*mqttStruct.MqttPost, string)
		chat        func(*mqttStruct.MqttChat, string)
		postComment func(*mqttStruct.MqttPostComment, string)
		chatComment func(*mqttStruct.MqttChatComment, string)
	}{mqttBusiness.PublishPost, mqttBusiness.PublishChat, mqttBusiness.PublishPostComment, mqttBusiness.PublishChatComment}
	readPostGraph    = postDomain.GetDgraphPostByUUID
	readChatGraph    = chatDomain.GetDgraphChatByUUID
	readGroupGraph   = chatDomain.GetDgraphDmBasicInfoFromDgraph
	readCommentGraph = commentDomain.GetDgraphCommentWithPlace
)

func readPost(ctx context.Context, v Viewer, id uuid.UUID) (*held, error) {
	p, err := readPostGraph(ctx, id.String(), v.UID)
	if err != nil || p == nil {
		return nil, err
	}
	return heldPost(p, v, id), nil
}

// heldPost is a channel's post as Hide holds it, read with the asker's
// counts in its channel: its sender while a member, or an admin of the
// channel, may change it.
func heldPost(p *dgraphStruct.DgraphPost, v Viewer, id uuid.UUID) *held {
	ch := p.Channel
	m := &held{
		html:          p.Text,
		gone:          helpers.IsSoftDeleted(p.DeletedAt) || ch == nil || helpers.IsSoftDeleted(ch.DeletedAt) || ch.Uuid == "",
		serverWritten: p.ServerWritten(),
	}
	if m.gone {
		return m
	}
	m.sender = p.PostBy != nil && p.PostBy.Uuid == v.UUID && ch.IsMember > 0
	m.admin = ch.IsAdmin > 0
	by, channel := "", ch.Uuid
	if p.PostBy != nil {
		by = p.PostBy.Uuid
	}
	m.save = func(ctx context.Context, html string) error {
		if err := writeText(ctx, messageDomain.PostText, id, html); err != nil {
			return err
		}
		publish.post(&mqttStruct.MqttPost{Type: mqttStruct.TYPE_UPDATE, PostUuid: id.String(), PostHtmlText: html, PostChannelUuid: channel, PostByUserUuid: by}, channel)
		return nil
	}
	return m
}

// readChat follows the edit routes of a DM's and a group's message
// (controllers/Chat UpdateChat, UpdateChatInGroup): the sender alone, the
// person they wrote to still here for a DM, still in the group for a group's.
func readChat(ctx context.Context, v Viewer, id uuid.UUID) (*held, error) {
	c, err := readChatGraph(ctx, id.String())
	if err != nil || c == nil {
		return nil, err
	}
	m := &held{html: c.Body, gone: helpers.IsSoftDeleted(c.DeletedAt) || c.From == nil, serverWritten: c.ServerWritten()}
	if m.gone || c.From.Uuid != v.UUID {
		return m, nil
	}
	var grp string
	switch {
	case c.To != nil:
		m.sender = !helpers.IsSoftDeleted(c.To.DeletedAt)
		grp = helpers.GetGroupingId(c.To.Uuid, c.From.Uuid)
	case c.DM != nil && c.DM.GroupingId != "":
		g, err := readGroupGraph(ctx, v.UID, c.DM.GroupingId)
		if err != nil {
			return nil, err
		}
		m.sender = g != nil && g.ParticipantIsMember > 0
		grp = c.DM.GroupingId
	}
	by := c.From.Uuid
	m.save = func(ctx context.Context, html string) error {
		if err := writeText(ctx, messageDomain.ChatText, id, html); err != nil {
			return err
		}
		publish.chat(&mqttStruct.MqttChat{Type: mqttStruct.TYPE_UPDATE, ChatUuid: id.String(), ChatHtmlText: html, ChatByUserUuid: by, ChatGrpId: grp}, grp)
		return nil
	}
	return m, nil
}

// readComment follows the reply routes: a channel thread's reply by its
// author still in the channel, or a channel admin (DeleteCommentInPost); a
// DM's or group's reply by its author still in the conversation
// (UpdateChatComment). A channel reply also sent to its channel carries its
// live copy there, held by the copy's own place's rule.
func readComment(ctx context.Context, v Viewer, id uuid.UUID) (*held, error) {
	c, err := readCommentGraph(ctx, id.String(), v.UID)
	if err != nil || c == nil {
		return nil, err
	}
	author := c.CommentBy != nil && c.CommentBy.Uuid == v.UUID
	m := &held{html: c.Text, gone: helpers.IsSoftDeleted(c.DeletedAt) || c.CommentBy == nil}
	var tell func(html string)
	switch {
	case c.Post != nil:
		ch := c.Post.Channel
		if helpers.IsSoftDeleted(c.Post.DeletedAt) || ch == nil || helpers.IsSoftDeleted(ch.DeletedAt) || ch.Uuid == "" {
			m.gone = true
			break
		}
		m.sender = author && ch.IsMember > 0
		m.admin = ch.IsAdmin > 0
		post, channel := c.Post.Uuid, ch.Uuid
		tell = func(html string) {
			publish.postComment(&mqttStruct.MqttPostComment{Type: mqttStruct.TYPE_UPDATE, PostUuid: post, CommentUuid: id.String(), HTMLText: html, UserUuid: c.CommentBy.Uuid}, channel)
		}
		if len(c.Copy) > 0 && c.Copy[0] != nil {
			if copyID, err := uuid.Parse(c.Copy[0].Uuid); err == nil {
				if cp := heldPost(c.Copy[0], v, copyID); !cp.gone {
					m.copy = cp
				}
			}
		}
	case c.Chat != nil:
		chat := c.Chat
		if helpers.IsSoftDeleted(chat.DeletedAt) || chat.DM == nil || chat.DM.GroupingId == "" {
			m.gone = true
			break
		}
		someoneLeft := (chat.From != nil && helpers.IsSoftDeleted(chat.From.DeletedAt)) || (chat.To != nil && helpers.IsSoftDeleted(chat.To.DeletedAt))
		m.sender = author && chat.DM.ParticipantIsMember > 0 && !someoneLeft
		grp, on := chat.DM.GroupingId, chat.Uuid
		tell = func(html string) {
			publish.chatComment(&mqttStruct.MqttChatComment{Type: mqttStruct.TYPE_UPDATE, ChatUuid: on, ChatGrpId: grp, CommentUuid: id.String(), UserUuid: c.CommentBy.Uuid, HTMLText: html}, grp)
		}
	default:
		// A doc's, a board's or a task's comment: not a message.
		m.gone = true
	}
	m.save = func(ctx context.Context, html string) error {
		if err := writeText(ctx, messageDomain.CommentText, id, html); err != nil {
			return err
		}
		tell(html)
		return nil
	}
	return m, nil
}
