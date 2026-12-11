package business

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	messageDomain "github.com/akashc777/OneCamp/domain/Message"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	"github.com/google/uuid"
)

const (
	postID    = "7d0f1a8e-1d2b-4c3e-9f00-0000000000a1"
	chatID    = "7d0f1a8e-1d2b-4c3e-9f00-0000000000b2"
	commentID = "7d0f1a8e-1d2b-4c3e-9f00-0000000000c3"
	link      = "https://example.com/launch"
	// A crafted body: the link twice, another link, a mention, an inline
	// style, entities, a comment and an attribute order the tokenizer must
	// leave exactly as it was.
	crafted = `<p>Look <a href="https://example.com/launch" target="_blank" rel="noopener">launch</a> &amp; <a class=x href='https://other.example/'>other</a>` +
		`<!-- keep --> <span data-mention="u1" style="color:red">@ana</span> again <A HREF="https://example.com/launch#top">here</A></p>`
)

var (
	ana  = Viewer{UID: "0x1", UUID: "ana-uuid"}
	ben  = Viewer{UID: "0x2", UUID: "ben-uuid"}
	then = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
)

// written is one write of a message's text.
type written struct {
	of   messageDomain.TextOf
	id   string
	text string
}

// recorded is what a Hide wrote to the graph and sent to readers. A kind in
// deleted is a message deleted between the read and the write: its write
// matches nothing.
type recorded struct {
	writes   []written
	sent     []any
	channels []string
	deleted  map[messageDomain.TextOf]bool
}

// fakeGraph swaps the graph's reads and writes and the live updates, and puts
// them back after the test.
func fakeGraph(t *testing.T, post *dgraphStruct.DgraphPost, chat *dgraphStruct.DgraphChat, inGroup bool, comment *dgraphStruct.DgraphComment) *recorded {
	t.Helper()
	oldP, oldC, oldG, oldM := readPostGraph, readChatGraph, readGroupGraph, readCommentGraph
	oldW, oldPub := writeText, publish
	t.Cleanup(func() {
		readPostGraph, readChatGraph, readGroupGraph, readCommentGraph = oldP, oldC, oldG, oldM
		writeText, publish = oldW, oldPub
	})
	rec := &recorded{deleted: map[messageDomain.TextOf]bool{}}
	readPostGraph = func(_ context.Context, id, _ string) (*dgraphStruct.DgraphPost, error) {
		if post == nil || id != postID {
			return nil, helpers.NotFound("no post")
		}
		return post, nil
	}
	readChatGraph = func(_ context.Context, id string) (*dgraphStruct.DgraphChat, error) {
		if chat == nil || id != chatID {
			return nil, helpers.NotFound("no chat")
		}
		return chat, nil
	}
	readGroupGraph = func(context.Context, string, string) (*dgraphStruct.DgraphDm, error) {
		if !inGroup {
			return &dgraphStruct.DgraphDm{}, nil
		}
		return &dgraphStruct.DgraphDm{ParticipantIsMember: 1}, nil
	}
	readCommentGraph = func(_ context.Context, id, _ string) (*dgraphStruct.DgraphComment, error) {
		if comment == nil || id != commentID {
			return nil, helpers.NotFound("no comment")
		}
		return comment, nil
	}
	writeText = func(_ context.Context, of messageDomain.TextOf, id uuid.UUID, text string) error {
		if rec.deleted[of] {
			return helpers.NotFound("deleted since it was read")
		}
		rec.writes = append(rec.writes, written{of, id.String(), text})
		return nil
	}
	publish.post = func(m *mqttStruct.MqttPost, to string) {
		rec.sent, rec.channels = append(rec.sent, m), append(rec.channels, to)
	}
	publish.chat = func(m *mqttStruct.MqttChat, to string) {
		rec.sent, rec.channels = append(rec.sent, m), append(rec.channels, to)
	}
	publish.postComment = func(m *mqttStruct.MqttPostComment, to string) {
		rec.sent, rec.channels = append(rec.sent, m), append(rec.channels, to)
	}
	publish.chatComment = func(m *mqttStruct.MqttChatComment, to string) {
		rec.sent, rec.channels = append(rec.sent, m), append(rec.channels, to)
	}
	return rec
}

