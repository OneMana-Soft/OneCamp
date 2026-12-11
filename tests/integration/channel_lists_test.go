//go:build integration
// +build integration

package integration_test

// Every channel list (the archive, the channel browser, its search, the
// sidebar and onboarding's "your channels") returns the same rows, in the
// same order, with the same fields, for the same reader, against a real
// Dgraph. It ran green on the six separate queries first; it pins that one
// ChannelList, read through the same business functions, changed nothing a
// reader sees. A private channel the reader is not in, and one they left a
// second ago, never shows where it should not. Archiving is a channel's soft
// delete: an archived channel shows in no active list, and an archived
// public one the reader left (archLeftPub) in none of their own lists, only
// in the archive and the any-state search, as every public channel does.
//
// Run: go test -tags=integration ./tests/integration/ -run TestEveryChannelListKeepsItsRowsAndOrder -v

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	channelDomain "github.com/akashc777/OneCamp/domain/Channel"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestEveryChannelListKeepsItsRowsAndOrder(t *testing.T) {
	ctx := context.Background()
	integration.StubMqttClient(t)
	integration.ConnectServerPostgres(t)
	dg := integration.SetupDgraph(t)

	const live, gone = "0001-01-01T00:00:00Z", "2026-11-10T00:00:00Z"
	user := func(key, name, full string, bot bool, channels ...string) map[string]any {
		n := map[string]any{"uid": "_:" + key, "dgraph.type": "User", "user_uuid": uuid.NewString(),
			"user_name": name, "user_full_name": full, "is_bot": bot}
		var edges []map[string]any
		for _, c := range channels {
			edges = append(edges, map[string]any{"uid": "_:" + c})
		}
		if len(edges) > 0 {
			n["user_channels"] = edges
		}
		return n
	}
	post := func(key, text, at, deletedAt, by string, files ...string) map[string]any {
		p := map[string]any{"uid": "_:" + key, "dgraph.type": "Post", "post_uuid": uuid.NewString(), "post_text": text,
			"post_created_at": at, "post_deleted_at": deletedAt, "post_by": map[string]any{"uid": "_:" + by}}
		var att []map[string]any
		for _, f := range files {
			att = append(att, map[string]any{"dgraph.type": "Attachment", "attachment_file_name": f})
		}
		if len(att) > 0 {
			p["post_attachments"] = att
		}
		return p
	}
	// The reader ("me") is in pubMember, privMember and the two archived
	// "member" channels, and an admin of pubMember and archPubMember; they were
	// in leftPub, leftPriv and the archived archLeftPub until a second ago.
	// "other" is in the rest.
	mine := []string{"pubMember", "privMember", "leftPub", "leftPriv", "archPubMember", "archPrivMember", "archLeftPub"}
	theirs := []string{"pubNon", "privNon", "archPubNon", "archPrivNon"}
	nodes := []map[string]any{
		user("me", "me", "Me Reader", false, mine...),
		user("other", "other", "Other Person", false, theirs...),
		user("ann", "ann", "Ann Lee", false),
		user("guests", "guests", "Guests", true),
	}
	uuidOf := map[string]string{}
	channel := func(key, name string, private bool, deletedAt string, members []string, admin bool, posts ...map[string]any) {
		uuidOf[key] = uuid.NewString()
		n := map[string]any{"uid": "_:" + key, "dgraph.type": "Channel", "ch_uuid": uuidOf[key], "ch_name": name,
			"ch_icon": "icon-" + key, "ch_private": private, "ch_deleted_at": deletedAt,
			"ch_created_at": "2026-11-01T09:00:00Z", "ch_updated_at": "2026-11-01T09:00:00Z",
			"ch_created_by": map[string]any{"uid": "_:ann"}}
		var m []map[string]any
		for _, who := range members {
			m = append(m, map[string]any{"uid": "_:" + who})
		}
		n["ch_members"] = m
		if admin {
			n["ch_moderators"] = []map[string]any{{"uid": "_:me"}}
		}
		if len(posts) == 0 {
			posts = append(posts, post("p-"+key, "hello "+key, "2026-11-02T10:00:00Z", live, "ann"))
		}
		n["ch_posts"] = posts
		nodes = append(nodes, n)
	}
	me, other := []string{"me"}, []string{"other"}
	channel("pubMember", "general-pub-member", false, live, me, true,
		post("p-pubMember-old", "earlier", "2026-11-01T10:00:00Z", live, "ann"),
		post("p-pubMember", "hello pubMember", "2026-11-02T10:00:00Z", live, "ann", "plan.pdf"),
		post("p-pubMember-gone", "deleted later", "2026-11-03T10:00:00Z", "2026-11-03T11:00:00Z", "ann"))
	channel("pubNon", "general-pub-non", false, live, other, false)
	channel("privMember", "secret-priv-member", true, live, me, false,
		post("p-privMember", "hello privMember", "2026-11-02T10:00:00Z", live, "guests"))
	channel("privNon", "secret-priv-non", true, live, other, false)
	channel("leftPub", "general-left-pub", false, live, me, false)
	channel("leftPriv", "secret-left-priv", true, live, me, false)
	channel("archPubMember", "old-pub-member", false, gone, me, true)
	channel("archPubNon", "old-pub-non", false, gone, other, false)
	channel("archPrivMember", "old-priv-member", true, gone, me, false)
	channel("archPrivNon", "old-priv-non", true, gone, other, false)
	channel("archLeftPub", "old-left-pub", false, gone, me, false)
	uids := dg.Mutate(t, nodes)
	for _, left := range []string{"leftPub", "leftPriv", "archLeftPub"} {
		if err := channelDomain.DeleteChannelMemberEdge(ctx, uids[left], uids["me"]); err != nil {
			t.Fatalf("leave %s: %v", left, err)
		}
	}

	// The golden row of each channel a list may return; admin is filled in
	// per list (only the archive lists ask whether the reader is an admin).
	golden := map[string]string{
		"pubMember":      `general-pub-member private=false archived=false admin=%d icon=icon-pubMember by=ann latest="hello pubMember" from=ann/Ann Lee/uuid/bot=false file=plan.pdf`,
		"pubNon":         `general-pub-non private=false archived=false admin=%d icon=icon-pubNon by=ann latest="hello pubNon" from=ann/Ann Lee/uuid/bot=false`,
		"privMember":     `secret-priv-member private=true archived=false admin=%d icon=icon-privMember by=ann latest="hello privMember" from=guests/Guests/uuid/bot=true`,
		"leftPub":        `general-left-pub private=false archived=false admin=%d icon=icon-leftPub by=ann latest="hello leftPub" from=ann/Ann Lee/uuid/bot=false`,
		"archPubMember":  `old-pub-member private=false archived=true admin=%d icon=icon-archPubMember by=ann latest="hello archPubMember" from=ann/Ann Lee/uuid/bot=false`,
		"archPubNon":     `old-pub-non private=false archived=true admin=%d icon=icon-archPubNon by=ann latest="hello archPubNon" from=ann/Ann Lee/uuid/bot=false`,
		"archPrivMember": `old-priv-member private=true archived=true admin=%d icon=icon-archPrivMember by=ann latest="hello archPrivMember" from=ann/Ann Lee/uuid/bot=false`,
		"archLeftPub":    `old-left-pub private=false archived=true admin=%d icon=icon-archLeftPub by=ann latest="hello archLeftPub" from=ann/Ann Lee/uuid/bot=false`,
	}
	admins := map[string]bool{"pubMember": true, "archPubMember": true}
	// Every row carries these fields, and ch_is_admin only where it is 1.
	const fields = "ch_call_active ch_created_at ch_created_by ch_deleted_at ch_icon ch_name ch_posts ch_private ch_updated_at ch_uuid"
	keyOf := map[string]string{}
	for k, u := range uuidOf {
		keyOf[u] = k
	}
	row := func(c *dgraphStruct.DgraphChannel) string {
		raw, _ := json.Marshal(c)
		var top map[string]json.RawMessage
		_ = json.Unmarshal(raw, &top)
		var keys []string
		for k := range top {
			if k != "ch_is_admin" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		if got := strings.Join(keys, " "); got != fields {
			t.Errorf("%s: fields %q, want %q", c.Name, got, fields)
		}
		if keyOf[c.Uuid] == "" {
			t.Errorf("%s: ch_uuid %q is no fixture channel's", c.Name, c.Uuid)
		}
		by := ""
		if c.CreatedBy != nil {
			by = c.CreatedBy.UserName
		}
		s := fmt.Sprintf("%s private=%v archived=%v admin=%d icon=%s by=%s", c.Name, c.IsPrivate != nil && *c.IsPrivate,
			c.DeletedAt != nil && c.DeletedAt.Year() > 1970, c.IsAdmin, c.IconObj, by)
		for _, p := range c.Posts {
			s += fmt.Sprintf(" latest=%q", p.Text)
			if p.PostBy != nil {
				s += fmt.Sprintf(" from=%s/%s/uuid/bot=%v", p.PostBy.UserName, p.PostBy.UserFullName, p.PostBy.IsBot)
				if p.PostBy.Uuid == "" {
					s += "/no-uuid"
				}
			}
			for _, a := range p.MediaObj {
				s += " file=" + a.FileName
			}
		}
		return s
	}
	uidNum := func(key string) uint64 {
		n, err := strconv.ParseUint(strings.TrimPrefix(uids[key], "0x"), 16, 64)
		if err != nil {
			t.Fatalf("uid of %s: %v", key, err)
		}
		return n
	}

	reader, readerID := uids["me"], uuid.New()
	type list func(search string, page, size int) ([]*dgraphStruct.DgraphChannel, int64, error)
	visible8 := []string{"pubMember", "pubNon", "privMember", "leftPub", "archPubMember", "archPubNon", "archPrivMember", "archLeftPub"}
	for _, l := range []struct {
		name  string
		run   list
		admin bool
		all   []string
		pub   []string // rows for the search "Pub"; nil: the list takes no search
	}{
		{"archive (visible, archived)", func(s string, p, n int) ([]*dgraphStruct.DgraphChannel, int64, error) {
			return channelBusiness.GetArchivedChannelListWithLatestPostWithUserIdAndSearchText(ctx, reader, s, p, n)
		}, true, []string{"archPubMember", "archPubNon", "archPrivMember", "archLeftPub"}, []string{"archPubMember", "archPubNon", "archLeftPub"}},
		{"browser (visible, active)", func(_ string, p, n int) ([]*dgraphStruct.DgraphChannel, int64, error) {
			return channelBusiness.GetAllActiveChannelListWithLatestPost(ctx, reader, p, n)
		}, false, []string{"pubMember", "pubNon", "privMember", "leftPub"}, nil},
		{"browser search (visible, active)", func(s string, p, n int) ([]*dgraphStruct.DgraphChannel, int64, error) {
			return channelBusiness.GetActiveChannelListWithLatestPostWithUserIdAndSearchText(ctx, reader, s, p, n)
		}, false, []string{"pubMember", "pubNon", "privMember", "leftPub"}, []string{"pubMember", "pubNon", "leftPub"}},
		{"search (visible, any)", func(s string, p, n int) ([]*dgraphStruct.DgraphChannel, int64, error) {
			return channelBusiness.GetChannelListWithLatestPostWithUserIdAndSearchText(ctx, reader, s, p, n)
		}, false, visible8, []string{"pubMember", "pubNon", "leftPub", "archPubMember", "archPubNon", "archLeftPub"}},
		{"my archive (mine, archived)", func(_ string, p, n int) ([]*dgraphStruct.DgraphChannel, int64, error) {
			return channelBusiness.GetUserArchivedChannelListWithLatestPost(ctx, reader, readerID, p, n)
		}, true, []string{"archPubMember", "archPrivMember"}, nil},
		{"sidebar (mine, active)", func(_ string, p, n int) ([]*dgraphStruct.DgraphChannel, int64, error) {
			return channelBusiness.GetUserActiveChannelListWithLatestPost(ctx, reader, readerID, p, n)
		}, false, []string{"pubMember", "privMember"}, nil},
	} {
		searches := map[string][]string{"": l.all}
		if l.pub != nil {
			searches["Pub"] = l.pub
		}
		for search, keys := range searches {
			keys = append([]string(nil), keys...)
			sort.Slice(keys, func(i, j int) bool { return uidNum(keys[i]) < uidNum(keys[j]) })
			var want []string
			for _, k := range keys {
				admin := 0
				if l.admin && admins[k] {
					admin = 1
				}
				want = append(want, fmt.Sprintf(golden[k], admin))
			}
			for _, pg := range []struct{ page, size, from, to int }{{0, 50, 0, len(want)}, {1, 2, 2, 4}, {50, 2, len(want), len(want)}} {
				got, total, err := l.run(search, pg.page, pg.size)
				if err != nil {
					t.Fatalf("%s %q page %d/%d: %v", l.name, search, pg.page, pg.size, err)
				}
				from, to := min(pg.from, len(want)), min(pg.to, len(want))
				var rows []string
				for _, c := range got {
					rows = append(rows, row(c))
				}
				if total != int64(len(want)) || strings.Join(rows, "\n") != strings.Join(want[from:to], "\n") {
					t.Errorf("%s %q page %d of %d: total %d, rows\n  %s\nwant total %d, rows\n  %s", l.name, search, pg.page, pg.size,
						total, strings.Join(rows, "\n  "), len(want), strings.Join(want[from:to], "\n  "))
				}
			}
		}
	}
}
