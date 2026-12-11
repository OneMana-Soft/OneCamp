package business

import (
	"context"
	"fmt"

	domain "github.com/akashc777/OneCamp/domain/Channel"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// channelNameKey keeps a channel name unique over live and archived channels:
// an archived channel keeps its name (Slack, product call 24 Nov), so the
// name comes back with it on a restore. Only HardDeleteChannel frees one.
const channelNameKey = "channels_ch_name_key"

// NameHolder is who holds a channel name: no one, a live channel or an
// archived one (with its id, for a Restore), in one read.
func NameHolder(ctx context.Context, name string) (domain.ChannelName, error) {
	return domain.NameHolder(ctx, name)
}

// NameTaken is the answer to a channel name someone has, or nil when it is
// free: an archived channel's says so and what to do, a live one's says
// liveWords (create's and rename's words when empty). Every place that names
// a channel (create, rename, a group made a private channel) answers with it.
func NameTaken(ctx context.Context, name, liveWords string) error {
	held, err := domain.NameHolder(ctx, name)
	if err != nil {
		return err
	}
	if !held.Taken {
		return nil
	}
	return channelNameTaken(name, held.Archived, liveWords, nil)
}

// nameTakenOn is NameTaken for a write Postgres refused as a duplicate
// channel name (the name was free when checked, or wasn't checked); any other
// error is returned as it is.
func nameTakenOn(ctx context.Context, err error, name string) error {
	if !helpers.IsUniqueViolationOn(err, channelNameKey) {
		return err
	}
	// Which channel holds it decides the words; one that can't be read
	// just now gets the live words, which are still true.
	held, herr := domain.NameHolder(ctx, name)
	return channelNameTaken(name, herr == nil && held.Archived, "", err)
}

func channelNameTaken(name string, archived bool, liveWords string, cause error) error {
	switch {
	case archived:
		return helpers.NameTaken(name, fmt.Sprintf("#%s belongs to an archived channel. Restore it or choose another name.", name), cause)
	case liveWords != "":
		return helpers.NameTaken(name, liveWords, cause)
	default:
		return helpers.NameTaken(name, fmt.Sprintf(`A channel named "%s" already exists.`, name), cause)
	}
}

// MayRestore is whether someone may restore an archived channel: its admins
// and the workspace's (POST /ch/restore, and the Restore a taken name offers).
func MayRestore(ch *dgraphStruct.DgraphChannel, workspaceAdmin bool) bool {
	return ch != nil && (ch.IsAdmin != 0 || workspaceAdmin)
}