func channelPost(by string, member, admin uint8) *dgraphStruct.DgraphPost {
	return &dgraphStruct.DgraphPost{
		Uuid: postID, Text: crafted,
		PostBy:  &dgraphStruct.DgraphUser{Uuid: by},
		Channel: &dgraphStruct.DgraphChannel{Uuid: "chan-1", IsMember: member, IsAdmin: admin},
	}
}

// keys is the JSON object's keys, sorted: what a write or an update carries.
func keys(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// The expected HTML: both links to the page marked, everything else as sent.
var hidden = strings.Replace(strings.Replace(crafted, `<a href="https://example.com/launch"`, `<a data-preview="off" href="https://example.com/launch"`, 1),
	`<A HREF="https://example.com/launch#top">`, `<A data-preview="off" HREF="https://example.com/launch#top">`, 1)

// Only the post's sender, while in its channel, or an admin of the channel
// takes a card off; anyone else is refused and nothing is written or sent.
func TestOnlyTheSenderOrAChannelAdminHidesAPreview(t *testing.T) {
	cases := []struct {
		name          string
		post          *dgraphStruct.DgraphPost
		who           Viewer
		want          error
		writesAndSent bool
	}{
		{"the sender, in the channel", channelPost(ana.UUID, 1, 0), ana, nil, true},
		{"someone else in the channel", channelPost(ana.UUID, 1, 0), ben, ErrRefused, false},
		{"the sender, who left the channel", channelPost(ana.UUID, 0, 0), ana, ErrRefused, false},
		{"a channel admin, not the sender", channelPost(ana.UUID, 1, 1), ben, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := fakeGraph(t, c.post, nil, false, nil)
			changed, err := Hide(context.Background(), c.who, KindPost, postID, link)
			if !errors.Is(err, c.want) || changed != c.writesAndSent {
				t.Fatalf("Hide: changed %v, err %v; want %v, %v", changed, err, c.writesAndSent, c.want)
			}
			if got := len(rec.writes) + len(rec.sent); (got == 2) != c.writesAndSent || (got != 0 && got != 2) {
				t.Fatalf("wrote %d and sent %d; want one each only when allowed", len(rec.writes), len(rec.sent))
			}
		})
	}
}

// The write carries the message's text alone (no edit time, no mentions),
// only the link's attribute changed in it, and the live update has no edit
// time either: the message shows no "edited" mark.
func TestAHiddenPreviewWritesOnlyTheTextAndIsNoEdit(t *testing.T) {
	rec := fakeGraph(t, channelPost(ana.UUID, 1, 0), nil, false, nil)
	if _, err := Hide(context.Background(), ana, KindPost, postID, link); err != nil {
		t.Fatal(err)
	}
	if len(rec.writes) != 1 || len(rec.sent) != 1 {
		t.Fatalf("wrote %d, sent %d; want one each", len(rec.writes), len(rec.sent))
	}
	if w := rec.writes[0]; w.of != messageDomain.PostText || w.id != postID {
		t.Errorf("wrote %+v; want the post's text alone", w)
	}
	if got := rec.writes[0].text; got != hidden {
		t.Errorf("wrote\n%s\nwant\n%s", got, hidden)
	}
	sent := rec.sent[0].(*mqttStruct.MqttPost)
	if sent.PostUpdatedAt != nil || strings.Contains(keys(t, sent), "updated") {
		t.Errorf("the update carries %s; want no edit time", keys(t, sent))
	}
	if sent.Type != mqttStruct.TYPE_UPDATE || sent.PostHtmlText != hidden || rec.channels[0] != "chan-1" || sent.PostByUserUuid != ana.UUID {
		t.Errorf("sent %+v to %s; want the post's new HTML to its channel", sent, rec.channels[0])
	}
	// Again: the link is already off, so nothing is written or sent.
	post := channelPost(ana.UUID, 1, 0)
	post.Text = hidden
	rec = fakeGraph(t, post, nil, false, nil)
	if changed, err := Hide(context.Background(), ana, KindPost, postID, link); err != nil || changed || len(rec.writes)+len(rec.sent) != 0 {
		t.Errorf("hiding it twice: changed %v err %v, %d writes; want no write", changed, err, len(rec.writes))
	}
}

