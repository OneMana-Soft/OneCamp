package business

import (
	"errors"
	"testing"

	"github.com/livekit/protocol/livekit"
)

// The sweep settles a recording only on LiveKit's own word that it ended: a
// listing that failed, an egress LiveKit doesn't know, or one still running
// changes nothing (zoom-17's fail safe).
func TestTheSweepSettleableOnlyOnATerminalEnd(t *testing.T) {
	eg := func(id string, st livekit.EgressStatus) *livekit.EgressInfo {
		return &livekit.EgressInfo{EgressId: id, Status: st}
	}
	cases := []struct {
		name   string
		listed []*livekit.EgressInfo
		err    error
		want   bool
	}{
		{"complete", []*livekit.EgressInfo{eg("EG_a", livekit.EgressStatus_EGRESS_COMPLETE)}, nil, true},
		{"failed", []*livekit.EgressInfo{eg("EG_a", livekit.EgressStatus_EGRESS_FAILED)}, nil, true},
		{"aborted", []*livekit.EgressInfo{eg("EG_a", livekit.EgressStatus_EGRESS_ABORTED)}, nil, true},
		{"limit reached", []*livekit.EgressInfo{eg("EG_a", livekit.EgressStatus_EGRESS_LIMIT_REACHED)}, nil, true},
		{"starting", []*livekit.EgressInfo{eg("EG_a", livekit.EgressStatus_EGRESS_STARTING)}, nil, false},
		{"active", []*livekit.EgressInfo{eg("EG_a", livekit.EgressStatus_EGRESS_ACTIVE)}, nil, false},
		{"ending", []*livekit.EgressInfo{eg("EG_a", livekit.EgressStatus_EGRESS_ENDING)}, nil, false},
		{"unknown to LiveKit", nil, nil, false},
		{"another egress", []*livekit.EgressInfo{eg("EG_b", livekit.EgressStatus_EGRESS_COMPLETE)}, nil, false},
		{"a nil item", []*livekit.EgressInfo{nil}, nil, false},
		{"the listing failed", []*livekit.EgressInfo{eg("EG_a", livekit.EgressStatus_EGRESS_COMPLETE)}, errors.New("twirp error not_found"), false},
	}
	for _, c := range cases {
		info, ok := settleable("EG_a", c.listed, c.err)
		if ok != c.want || (ok && (info == nil || info.EgressId != "EG_a")) {
			t.Errorf("%s: settleable = %v, %v; want %v", c.name, info, ok, c.want)
		}
	}
}
