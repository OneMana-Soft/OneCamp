package business

// The workspace's idle-channel rule (slack-02 B2): a channel nobody has
// written in for this many days is archived by the server, softly, and can be
// restored (business/Channel idleArchive.go). Off until a workspace admin
// sets it, and on every plan.

import (
	"net/http"
	"strconv"

	"github.com/akashc777/OneCamp/helpers"
	configModel "github.com/akashc777/OneCamp/models/postgres/Config"
)

// The days a workspace admin may choose: at least a month, so one quiet
// holiday never archives a team's channels, and at most ten years.
const (
	MinChannelIdleArchiveDays = 30
	MaxChannelIdleArchiveDays = 3650
)

// ErrChannelIdleArchiveDays refuses days outside the range, or anything but
// off (0).
var ErrChannelIdleArchiveDays = &helpers.Refusal{Code: "idle_days", Status: http.StatusBadRequest,
	Msg: "Choose between " + strconv.Itoa(MinChannelIdleArchiveDays) + " and " + strconv.Itoa(MaxChannelIdleArchiveDays) + " days, or turn it off."}

// ChannelIdleArchiveDays is the workspace's rule: 0 (off, the default, and
// what anything unreadable or out of range reads as), else the days without a
// message that archive a channel.
func ChannelIdleArchiveDays() int {
	return idleDaysFrom(loadAll()[keyChannelIdleArchive])
}

// idleDaysFrom reads a stored rule: 0 for anything that isn't a day count in
// the range. Pure.
func idleDaysFrom(raw string) int {
	n, err := strconv.Atoi(raw)
	if err != nil || n < MinChannelIdleArchiveDays || n > MaxChannelIdleArchiveDays {
		return 0
	}
	return n
}

// SetChannelIdleArchiveDays saves the rule: 0 turns it off, else days in the
// range (ErrChannelIdleArchiveDays).
func SetChannelIdleArchiveDays(days int) error {
	if days != 0 && idleDaysFrom(strconv.Itoa(days)) == 0 {
		return ErrChannelIdleArchiveDays
	}
	if err := configModel.UpsertConfig(keyChannelIdleArchive, strconv.Itoa(days)); err != nil {
		return err
	}
	invalidate()
	return nil
}