// A deleted message, or one in a deleted channel, or one that isn't there,
// is a 404; a system line or a call's post is never changed, by anyone.
func TestADeletedOrServerWrittenMessageKeepsItsPreview(t *testing.T) {
	deleted := channelPost(ana.UUID, 1, 1)
	deleted.DeletedAt = &then
	goneChannel := channelPost(ana.UUID, 1, 1)
	goneChannel.Channel.DeletedAt = &then
	system := channelPost(ana.UUID, 1, 1)
	system.Kind = "huddle"
	for _, c := range []struct {
		name string
		post *dgraphStruct.DgraphPost
		id   string
		want error
	}{
		{"deleted", deleted, postID, ErrNotFound},
		{"its channel deleted", goneChannel, postID, ErrNotFound},
		{"not there", nil, postID, ErrNotFound},
		{"server-written", system, postID, ErrRefused},
	} {
		rec := fakeGraph(t, c.post, nil, false, nil)
		if _, err := Hide(context.Background(), ana, KindPost, c.id, link); !errors.Is(err, c.want) || len(rec.writes) != 0 {
			t.Errorf("%s: err %v, %d writes; want %v and none", c.name, err, len(rec.writes), c.want)
		}
	}
	if !errors.Is(ErrNotFound, helpers.ErrNotFound) {
		t.Error("ErrNotFound must read as helpers.ErrNotFound (a 404)")
	}
}

// What the request names is checked before anything is read: a kind Hide
// knows, a message id that is a uuid, and an http(s) link.
func TestABadHideRequestReadsNothing(t *testing.T) {
	for _, c := range [][3]string{
		{"doc", postID, link},
		{KindPost, "0x12", link},
		{KindPost, postID, "javascript:alert(1)"},
		{KindPost, postID, "ftp://example.com/"},
	} {
		fakeGraph(t, nil, nil, false, nil)
		read := 0
		readPostGraph = func(context.Context, string, string) (*dgraphStruct.DgraphPost, error) { read++; return nil, nil }
		if _, err := Hide(context.Background(), ana, c[0], c[1], c[2]); !errors.Is(err, ErrBadRequest) || read != 0 {
			t.Errorf("%v: err %v, read %d; want a bad request and no read", c, err, read)
		}
	}
}

// A DM's or a group's message: the sender alone (no admin), the person they
// wrote to still here, the sender still in the group; the update goes to the
// conversation without an edit time.
func TestADMOrGroupMessagesPreviewIsTheSendersAlone(t *testing.T) {
	dm := func() *dgraphStruct.DgraphChat {
		return &dgraphStruct.DgraphChat{Uuid: chatID, Body: crafted, From: &dgraphStruct.DgraphUser{Uuid: ana.UUID}, To: &dgraphStruct.DgraphUser{Uuid: ben.UUID}}
	}
	group := func() *dgraphStruct.DgraphChat {
		return &dgraphStruct.DgraphChat{Uuid: chatID, Body: crafted, From: &dgraphStruct.DgraphUser{Uuid: ana.UUID}, DM: &dgraphStruct.DgraphDm{GroupingId: "grp-1"}}
	}
	leftDM := dm()
	leftDM.To.DeletedAt = &then
	for _, c := range []struct {
		name    string
		chat    *dgraphStruct.DgraphChat
		inGroup bool
		who     Viewer
		want    error
		to      string
	}{
		{"a DM's sender", dm(), false, ana, nil, helpers.GetGroupingId(ben.UUID, ana.UUID)},
		{"the DM's other person", dm(), false, ben, ErrRefused, ""},
		{"a DM to someone deactivated", leftDM, false, ana, ErrRefused, ""},
		{"a group's sender, in the group", group(), true, ana, nil, "grp-1"},
		{"a group's sender who left", group(), false, ana, ErrRefused, ""},
		{"someone else in the group", group(), true, ben, ErrRefused, ""},
	} {
		rec := fakeGraph(t, nil, c.chat, c.inGroup, nil)
		_, err := Hide(context.Background(), c.who, KindChat, chatID, link)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err %v; want %v", c.name, err, c.want)
			continue
		}
		if c.want != nil {
			if len(rec.writes)+len(rec.sent) != 0 {
				t.Errorf("%s: refused but wrote or sent", c.name)
			}
			continue
		}
		sent := rec.sent[0].(*mqttStruct.MqttChat)
		if w := rec.writes[0]; w.of != messageDomain.ChatText || w.id != chatID || w.text != hidden || sent.ChatHtmlText != hidden || sent.ChatUpdatedAt != nil || rec.channels[0] != c.to || sent.ChatGrpId != c.to {
			t.Errorf("%s: sent %+v to %s; want the new HTML, no edit time, to %s", c.name, sent, rec.channels[0], c.to)
		}
	}
}

