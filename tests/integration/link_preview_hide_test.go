//go:build integration

package integration_test

// A link card taken off a message (business/LinkPreview Hide, chat P4) on the
// test Dgraph: a channel's post, a DM's message, a group's message, a channel
// thread's reply (also sent to its channel, so its copy there loses the card
// too) and a DM thread's reply. Each is hidden by someone its place's rule
// allows, refused for someone it doesn't, and refused once deleted; and the
// write itself (domain/Message SetLiveText), run on a message deleted since it
// was read, writes nothing and makes no node. GetDgraphCommentWithPlace reads
// a reply's place, its copy, and the viewer's counts in both.
//
// Run: PKGS=./tests/integration/ integ_rel.sh <wt> <log> '^TestLinkPreviewHideOnTheGraph$'

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	linkPreviewBusiness "github.com/akashc777/OneCamp/business/LinkPreview"
	commentDomain "github.com/akashc777/OneCamp/domain/Comment"
	messageDomain "github.com/akashc777/OneCamp/domain/Message"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestLinkPreviewHideOnTheGraph(t *testing.T) {
	dg := integration.SetupDgraph(t)
	ctx := context.Background()
	const (
		zero = "0001-01-01T00:00:00Z"
		link = "https://example.com/launch"
		body = `<p>See <a href="https://example.com/launch" target="_blank">launch</a> and <a href="https://other.example/">other</a></p>`
	)
	hidden, _ := linkPreviewBusiness.MarkOff(body, link)
	if !strings.Contains(hidden, `data-preview="off"`) || strings.Count(hidden, "data-preview") != 1 {
		t.Fatalf("MarkOff: %s", hidden)
	}
	// ana writes everything; ben moderates the channel and is ana's DM's
	// other person; cat is in the channel and the group, and moderates nothing.
	ana, ben, cat := uuid.NewString(), uuid.NewString(), uuid.NewString()
	id := map[string]string{}
	for _, k := range []string{"post", "root", "reply", "copy", "dm", "dmRoot", "dmReply", "group"} {
		id[k] = uuid.NewString()
	}
	dmGrp, groupGrp := helpers.GetGroupingId(ben, ana), "grp-"+uuid.NewString()
	person := func(name, u string) map[string]any {
		return map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": u, "user_deleted_at": zero}
	}
	ref := func(name string) map[string]any { return map[string]any{"uid": "_:" + name} }
	uids := dg.Mutate(t, []map[string]any{
		person("ana", ana), person("ben", ben), person("cat", cat),
		{"uid": "_:ch", "dgraph.type": "Channel", "ch_uuid": uuid.NewString(), "ch_deleted_at": zero,
			"ch_members": []map[string]any{ref("ana"), ref("ben"), ref("cat")}, "ch_moderators": []map[string]any{ref("ben")}},
		{"uid": "_:dmNode", "dgraph.type": "Dm", "dm_grouping_id": dmGrp, "dm_participants": []map[string]any{ref("ana"), ref("ben")}},
		{"uid": "_:groupNode", "dgraph.type": "Dm", "dm_grouping_id": groupGrp, "dm_participants": []map[string]any{ref("ana"), ref("cat")}},
		// A channel post; and a thread root with ana's reply, also sent to the
		// channel as a post of its own (the copy).
		{"uid": "_:post", "dgraph.type": "Post", "post_uuid": id["post"], "post_text": body, "post_deleted_at": zero, "post_by": ref("ana"), "post_channel": ref("ch")},
		{"uid": "_:root", "dgraph.type": "Post", "post_uuid": id["root"], "post_text": "<p>root</p>", "post_deleted_at": zero, "post_by": ref("ben"), "post_channel": ref("ch")},
		{"uid": "_:reply", "dgraph.type": "Comment", "comment_uuid": id["reply"], "comment_text": body, "comment_deleted_at": zero, "comment_by": ref("ana"), "comment_post": ref("root")},
		{"uid": "_:copy", "dgraph.type": "Post", "post_uuid": id["copy"], "post_text": body, "post_deleted_at": zero, "post_by": ref("ana"), "post_channel": ref("ch"), "post_broadcast_of": ref("reply")},
		// A DM message, a DM thread root with ana's reply, and a group message.
		{"uid": "_:dm", "dgraph.type": "Chat", "chat_uuid": id["dm"], "chat_body_text": body, "chat_deleted_at": zero, "chat_from": ref("ana"), "chat_to": ref("ben"), "chat_dm": ref("dmNode")},
		{"uid": "_:dmRoot", "dgraph.type": "Chat", "chat_uuid": id["dmRoot"], "chat_body_text": "<p>root</p>", "chat_deleted_at": zero, "chat_from": ref("ben"), "chat_to": ref("ana"), "chat_dm": ref("dmNode")},
		{"uid": "_:dmReply", "dgraph.type": "Comment", "comment_uuid": id["dmReply"], "comment_text": body, "comment_deleted_at": zero, "comment_by": ref("ana"), "comment_chat": ref("dmRoot")},
		{"uid": "_:group", "dgraph.type": "Chat", "chat_uuid": id["group"], "chat_body_text": body, "chat_deleted_at": zero, "chat_from": ref("ana"), "chat_dm": ref("groupNode")},
	})
	who := func(name, u string) linkPreviewBusiness.Viewer {
		return linkPreviewBusiness.Viewer{UID: uids[name], UUID: u}
	}
	anaV, benV, catV := who("ana", ana), who("ben", ben), who("cat", cat)

	count := func(t *testing.T, fn string) int {
		t.Helper()
		var res struct {
			Q []struct {
				N int `json:"n"`
			} `json:"q"`
		}
		if err := json.Unmarshal(dg.Query(t, `{ q(func: `+fn+`) { n: count(uid) } }`), &res); err != nil || len(res.Q) != 1 {
			t.Fatalf("count %s: %v", fn, err)
		}
		return res.Q[0].N
	}
	// node is one message's node as the graph holds it now: its text, and
	// whether it has an edit time.
	node := func(t *testing.T, of messageDomain.TextOf, u string) (string, bool) {
		t.Helper()
		var res struct {
			Q []map[string]any `json:"q"`
		}
		updated := strings.TrimSuffix(of.Deleted, "_deleted_at") + "_updated_at"
		if err := json.Unmarshal(dg.Query(t, `{ q(func: eq(`+of.ID+`, "`+u+`")) { `+of.Text+` `+updated+` } }`), &res); err != nil || len(res.Q) != 1 {
			t.Fatalf("%s %s: %d nodes, %v; want one", of.Type, u, len(res.Q), err)
		}
		text, _ := res.Q[0][of.Text].(string)
		_, edited := res.Q[0][updated]
		return text, edited
	}
	textNodes := func(t *testing.T) int {
		t.Helper()
		return count(t, "has(post_text)") + count(t, "has(chat_body_text)") + count(t, "has(comment_text)")
	}

	t.Run("a reply's place, its copy and the viewer's counts are read in one", func(t *testing.T) {
		for _, c := range []struct {
			name                  string
			reply, viewer         string
			member, admin, inDM   uint64
			copyMember, copyAdmin uint64
			copies                int
		}{
			{"a channel reply, as its author", id["reply"], uids["ana"], 1, 0, 0, 1, 0, 1},
			{"a channel reply, as a channel moderator", id["reply"], uids["ben"], 1, 1, 0, 1, 1, 1},
			{"a DM reply, as its author", id["dmReply"], uids["ana"], 0, 0, 1, 0, 0, 0},
		} {
			got, err := commentDomain.GetDgraphCommentWithPlace(ctx, c.reply, c.viewer)
			if err != nil || got == nil || got.Text != body || got.CommentBy == nil || got.CommentBy.Uuid != ana {
				t.Fatalf("%s: %+v, %v; want the reply with its author", c.name, got, err)
			}
			var member, admin, inDM, copyMember, copyAdmin uint64
			if got.Post != nil && got.Post.Channel != nil {
				member, admin = uint64(got.Post.Channel.IsMember), uint64(got.Post.Channel.IsAdmin)
			}
			if got.Chat != nil && got.Chat.DM != nil {
				inDM = uint64(got.Chat.DM.ParticipantIsMember)
				if got.Chat.DM.GroupingId != dmGrp || got.Chat.From == nil || got.Chat.From.Uuid != ben || got.Chat.To == nil || got.Chat.To.Uuid != ana {
					t.Errorf("%s: the DM read as %+v; want its grouping id and both people", c.name, got.Chat)
				}
			}
			if len(got.Copy) != c.copies {
				t.Fatalf("%s: %d copies; want %d", c.name, len(got.Copy), c.copies)
			}
			if c.copies == 1 {
				cp := got.Copy[0]
				if cp.Uuid != id["copy"] || cp.Text != body || cp.PostBy == nil || cp.PostBy.Uuid != ana || cp.Channel == nil {
					t.Fatalf("%s: the copy read as %+v; want its id, text, author and channel", c.name, cp)
				}
				copyMember, copyAdmin = uint64(cp.Channel.IsMember), uint64(cp.Channel.IsAdmin)
			}
			if member != c.member || admin != c.admin || inDM != c.inDM || copyMember != c.copyMember || copyAdmin != c.copyAdmin {
				t.Errorf("%s: member %d admin %d in the DM %d, copy member %d admin %d; want %d %d %d, %d %d",
					c.name, member, admin, inDM, copyMember, copyAdmin, c.member, c.admin, c.inDM, c.copyMember, c.copyAdmin)
			}
		}
		if _, err := commentDomain.GetDgraphCommentWithPlace(ctx, uuid.NewString(), uids["ana"]); !errors.Is(err, helpers.ErrNotFound) {
			t.Errorf("a reply that isn't there: %v; want helpers.ErrNotFound", err)
		}
	})

	for _, c := range []struct {
		name        string
		kind, key   string
		of          messageDomain.TextOf
		right, nope linkPreviewBusiness.Viewer
		deletedAt   string
	}{
		{"a channel post", linkPreviewBusiness.KindPost, "post", messageDomain.PostText, anaV, catV, "post_deleted_at"},
		{"a DM message", linkPreviewBusiness.KindChat, "dm", messageDomain.ChatText, anaV, benV, "chat_deleted_at"},
		{"a group message", linkPreviewBusiness.KindChat, "group", messageDomain.ChatText, anaV, catV, "chat_deleted_at"},
		{"a channel reply, by a channel moderator", linkPreviewBusiness.KindComment, "reply", messageDomain.CommentText, benV, catV, "comment_deleted_at"},
		{"a DM reply", linkPreviewBusiness.KindComment, "dmReply", messageDomain.CommentText, anaV, benV, "comment_deleted_at"},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := id[c.key]
			nodes, same := textNodes(t), count(t, `eq(`+c.of.ID+`, "`+u+`")`)

			if changed, err := linkPreviewBusiness.Hide(ctx, c.nope, c.kind, u, link); !errors.Is(err, linkPreviewBusiness.ErrRefused) || changed {
				t.Fatalf("the wrong person: changed %v, err %v; want refused", changed, err)
			}
			if text, _ := node(t, c.of, u); text != body {
				t.Fatalf("refused, yet the text is now %s", text)
			}

			if changed, err := linkPreviewBusiness.Hide(ctx, c.right, c.kind, u, link); err != nil || !changed {
				t.Fatalf("the right person: changed %v, err %v; want hidden", changed, err)
			}
			if text, edited := node(t, c.of, u); text != hidden || edited {
				t.Fatalf("hidden: text %s, an edit time %v; want the link marked and no edit time", text, edited)
			}
			if c.key == "reply" {
				// Also sent to the channel: its copy there lost the card too.
				if text, edited := node(t, messageDomain.PostText, id["copy"]); text != hidden || edited {
					t.Errorf("the reply's copy: text %s, an edit time %v; want the link marked and no edit time", text, edited)
				}
			}
			if changed, err := linkPreviewBusiness.Hide(ctx, c.right, c.kind, u, link); err != nil || changed {
				t.Errorf("hidden again: changed %v, err %v; want no change", changed, err)
			}

			// Deleted: the hide is a 404, and the write itself, as if the
			// delete landed after the hide's read, writes nothing and makes
			// no node.
			gone := uids[c.key]
			dg.Mutate(t, map[string]any{"uid": gone, c.deletedAt: "2026-12-01T00:00:00Z"})
			if _, err := linkPreviewBusiness.Hide(ctx, c.right, c.kind, u, "https://other.example/"); !errors.Is(err, helpers.ErrNotFound) {
				t.Errorf("deleted: %v; want not found", err)
			}
			if err := messageDomain.SetLiveText(ctx, c.of, uuid.MustParse(u), "<p>written over</p>"); !errors.Is(err, helpers.ErrNotFound) {
				t.Errorf("the write on a deleted message: %v; want not found", err)
			}
			if text, _ := node(t, c.of, u); text != hidden {
				t.Errorf("deleted, yet the text is now %s", text)
			}
			if got := count(t, `eq(`+c.of.ID+`, "`+u+`")`); got != same {
				t.Errorf("%d nodes with its id; want %d", got, same)
			}
			if got := textNodes(t); got != nodes {
				t.Errorf("%d nodes with a message's text; want %d: a write made a node", got, nodes)
			}
		})
	}

	t.Run("a message that was never there is written nowhere", func(t *testing.T) {
		nodes := textNodes(t)
		for _, of := range []messageDomain.TextOf{messageDomain.PostText, messageDomain.ChatText, messageDomain.CommentText} {
			if err := messageDomain.SetLiveText(ctx, of, uuid.New(), "<p>nobody's</p>"); !errors.Is(err, helpers.ErrNotFound) {
				t.Errorf("%s: %v; want not found", of.Type, err)
			}
		}
		if got := textNodes(t); got != nodes {
			t.Errorf("%d nodes with a message's text; want %d: a write made a node", got, nodes)
		}
	})
}
