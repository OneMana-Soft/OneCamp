package dgraphquery

import "testing"

func TestUIDOrNoneGivesAReadAsNobodyAUid(t *testing.T) {
	if got := UIDOrNone("0x1234"); got != "0x1234" {
		t.Fatalf("a viewer's uid: got %q, want it passed through", got)
	}
	if got := UIDOrNone(""); got != "0x1" {
		t.Fatalf("a read as nobody: got %q, want the placeholder 0x1", got)
	}
	if got := UIDOrNone("   "); got != "0x1" {
		t.Fatalf("a blank viewer: got %q, want the placeholder 0x1", got)
	}
}