// A thread reply: in a channel, its author still in the channel or a channel
// admin; in a DM or a group, its author still in the conversation. The update
// is the reply's own, to its place, and the write is the text alone.
func TestAThreadRepliesPreviewFollowsItsPlacesRule(t *testing.T) {
	inChannel := func(member, admin uint8) *dgraphStruct.DgraphComment {
		return &dgraphStruct.DgraphComment{Uuid: commentID, Text: crafted, CommentBy: &dgraphStruct.DgraphUser{Uuid: ana.UUID},
			Post: &dgraphStruct.DgraphPost{Uuid: postID, Channel: &dgraphStruct.DgraphChannel{Uuid: "chan-1", IsMember: member, IsAdmin: admin}}}
	}
	inDM := func(member uint64) *dgraphStruct.DgraphComment {
		return &dgraphStruct.DgraphComment{Uuid: commentID, Text: crafted, CommentBy: &dgraphStruct.DgraphUser{Uuid: ana.UUID},
			Chat: &dgraphStruct.DgraphChat{Uuid: chatID, DM: &dgraphStruct.DgraphDm{GroupingId: "grp-1", ParticipantIsMember: member}}}
	}
	// A DM reply whose DM has both its people: one of them deactivated
	// (gone) or both active.
	inDMWith := func(fromGone, toGone bool) *dgraphStruct.DgraphComment {
		c := inDM(1)
		c.Chat.From, c.Chat.To = &dgraphStruct.DgraphUser{Uuid: ana.UUID}, &dgraphStruct.DgraphUser{Uuid: ben.UUID}
		if fromGone {
			c.Chat.From.DeletedAt = &then
		}
		if toGone {
			c.Chat.To.DeletedAt = &then
		}
		return c
	}
	deleted := inChannel(1, 1)
	deleted.DeletedAt = &then
	onADoc := &dgraphStruct.DgraphComment{Uuid: commentID, Text: crafted, CommentBy: &dgraphStruct.DgraphUser{Uuid: ana.UUID}}
	for _, c := range []struct {
		name string
		c    *dgraphStruct.DgraphComment
		who  Viewer
		want error
		to   string
	}{
		{"a channel reply's author", inChannel(1, 0), ana, nil, "chan-1"},
		{"someone else in the channel", inChannel(1, 0), ben, ErrRefused, ""},
		{"a channel admin", inChannel(1, 1), ben, nil, "chan-1"},
		{"a DM reply's author", inDM(1), ana, nil, "grp-1"},
		{"a DM reply's author who left", inDM(0), ana, ErrRefused, ""},
		{"a DM reply's author, both in the DM active", inDMWith(false, false), ana, nil, "grp-1"},
		{"a DM reply's author, the DM's sender deactivated", inDMWith(true, false), ana, ErrRefused, ""},
		{"a DM reply's author, the person written to deactivated", inDMWith(false, true), ana, ErrRefused, ""},
		{"a deleted reply", deleted, ana, ErrNotFound, ""},
		{"a doc's comment", onADoc, ana, ErrNotFound, ""},
	} {
		rec := fakeGraph(t, nil, nil, false, c.c)
		_, err := Hide(context.Background(), c.who, KindComment, commentID, link)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err %v; want %v", c.name, err, c.want)
			continue
		}
		if c.want != nil {
			if len(rec.writes)+len(rec.sent) != 0 {
				t.Errorf("%s: refused but wrote or sent", c.name)
			}
			continue
		}
		if w := rec.writes[0]; w.of != messageDomain.CommentText || w.id != commentID {
			t.Errorf("%s: wrote %+v; want the reply's text alone", c.name, w)
		}
		if rec.writes[0].text != hidden || rec.channels[0] != c.to || strings.Contains(keys(t, rec.sent[0]), "updated") {
			t.Errorf("%s: wrote or sent the wrong thing to %s (want %s)", c.name, rec.channels[0], c.to)
		}
	}
}

