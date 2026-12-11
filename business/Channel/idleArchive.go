package business

// Idle channels archive themselves (slack-02 B2, Slack's inactive-channel
// rule). A workspace admin sets how many days without a message archive a
// channel (business/Settings ChannelIdleArchiveDays: off by default, free on
// every plan) and may keep any channel they can read out of it; #general and
// the channels new members join are always kept. Once a day the server
// archives what has gone quiet, softly, through the same path as the edit
// dialog's Archive (UpdateChannelInfo: the cache every gate reads is dropped,
// its history is marked in search), and a line in each says why and who can
// bring it back (business/Conversation channelLines.go). A restore is
// MayRestore's, as by hand, and starts the channel's clock again.

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	sweepBusiness "github.com/akashc777/OneCamp/business/Sweep"
	domain "github.com/akashc777/OneCamp/domain/Channel"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// idleArchiveBatch bounds one pass: a workspace turning the rule on over
// years of quiet channels has them archived a hundred a day, each a write to
// both stores and one search update.
const idleArchiveBatch = 100

var (
	// ErrIdleAdminOnly refuses anyone but a workspace admin the rule and its
	// exemptions.
	ErrIdleAdminOnly = &helpers.Refusal{Code: "idle_admin_only", Status: http.StatusForbidden,
		Msg: "Only a workspace admin can choose which channels are archived for being quiet."}
	// ErrIdleNoChannel is a channel there isn't, or one the admin can't read,
	// answered alike so its name is never told.
	ErrIdleNoChannel = &helpers.Refusal{Code: "idle_no_channel", Status: http.StatusNotFound, Msg: "Channel not found."}
	// ErrIdleArchived is an archived channel: the rule never archives it
	// again, so it is restored before it is kept.
	ErrIdleArchived = &helpers.Refusal{Code: "idle_archived", Status: http.StatusConflict,
		Msg: "This channel is archived. Restore it first, then keep it active."}
)

func init() {
	sweepBusiness.Jobs.Register(sweepBusiness.Job{Name: "channel.idle.archive", Every: 24 * time.Hour, RunAtStart: true,
		Run: func(ctx context.Context) error {
			_, err := ArchiveIdleChannels(ctx, time.Now())
			return err
		}})
}

// ArchiveIdleChannels archives the channels nobody has written in for the
// workspace's idle days, as of now, at most idleArchiveBatch of them, and
// answers the uuids of those it archived. With the rule off it reads nothing.
// A channel that fails is logged and left for the next pass; archived ones
// never match again, so a second pass archives nothing new.
func ArchiveIdleChannels(ctx context.Context, now time.Time) ([]string, error) {
	days := settingsBusiness.ChannelIdleArchiveDays()
	if days == 0 {
		return nil, nil
	}
	idle, kept, err := readIdle(ctx, days, now, idleArchiveBatch)
	if err != nil {
		return nil, failed(ErrChannelRead, err)
	}
	if len(idle) == 0 {
		return nil, nil
	}
	// The lines are written as the workspace's automation bot.
	bot, err := userDomain.EnsureSystemBotUser(ctx)
	if err != nil {
		return nil, failed(ErrPersonRead, err)
	}
	var archived []string
	for _, ch := range idle {
		if !idleArchivable(ch, kept) {
			continue
		}
		id, err := uuid.Parse(ch.Uuid)
		if err != nil {
			continue
		}
		change := AsItIs(ch)
		change.ChannelArchived = true
		if err := UpdateChannelInfo(ctx, &change, id); err != nil {
			helpers.LogErrorWithContext(ctx, "business/ArchiveIdleChannels couldn't archive %s: %+v", ch.Uuid, err)
			continue
		}
		EmitIdleArchived(ctx, ch.Uuid, bot.String(), days)
		archived = append(archived, ch.Uuid)
		if len(archived) == idleArchiveBatch {
			break
		}
	}
	return archived, nil
}

// readIdle reads the channels nobody has written in for days as of now, as
// the pass reads them (domain.GetIdleChannels, one query), with the kept set
// to skip them by (idleArchivable): at most limit of them past the kept ones.
// The kept ones may be among those read; read that many more, so they never
// take the places of channels due.
func readIdle(ctx context.Context, days int, now time.Time, limit int) ([]*dgraphStruct.DgraphChannel, map[string]bool, error) {
	kept := alwaysKept()
	idle, err := domain.GetIdleChannels(ctx, now.Add(-time.Duration(days)*24*time.Hour), limit+len(kept))
	return idle, kept, err
}

// MaxIdlePreviewNamed bounds the public channels a preview names.
const MaxIdlePreviewNamed = 20

// IdlePreview is what the next daily pass would archive if the rule were
// Days: how many (Count, at most a pass's hundred; More when there are more
// for the passes after), and the public ones among them by name (Named, at
// most MaxIdlePreviewNamed, in name order). A private channel is counted,
// never named, so the preview tells no one a channel they aren't in.
type IdlePreview struct {
	Days  int      `json:"days"`
	Count int      `json:"count"`
	More  bool     `json:"more"`
	Named []string `json:"named"`
}

