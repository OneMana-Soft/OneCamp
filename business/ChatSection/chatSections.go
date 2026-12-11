// Package business (ChatSection) is a person's sidebar sections (slack-02
// B1): the custom sections they name and file channels and DMs into, the
// rule sections (Unread, External, Agents) they turn on, and Starred's place
// among them. Free on every plan.
//
// PERMISSIONS. A section is its owner's alone: only they read it (it rides
// on their own sidebar read) and only they change it; every write reads the
// section by uuid as a ChatSection node and refuses one that isn't theirs or
// is gone (MayChange) with the same 404 as one that never was, so a uuid
// never says whose it is. A conversation is filed only by someone in it: a
// live channel they are a member of, a DM or group they take part in; any
// other is the same 404. Rule sections list only what the owner's sidebar
// already shows them. The graph text is domain/ChatSection's; each write is
// one transaction there.
package business

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/akashc777/OneCamp/business/Tree/position"
	domain "github.com/akashc777/OneCamp/domain/ChatSection"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// MaxName is how long a section's name may be, in characters.
const MaxName = 80

// ErrNotFound is a section that isn't the person's (or is gone), or a
// conversation they aren't in: one answer for both, which names nothing.
var ErrNotFound = errors.New("chat section: not found")

// Refusals a person can fix, in their own words (helpers.Refused: a 400).
var (
	errName     = helpers.Refused("Give the section a name of up to 80 characters.")
	errRule     = helpers.Refused("That isn't a kind of section.")
	errTooMany  = helpers.Refused("You have 100 sections, the most there can be. Delete one to make another.")
	errRuleName = helpers.Refused("A section that follows a rule keeps its rule's name.")
	errOnlyHere = helpers.Refused("Only Unread, External and Agents can show their conversations only there.")
	errInto     = helpers.Refused("Conversations go into your own sections or Starred.")
	errStarDM   = helpers.Refused("Only a channel can be starred.")
	errKind     = helpers.Refused("Say whether it's a channel or a direct message.")
)

// Person is whose sections they are: their graph uid.
type Person struct{ UID string }

// apply is domain.Apply, a var so a unit test decides without the graph.
var apply = domain.Apply

// rules are the kinds of section there are.
var rules = map[string]bool{
	dgraphStruct.ChatSectionCustom:   true,
	dgraphStruct.ChatSectionUnread:   true,
	dgraphStruct.ChatSectionExternal: true,
	dgraphStruct.ChatSectionAgents:   true,
	dgraphStruct.ChatSectionStarred:  true,
}

// MayChange is whether me may change s: a section read as a ChatSection node
// (the read's own type filter), owned by me, not deleted. The one check
// every section write makes.
func MayChange(s *domain.Section, me string) bool {
	return s != nil && s.Uid != "" && me != "" && s.OwnerUID() == me && !helpers.IsSoftDeleted(s.DeletedAt)
}

// siblings is the person's sections as position orders them.
func siblings(own []domain.Section) []position.Sibling {
	out := make([]position.Sibling, 0, len(own))
	for _, s := range own {
		out = append(out, position.Sibling{ID: s.Uid, Position: s.Position, CreatedAt: s.CreatedAt})
	}
	position.Order(out)
	return out
}

// cleanName is a custom section's name as kept, or an error.
func cleanName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || utf8.RuneCountInString(name) > MaxName {
		return "", errName
	}
	return name, nil
}