// A message deleted between the hide's read and its write: the write matches
// nothing, so the hide is a 404 and no reader is sent anything.
func TestAHideThatMeetsADeleteIsNotFoundAndSendsNothing(t *testing.T) {
	dm := &dgraphStruct.DgraphChat{Uuid: chatID, Body: crafted, From: &dgraphStruct.DgraphUser{Uuid: ana.UUID}, To: &dgraphStruct.DgraphUser{Uuid: ben.UUID}}
	reply := &dgraphStruct.DgraphComment{Uuid: commentID, Text: crafted, CommentBy: &dgraphStruct.DgraphUser{Uuid: ana.UUID},
		Post: &dgraphStruct.DgraphPost{Uuid: postID, Channel: &dgraphStruct.DgraphChannel{Uuid: "chan-1", IsMember: 1}}}
	for _, c := range []struct {
		kind, id string
		of       messageDomain.TextOf
	}{
		{KindPost, postID, messageDomain.PostText},
		{KindChat, chatID, messageDomain.ChatText},
		{KindComment, commentID, messageDomain.CommentText},
	} {
		rec := fakeGraph(t, channelPost(ana.UUID, 1, 0), dm, false, reply)
		rec.deleted[c.of] = true
		changed, err := Hide(context.Background(), ana, c.kind, c.id, link)
		if !errors.Is(err, ErrNotFound) || !errors.Is(err, helpers.ErrNotFound) || changed || len(rec.writes)+len(rec.sent) != 0 {
			t.Errorf("%s: changed %v, err %v, %d writes, %d sent; want a 404 and nothing sent", c.kind, changed, err, len(rec.writes), len(rec.sent))
		}
	}
}

