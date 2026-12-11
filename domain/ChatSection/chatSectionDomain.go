// Package domain (ChatSection) holds the graph text of a person's sidebar
// sections (slack-02 B1): the block the sidebar's one read carries, the read
// a section write checks, the write itself, and the External rule's read.
// It decides nothing: business/ChatSection says who may do what, and every
// write runs through models/dgexec in one transaction.
package domain

import (
	"context"
	"strconv"
	"time"

	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/models/dgexec"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// MaxSections is how many live sections a person may keep: the sidebar's
// read lists at most this many, and creating one more is refused.
const MaxSections = 100

var liveSection = "type(ChatSection) AND " + dgraphquery.Live("chat_section_deleted_at")

// SidebarSections is the sidebar read's block of the person's live sections,
// on the person's node (domain/User GetDgraphUserInfoByUUIDForSidebarNav):
// each section's conversations by uuid or grouping id alone, in the same
// request as the rest of the sidebar, so no section costs a read of its own.
// Archived channels leave a section as they leave Channels.
var SidebarSections = `chat_sections: ~chat_section_owner @filter(` + liveSection + `) (first: ` + strconv.Itoa(MaxSections) + `) {
					chat_section_uuid
					chat_section_name
					chat_section_position
					chat_section_rule
					chat_section_only_here
					chat_section_collapsed
					chat_section_created_at
					chat_section_channels @filter(` + dgraphquery.Live("ch_deleted_at") + `) { ch_uuid }
					chat_section_dms { dm_grouping_id }
				}`

// Ask names what a write is about: the section (by uuid) and the
// conversation (a channel's uuid or a DM's grouping id), each "" when none.
type Ask struct {
	Section string
	Channel string
	DM      string
}

// Section is a section node as a write reads it.
type Section struct {
	Uid       string     `json:"uid"`
	Uuid      string     `json:"chat_section_uuid"`
	Rule      string     `json:"chat_section_rule"`
	Position  string     `json:"chat_section_position"`
	CreatedAt time.Time  `json:"chat_section_created_at"`
	DeletedAt *time.Time `json:"chat_section_deleted_at"`
	Owner     *struct {
		Uid string `json:"uid"`
	} `json:"chat_section_owner"`
	// Holds is the asked conversation when the section holds it.
	HoldsChannel []struct {
		Uid string `json:"uid"`
	} `json:"chat_section_channels"`
	HoldsDM []struct {
		Uid string `json:"uid"`
	} `json:"chat_section_dms"`
}

// OwnerUID is whose section it is ("" when the read named no owner).
func (s *Section) OwnerUID() string {
	if s == nil || s.Owner == nil {
		return ""
	}
	return s.Owner.Uid
}

// Conversation is the asked channel or DM as the person sees it: In when
// they are a member (a channel) or a participant (a DM) and it is live.
type Conversation struct {
	Uid string
	In  bool
}

// Change is what a section write checks, read in its own transaction: the
// asked section (any owner's, nil when there is none), the person's live
// sections (for places, the cap and the one-per-rule rule), the asked
// conversation (nil when none was asked or it isn't there), whether the
// person has it starred, and the person's own graph uid.
type Change struct {
	Me           string
	Section      *Section
	Own          []Section
	Conversation *Conversation
	Starred      bool
}

// changeQuery is the read for ask: the person's live sections (each saying
// whether it holds the asked conversation) and their star on the asked
// channel, then the asked section by uuid as a ChatSection node, whoever's
// it is, and the asked channel (live) or DM with whether the person is in
// it. A block for something not asked is left out: an empty uuid is no
// lookup.
func changeQuery(ask Ask) string {
	holds, star, rest := "", "", ""
	if ask.Channel != "" {
		holds = "chat_section_channels @filter(eq(ch_uuid, $ch)) { uid }"
		star = "user_fav_channels @filter(eq(ch_uuid, $ch)) { uid }"
		rest += `
	ch(func: eq(ch_uuid, $ch), first: 1) @filter(type(Channel) AND ` + dgraphquery.Live("ch_deleted_at") + `) {
		uid
		in: count(ch_members @filter(uid($me)))
	}`
	}
	if ask.DM != "" {
		holds = "chat_section_dms @filter(eq(dm_grouping_id, $dm)) { uid }"
		rest += `
	dm(func: eq(dm_grouping_id, $dm), first: 1) @filter(type(Dm)) {
		uid
		in: count(dm_participants @filter(uid($me)))
	}`
	}
	if ask.Section != "" {
		rest += `
	s(func: eq(chat_section_uuid, $s), first: 1) @filter(type(ChatSection)) {
		uid
		chat_section_uuid
		chat_section_rule
		chat_section_position
		chat_section_created_at
		chat_section_deleted_at
		chat_section_owner { uid }
	}`
	}
	return `query q($me: string, $s: string, $ch: string, $dm: string) {
	me(func: uid($me)) @filter(type(User)) {
		uid
		own: ~chat_section_owner @filter(` + liveSection + `) {
			uid
			chat_section_uuid
			chat_section_rule
			chat_section_position
			chat_section_created_at
			` + holds + `
		}
		` + star + `
	}` + rest + `
}`
}

type changeRead struct {
	Me []struct {
		Uid  string    `json:"uid"`
		Own  []Section `json:"own"`
		Favs []struct {
			Uid string `json:"uid"`
		} `json:"user_fav_channels"`
	} `json:"me"`
	S  []Section `json:"s"`
	Ch []struct {
		Uid string `json:"uid"`
		In  int    `json:"in"`
	} `json:"ch"`
	DM []struct {
		Uid string `json:"uid"`
		In  int    `json:"in"`
	} `json:"dm"`
}

// Write is what a section change writes, decided by business/ChatSection
// from its Change. Each part is optional.
type Write struct {
	// Create is a new section of the person's.
	Create *dgraphStruct.DgraphChatSection
	// Set is fields to set on the asked section (Change.Section): name,
	// fold, only-here, position, the deletion stamp. updated_at is added.
	Set map[string]any
	// Renumber gives sections of the person's fresh positions, by uid.
	Renumber map[string]string
	// File moves the asked conversation (Change.Conversation): out of every
	// section of the person's holding it (Change.Own) and into Into ("",
	// none). Star and Unstar add or take off the person's star on the
	// channel asked.
	File   bool
	Into   string
	Star   bool
	Unstar bool
}

// Apply reads the Change for ask in one transaction, hands it to decide, and
// commits the Write decide returns in the same transaction, so two changes
// to one person's sections never interleave a read and a write. A nil Write
// writes nothing.
func Apply(ctx context.Context, me string, ask Ask, now time.Time, decide func(*Change) (*Write, error)) error {
	return dgexec.InTxn(ctx, func(tx *dgexec.Txn) error {
		read, err := dgexec.ReadIn[changeRead](tx, changeQuery(ask), map[string]string{
			"$me": me, "$s": ask.Section, "$ch": ask.Channel, "$dm": ask.DM,
		})
		if err != nil {
			return err
		}
		c := &Change{Me: me}
		if len(read.Me) > 0 {
			c.Own = read.Me[0].Own
			c.Starred = len(read.Me[0].Favs) > 0
		}
		if len(read.S) > 0 {
			c.Section = &read.S[0]
		}
		switch {
		case ask.Channel != "" && len(read.Ch) > 0:
			c.Conversation = &Conversation{Uid: read.Ch[0].Uid, In: read.Ch[0].In > 0}
		case ask.DM != "" && len(read.DM) > 0:
			c.Conversation = &Conversation{Uid: read.DM[0].Uid, In: read.DM[0].In > 0}
		}
		w, err := decide(c)
		if err != nil || w == nil {
			return err
		}
		muts := w.mutations(c, ask, now)
		if len(muts) == 0 {
			return nil
		}
		_, err = tx.Mutate("", nil, muts...)
		return err
	})
}

// mutations is w as Dgraph takes it.
func (w *Write) mutations(c *Change, ask Ask, now time.Time) []dgexec.Mutation {
	var set, del []map[string]any
	if w.Create != nil {
		s := w.Create
		set = append(set, map[string]any{
			"uid":                     "_:section",
			"dgraph.type":             "ChatSection",
			"chat_section_uuid":       s.Uuid,
			"chat_section_name":       s.Name,
			"chat_section_owner":      map[string]any{"uid": c.Me},
			"chat_section_position":   s.Position,
			"chat_section_rule":       s.Rule,
			"chat_section_only_here":  s.OnlyHere,
			"chat_section_collapsed":  s.Collapsed,
			"chat_section_created_at": now,
			"chat_section_updated_at": now,
			"chat_section_deleted_at": time.Time{},
		})
	}
	if len(w.Set) > 0 && c.Section != nil {
		node := map[string]any{"uid": c.Section.Uid, "chat_section_updated_at": now}
		for k, v := range w.Set {
			node["chat_section_"+k] = v
		}
		set = append(set, node)
	}
	for uid, pos := range w.Renumber {
		set = append(set, map[string]any{"uid": uid, "chat_section_position": pos})
	}
	if w.File && c.Conversation != nil {
		edge := "chat_section_channels"
		if ask.Channel == "" {
			edge = "chat_section_dms"
		}
		conv := map[string]any{"uid": c.Conversation.Uid}
		for _, s := range c.Own {
			if len(s.HoldsChannel) > 0 || len(s.HoldsDM) > 0 {
				if s.Uid != w.Into {
					del = append(del, map[string]any{"uid": s.Uid, edge: conv})
				}
			}
		}
		if w.Into != "" {
			set = append(set, map[string]any{"uid": w.Into, edge: conv, "chat_section_updated_at": now})
		}
	}
	if w.Star && c.Conversation != nil {
		set = append(set, map[string]any{"uid": c.Me, "user_fav_channels": map[string]any{"uid": c.Conversation.Uid}})
	}
	if w.Unstar && c.Conversation != nil {
		del = append(del, map[string]any{"uid": c.Me, "user_fav_channels": map[string]any{"uid": c.Conversation.Uid}})
	}
	var muts []dgexec.Mutation
	if len(del) > 0 {
		muts = append(muts, dgexec.Mutation{Delete: del})
	}
	if len(set) > 0 {
		muts = append(muts, dgexec.Mutation{Set: set})
	}
	return muts
}

// externalQuery is which of the person's live channels someone from outside
// the workspace is in: the external people who aren't bots (bots are external
// by class, and have the Agents section), the channels they are members of,
// and of those the person's own.
var externalQuery = `query q($me: string) {
	var(func: eq(is_external, true)) @filter(NOT eq(is_bot, true) AND ` + dgraphquery.Live("user_deleted_at") + `) {
		theirs as ~ch_members
	}
	var(func: uid($me)) {
		mine as user_channels @filter(` + dgraphquery.Live("ch_deleted_at") + `)
	}
	ext(func: uid(mine)) @filter(uid(theirs)) {
		ch_uuid
	}
}`

// ExternalChannels is which of the person's channels (by uuid) have an
// external member who isn't a bot: one read, bounded by the external
// people's memberships and the person's own channels.
func ExternalChannels(ctx context.Context, me string) (map[string]bool, error) {
	rows, err := dgexec.List[struct {
		Uuid string `json:"ch_uuid"`
	}](ctx, externalQuery, map[string]string{"$me": me}, "ext")
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		out[r.Uuid] = true
	}
	return out, nil
}