// Create makes a section of me's, last in their sidebar: a custom one named
// name, or a rule section (rule unread, external, agents, starred), which is
// one per person: asking again for one they have answers the one they have.
func Create(ctx context.Context, me Person, name, rule string) (*dgraphStruct.DgraphChatSection, error) {
	if !rules[rule] {
		return nil, errRule
	}
	if rule == dgraphStruct.ChatSectionCustom {
		n, err := cleanName(name)
		if err != nil {
			return nil, err
		}
		name = n
	} else {
		name = ""
	}
	out := &dgraphStruct.DgraphChatSection{Uuid: uuid.NewString(), Name: name, Rule: rule}
	err := apply(ctx, me.UID, domain.Ask{}, time.Now().UTC(), func(c *domain.Change) (*domain.Write, error) {
		if rule != dgraphStruct.ChatSectionCustom {
			for _, s := range c.Own {
				if s.Rule == rule {
					out.Uuid, out.Position = s.Uuid, s.Position
					return nil, nil
				}
			}
		}
		if len(c.Own) >= domain.MaxSections {
			return nil, errTooMany
		}
		p, err := position.Place(siblings(c.Own), out.Uuid, position.Where{})
		if err != nil {
			return nil, err
		}
		out.Position = p.Key
		return &domain.Write{Create: out, Renumber: p.Renumber}, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Patch is what Update changes; nil fields stay as they are. After moves the
// section to just after the section of that uuid, or first when it is "".
type Patch struct {
	Name      *string `json:"name"`
	Collapsed *bool   `json:"collapsed"`
	OnlyHere  *bool   `json:"only_here"`
	After     *string `json:"after"`
}

// Update renames, folds, moves or sets "only show here" on a section of me's.
func Update(ctx context.Context, me Person, section string, p Patch) error {
	set := map[string]any{}
	if p.Name != nil {
		n, err := cleanName(*p.Name)
		if err != nil {
			return err
		}
		set["name"] = n
	}
	if p.Collapsed != nil {
		set["collapsed"] = *p.Collapsed
	}
	if p.OnlyHere != nil {
		set["only_here"] = *p.OnlyHere
	}
	return apply(ctx, me.UID, domain.Ask{Section: section}, time.Now().UTC(), func(c *domain.Change) (*domain.Write, error) {
		if !MayChange(c.Section, c.Me) {
			return nil, ErrNotFound
		}
		rule := c.Section.Rule
		if p.Name != nil && rule != dgraphStruct.ChatSectionCustom {
			return nil, errRuleName
		}
		if p.OnlyHere != nil && (rule == dgraphStruct.ChatSectionCustom || rule == dgraphStruct.ChatSectionStarred) {
			return nil, errOnlyHere
		}
		w := &domain.Write{Set: set}
		if p.After != nil {
			where := position.Where{First: *p.After == ""}
			if *p.After != "" {
				for _, s := range c.Own {
					if s.Uuid == *p.After {
						where.After = s.Uid
					}
				}
				if where.After == "" {
					return nil, ErrNotFound
				}
			}
			pl, err := position.Place(siblings(c.Own), c.Section.Uid, where)
			if err != nil {
				return nil, err
			}
			set["position"] = pl.Key
			w.Renumber = pl.Renumber
		}
		return w, nil
	})
}

// Delete takes a section of me's away: its node is stamped deleted and kept
// (every delete is soft), and its conversations go back to Channels and
// Direct messages, where a conversation in no live section is shown.
func Delete(ctx context.Context, me Person, section string) error {
	now := time.Now().UTC()
	return apply(ctx, me.UID, domain.Ask{Section: section}, now, func(c *domain.Change) (*domain.Write, error) {
		if !MayChange(c.Section, c.Me) {
			return nil, ErrNotFound
		}
		return &domain.Write{Set: map[string]any{"deleted_at": now}}, nil
	})
}

// Where a conversation can be moved to besides a section's uuid.
const (
	ToStarred = "starred"
	ToDefault = ""
)

// Move files a conversation of me's (kind "channel" with its uuid, or "dm"
// with its grouping id) into one place: a custom section of theirs (to its
// uuid), Starred (a channel only), or back to Channels or Direct messages
// (""). A conversation is in one place, so it leaves any other section of
// theirs, and a channel moved anywhere but Starred is unstarred.
func Move(ctx context.Context, me Person, kind, id, to string) error {
	ask := domain.Ask{}
	switch kind {
	case "channel":
		ask.Channel = id
	case "dm":
		ask.DM = id
		if to == ToStarred {
			return errStarDM
		}
	default:
		return errKind
	}
	if id == "" {
		return ErrNotFound
	}
	if to != ToStarred && to != ToDefault {
		ask.Section = to
	}
	return apply(ctx, me.UID, ask, time.Now().UTC(), func(c *domain.Change) (*domain.Write, error) {
		if c.Conversation == nil || !c.Conversation.In {
			return nil, ErrNotFound
		}
		w := &domain.Write{File: true}
		switch to {
		case ToStarred:
			w.Star = !c.Starred
		case ToDefault:
			w.Unstar = c.Starred
		default:
			if !MayChange(c.Section, c.Me) {
				return nil, ErrNotFound
			}
			if c.Section.Rule != dgraphStruct.ChatSectionCustom {
				return nil, errInto
			}
			w.Into = c.Section.Uid
			w.Unstar = c.Starred
		}
		return w, nil
	})
}
