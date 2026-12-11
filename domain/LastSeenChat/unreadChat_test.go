package domain

import (
	"strings"
	"testing"
)

// A read made ahead of an open (UnreadChat) says the unread count the open
// would (OpenChat's "before"), so the page read ahead is the page opened. The
// two statements are written out apart (see unreadChat), so a change to one
// count must be made to the other.
func TestAReadAheadCountsAsAnOpenDoes(t *testing.T) {
	words := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	if !strings.Contains(words(openChat), "WITH before AS ( "+words(unreadChat)+" ), mark AS (") {
		t.Errorf("the open counts\n%s\nand a read ahead counts\n%s", words(openChat), words(unreadChat))
	}
}
