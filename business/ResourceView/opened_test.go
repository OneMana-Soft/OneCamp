package business

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fakeReads stands in for domain/Activity ReadNotices; answers what it was
// asked, and fails with fail.
func fakeReads(t *testing.T, fail error) *[]string {
	t.Helper()
	prev := readNotices
	t.Cleanup(func() { readNotices = prev })
	asked := &[]string{}
	readNotices = func(_ context.Context, user uuid.UUID, kind, id string, at time.Time) (int64, error) {
		*asked = append(*asked, kind+":"+id+":"+user.String()+":"+at.UTC().Format(time.RFC3339))
		return 1, fail
	}
	return asked
}

// Notifications M6: opening a doc reads its person's own notices about it,
// however they came to it, and whether or not their views are recorded (the
// read is theirs alone, shown to nobody). A read that fails is logged, and
// the view is still recorded.
func TestOpeningReadsTheMembersOwnNoticesRecordedOrNot(t *testing.T) {
	ctx := context.Background()
	user := uuid.NewString()
	for _, records := range []bool{true, false} {
		viewed, _ := fakeViews(t, records)
		asked := fakeReads(t, nil)
		if err := Opened(ctx, ResourceDoc, "D1", user); err != nil {
			t.Fatal(err)
		}
		if want := []string{"doc:d1:" + user + ":2026-10-20T09:30:00Z"}; !slices.Equal(*asked, want) {
			t.Errorf("views recorded %v: the notices read %v, want %v", records, *asked, want)
		}
		if want := map[bool]int{true: 1, false: 0}[records]; len(*viewed) != want {
			t.Errorf("views recorded %v: %d views recorded, want %d", records, len(*viewed), want)
		}
	}

	viewed, _ := fakeViews(t, true)
	asked := fakeReads(t, errors.New("Postgres is down"))
	if err := Opened(ctx, ResourceBoard, "b1", user); err != nil || len(*asked) != 1 || len(*viewed) != 1 {
		t.Errorf("with the read failing: %v, %d reads, %d views; want the view recorded all the same", err, len(*asked), len(*viewed))
	}

	asked = fakeReads(t, nil)
	if err := Opened(ctx, ResourceDoc, "d1", "not a member"); err != nil || len(*asked) != 0 {
		t.Errorf("for no member: %v, reads %v; want none", err, *asked)
	}
}

// V-1401: an open that read a notice moves the Inbox's badge, so the member's
// own other tabs and devices are told (read.moved, kind inbox, theirs alone)
// and read it again; one that read nothing, or whose read failed, or no
// member's, tells nobody. Recorded views or not, as the read is.
func TestAnOpenThatReadANoticeTellsTheMembersOtherTabs(t *testing.T) {
	ctx := context.Background()
	user := uuid.NewString()
	var told []string
	prevTell, prevRead := tellInboxMoved, readNotices
	t.Cleanup(func() { tellInboxMoved, readNotices = prevTell, prevRead })
	tellInboxMoved = func(person, seen string, unread int) {
		told = append(told, person+"|"+seen+"|"+strconv.Itoa(unread))
	}
	read := func(n int64, fail error) {
		readNotices = func(context.Context, uuid.UUID, string, string, time.Time) (int64, error) { return n, fail }
	}
	for _, records := range []bool{true, false} {
		fakeViews(t, records)
		read(2, nil)
		told = nil
		if err := Opened(ctx, ResourceDoc, "D1", strings.ToUpper(user)); err != nil || !slices.Equal(told, []string{user + "||0"}) {
			t.Errorf("views recorded %v: an open that read 2 notices: %v, told %v; want %s's own topic, once", records, err, told, user)
		}
	}
	fakeViews(t, true)
	for name, c := range map[string]struct {
		n    int64
		fail error
		user string
	}{
		"read nothing": {0, nil, user},
		"read failing": {1, errors.New("Postgres is down"), user},
		"no member":    {1, nil, "not a member"},
	} {
		read(c.n, c.fail)
		told = nil
		if err := Opened(ctx, ResourceBoard, "b1", c.user); err != nil || len(told) != 0 {
			t.Errorf("%s: %v, told %v; want nobody", name, err, told)
		}
	}
}