// PreviewIdleArchive is what the next daily pass would archive at days
// (IdlePreview), as of now, for actor: a workspace admin (ErrIdleAdminOnly),
// with days in the rule's range (settingsBusiness.ErrChannelIdleArchiveDays).
// It reads what the pass reads, one more, and writes nothing.
func PreviewIdleArchive(ctx context.Context, actor *userModels.UserInfo, days int, now time.Time) (*IdlePreview, error) {
	if !actor.UserPostgresInfo.IsAdmin {
		return nil, ErrIdleAdminOnly
	}
	if days < settingsBusiness.MinChannelIdleArchiveDays || days > settingsBusiness.MaxChannelIdleArchiveDays {
		return nil, settingsBusiness.ErrChannelIdleArchiveDays
	}
	idle, kept, err := readIdle(ctx, days, now, idleArchiveBatch+1)
	if err != nil {
		return nil, failed(ErrChannelRead, err)
	}
	return idlePreviewOf(days, idle, kept), nil
}

// idlePreviewOf counts and names, as IdlePreview says, the channels of idle
// a pass would archive at days. Pure.
func idlePreviewOf(days int, idle []*dgraphStruct.DgraphChannel, kept map[string]bool) *IdlePreview {
	preview := &IdlePreview{Days: days, Named: []string{}}
	for _, ch := range idle {
		if !idleArchivable(ch, kept) {
			continue
		}
		if preview.Count == idleArchiveBatch {
			preview.More = true
			break
		}
		preview.Count++
		if !IsPrivate(ch) && len(preview.Named) < MaxIdlePreviewNamed {
			preview.Named = append(preview.Named, ch.Name)
		}
	}
	sort.Strings(preview.Named)
	return preview
}

// alwaysKept is the channels the rule never archives, by uuid: #general and
// the channels new members join.
func alwaysKept() map[string]bool {
	kept := map[string]bool{}
	if id := settingsBusiness.GeneralChannelID(); id != "" {
		kept[id] = true
	}
	ids, _ := settingsBusiness.DefaultChannelIDs()
	for _, id := range ids {
		kept[id] = true
	}
	return kept
}

// idleArchivable says whether ch, read as idle, may be archived: it is a
// channel, not kept (by uuid, or by being #general), and not archived. Pure.
func idleArchivable(ch *dgraphStruct.DgraphChannel, kept map[string]bool) bool {
	return ch != nil && ch.Uuid != "" && !kept[ch.Uuid] &&
		!strings.EqualFold(ch.Name, GeneralChannelName) && !helpers.IsSoftDeleted(ch.DeletedAt)
}

// IdleExemptChannel is a channel kept out of the idle archive, as Admin lists
// it.
type IdleExemptChannel struct {
	UUID    string `json:"ch_uuid"`
	Name    string `json:"ch_name"`
	Private bool   `json:"ch_private"`
}

// IdleRule is the idle archive as Admin shows it to actor: the days (0 off),
// the range a day count must be in, the kept channels actor can read, and how
// many more are kept that they can't (private ones they aren't in: counted,
// never named).
type IdleRule struct {
	Days    int                 `json:"days"`
	MinDays int                 `json:"min_days"`
	MaxDays int                 `json:"max_days"`
	Exempt  []IdleExemptChannel `json:"exempt"`
	Hidden  int                 `json:"hidden"`
}

// GetIdleRule is the idle archive's rule for actor, a workspace admin
// (ErrIdleAdminOnly).
func GetIdleRule(ctx context.Context, actor *userModels.UserInfo) (*IdleRule, error) {
	if !actor.UserPostgresInfo.IsAdmin {
		return nil, ErrIdleAdminOnly
	}
	channels, err := domain.GetIdleExemptChannels(ctx, actor.UserDgraphInfo.Uid)
	if err != nil {
		return nil, failed(ErrChannelRead, err)
	}
	rule := &IdleRule{Days: settingsBusiness.ChannelIdleArchiveDays(), MinDays: settingsBusiness.MinChannelIdleArchiveDays,
		MaxDays: settingsBusiness.MaxChannelIdleArchiveDays, Exempt: []IdleExemptChannel{}}
	for _, ch := range channels {
		if !CanRead(ch) {
			rule.Hidden++
			continue
		}
		rule.Exempt = append(rule.Exempt, IdleExemptChannel{UUID: ch.Uuid, Name: ch.Name, Private: IsPrivate(ch)})
	}
	return rule, nil
}

// SetIdleDays saves the rule's days for actor, a workspace admin
// (ErrIdleAdminOnly): 0 turns it off.
func SetIdleDays(ctx context.Context, actor *userModels.UserInfo, days int) error {
	if !actor.UserPostgresInfo.IsAdmin {
		return ErrIdleAdminOnly
	}
	return settingsBusiness.SetChannelIdleArchiveDays(days)
}

// SetIdleExempt keeps the channel out of the idle archive (exempt) or puts
// it back under the rule, for actor: a workspace admin (ErrIdleAdminOnly) who
// can read it (ErrIdleNoChannel otherwise, as for a channel there isn't). The
// channel is read by its uuid as actor sees it, so the write is to a Channel
// node they may see, never to a node a client named. An archived channel is
// restored first (ErrIdleArchived).
func SetIdleExempt(ctx context.Context, actor *userModels.UserInfo, channelUUID uuid.UUID, exempt bool) error {
	if !actor.UserPostgresInfo.IsAdmin {
		return ErrIdleAdminOnly
	}
	ch, err := GetBasicDgraphChannelInfoByUUID(ctx, channelUUID, actor.UserDgraphInfo.Uid)
	if err != nil && !errors.Is(err, helpers.ErrNotFound) {
		return failed(ErrChannelRead, err)
	}
	if !CanRead(ch) {
		return ErrIdleNoChannel
	}
	if helpers.IsSoftDeleted(ch.DeletedAt) {
		return ErrIdleArchived
	}
	if err := domain.SetIdleExempt(ctx, ch.Uuid, exempt); err != nil {
		return failed(ErrWrite, err)
	}
	return nil
}
