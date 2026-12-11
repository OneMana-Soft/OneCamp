package entityLinkDomain

import (
	"testing"

	workGraph "github.com/akashc777/OneCamp/domain/WorkGraph"
)

// TestEveryEventLinkIsAnEdgeTheWorkGraphKeeps: each kind an event links
// (eventRefKinds) is an edge out of a meeting in the work graph's allow-list,
// and one its projector keeps (Kept). One left out would be no edge the graph
// walks, and one not Kept would be stripped by every re-projection, or lost
// with its node when the projection drops it (store audit D3).
func TestEveryEventLinkIsAnEdgeTheWorkGraphKeeps(t *testing.T) {
	for _, k := range eventRefKinds {
		pred := edgePredicate(k)
		e, ok := workGraph.EdgeFrom(workGraph.KindEvent, pred)
		if !ok {
			t.Errorf("an event's %s link (%s) is no edge out of a meeting in the work graph", k, pred)
			continue
		}
		if !e.Kept {
			t.Errorf("an event's %s link (%s) is an edge the meeting's projection doesn't keep", k, pred)
		}
	}
}