// A thread reply also sent to its channel: its card comes off the copy in
// the channel too, under the copy's own place's rule as well, so the
// stricter of the two decides. A copy deleted since it was read, or whose
// link is already off, leaves the reply's hide as it is.
func TestAReplySentToItsChannelTooLosesItsCardOnTheCopy(t *testing.T) {
	const copyID = "7d0f1a8e-1d2b-4c3e-9f00-0000000000d4"
	reply := func(copyChannel string, member, admin, copyMember, copyAdmin uint8) *dgraphStruct.DgraphComment {
		return &dgraphStruct.DgraphComment{Uuid: commentID, Text: crafted, CommentBy: &dgraphStruct.DgraphUser{Uuid: ana.UUID},
			Post: &dgraphStruct.DgraphPost{Uuid: postID, Channel: &dgraphStruct.DgraphChannel{Uuid: "chan-1", IsMember: member, IsAdmin: admin}},
			Copy: []*dgraphStruct.DgraphPost{{Uuid: copyID, Text: crafted, PostBy: &dgraphStruct.DgraphUser{Uuid: ana.UUID},
				Channel: &dgraphStruct.DgraphChannel{Uuid: copyChannel, IsMember: copyMember, IsAdmin: copyAdmin}}}}
	}
	both := []written{{messageDomain.CommentText, commentID, hidden}, {messageDomain.PostText, copyID, hidden}}
	for _, c := range []struct {
		name  string
		c     *dgraphStruct.DgraphComment
		who   Viewer
		want  error
		wrote []written
	}{
		{"its author, in the channel", reply("chan-1", 1, 0, 1, 0), ana, nil, both},
		{"a channel admin", reply("chan-1", 1, 1, 1, 1), ben, nil, both},
		{"someone else", reply("chan-1", 1, 0, 1, 0), ben, ErrRefused, nil},
		{"its author, the copy in a channel they left", reply("chan-2", 1, 0, 0, 0), ana, ErrRefused, nil},
		{"the thread's admin, not the copy's channel's", reply("chan-2", 1, 1, 1, 0), ben, ErrRefused, nil},
	} {
		rec := fakeGraph(t, nil, nil, false, c.c)
		changed, err := Hide(context.Background(), c.who, KindComment, commentID, link)
		if !errors.Is(err, c.want) || changed != (c.want == nil) {
			t.Errorf("%s: changed %v, err %v; want %v", c.name, changed, err, c.want)
			continue
		}
		if fmt.Sprint(rec.writes) != fmt.Sprint(c.wrote) {
			t.Errorf("%s: wrote %+v; want %+v", c.name, rec.writes, c.wrote)
		}
		if c.want != nil {
			if len(rec.sent) != 0 {
				t.Errorf("%s: refused but sent %d", c.name, len(rec.sent))
			}
			continue
		}
		if len(rec.sent) != 2 || rec.channels[0] != "chan-1" || rec.channels[1] != "chan-1" {
			t.Fatalf("%s: sent %d to %v; want the reply's update and the copy's, to the channel", c.name, len(rec.sent), rec.channels)
		}
		if p, ok := rec.sent[1].(*mqttStruct.MqttPost); !ok || p.PostUuid != copyID || p.PostHtmlText != hidden || p.PostUpdatedAt != nil {
			t.Errorf("%s: the copy's update %+v; want its new HTML with no edit time", c.name, rec.sent[1])
		}
	}

	// The copy's link already off: only the reply is written; and the other
	// way round (an earlier hide that never reached the copy).
	copyOff := reply("chan-1", 1, 0, 1, 0)
	copyOff.Copy[0].Text = hidden
	rec := fakeGraph(t, nil, nil, false, copyOff)
	if changed, err := Hide(context.Background(), ana, KindComment, commentID, link); err != nil || !changed || fmt.Sprint(rec.writes) != fmt.Sprint(both[:1]) {
		t.Errorf("the copy already off: changed %v err %v, wrote %+v; want the reply alone", changed, err, rec.writes)
	}
	replyOff := reply("chan-1", 1, 0, 1, 0)
	replyOff.Text = hidden
	rec = fakeGraph(t, nil, nil, false, replyOff)
	if changed, err := Hide(context.Background(), ana, KindComment, commentID, link); err != nil || !changed || fmt.Sprint(rec.writes) != fmt.Sprint(both[1:]) {
		t.Errorf("the reply already off: changed %v err %v, wrote %+v; want the copy alone", changed, err, rec.writes)
	}

	// The copy deleted since it was read, or in a channel since deleted: the
	// reply's card still comes off, and nothing is sent for the copy.
	rec = fakeGraph(t, nil, nil, false, reply("chan-1", 1, 0, 1, 0))
	rec.deleted[messageDomain.PostText] = true
	if changed, err := Hide(context.Background(), ana, KindComment, commentID, link); err != nil || !changed || fmt.Sprint(rec.writes) != fmt.Sprint(both[:1]) || len(rec.sent) != 1 {
		t.Errorf("the copy deleted meanwhile: changed %v err %v, wrote %+v, sent %d; want the reply alone", changed, err, rec.writes, len(rec.sent))
	}
	goneChannel := reply("chan-2", 1, 0, 0, 0)
	goneChannel.Copy[0].Channel.DeletedAt = &then
	rec = fakeGraph(t, nil, nil, false, goneChannel)
	if changed, err := Hide(context.Background(), ana, KindComment, commentID, link); err != nil || !changed || fmt.Sprint(rec.writes) != fmt.Sprint(both[:1]) {
		t.Errorf("the copy's channel deleted: changed %v err %v, wrote %+v; want the reply alone", changed, err, rec.writes)
	}
}
