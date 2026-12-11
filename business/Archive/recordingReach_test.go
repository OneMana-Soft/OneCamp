package business_test

// Settings > Archive restores a recording, and lists it, only for a workspace
// admin its own restore would let bring it back (CODE-REVIEWER-888 N1): one in
// its channel or conversation, or one who may change the event its call was
// for. Anyone else is answered as for a key that names nothing, in the same
// words, and a batch holding one restores nothing. Through the archive's own
// handlers, as the router chains them, over an archive held in memory
// (export_test.go); tests/integration/archive_recording_rights_test.go walks
// it over the real graph.

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	archive "github.com/akashc777/OneCamp/business/Archive"
	"github.com/akashc777/OneCamp/helpers"
)

const (
	mineKey    = "EG_mineAAAA0001" // in the admin's channel or conversation
	awayKey    = "EG_awayAAAA0002" // in a direct conversation the admin isn't in
	evMayKey   = "EG_evokAAAA0003" // of an event's call the admin may change
	evNotKey   = "EG_evnoAAAA0004" // of an event's call the admin may only read
	nothingKey = "EG_noneAAAA0005" // names nothing
)

func archiveWithAway(t *testing.T) *archive.FakeArchive {
	t.Helper()
	f := archive.UseFakeArchive(t)
	at := time.Now().Add(-time.Hour)
	f.Archive("recordings", mineKey, at)
	f.ArchiveAway(awayKey, "", false, at)
	f.ArchiveAway(evMayKey, "6a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", true, at)
	f.ArchiveAway(evNotKey, "7b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e", false, at)
	return f
}

func TestAnAdminRestoresOnlyTheRecordingsTheirOwnRestoreWouldLetThem(t *testing.T) {
	f := archiveWithAway(t)
	h := archiveRoutes(person(true))

	var ids []string
	for _, it := range listOf(t, h, "recordings") {
		ids = append(ids, it.ID)
	}
	slices.Sort(ids)
	if want := []string{evMayKey, mineKey}; !reflect.DeepEqual(ids, want) {
		t.Errorf("the admin's archive lists %v, want only %v", ids, want)
	}
	if n := f.EventAsks(); n != 1 {
		t.Errorf("the list asked the calendar's rule %d times for its two events, want once", n)
	}

	code, nothing := restoreOf(t, h, "recordings", []string{nothingKey})
	if code != http.StatusNotFound || nothing["code"] != "not_in_archive" {
		t.Fatalf("a key naming nothing answered %d %v, want 404 not_in_archive", code, nothing)
	}
	for _, k := range []string{awayKey, evNotKey} {
		code, body := restoreOf(t, h, "recordings", []string{k})
		if code != http.StatusNotFound || body["code"] != "not_in_archive" ||
			strings.ReplaceAll(body["msg"].(string), k, nothingKey) != nothing["msg"] {
			t.Errorf("the restore of %s answered %d %v; want the answer for a key naming nothing, %v", k, code, body, nothing)
		}
	}
	if code, body := restoreOf(t, h, "recordings", []string{mineKey, awayKey}); code != http.StatusNotFound {
		t.Errorf("a batch holding a recording out of reach answered %d %v, want 404", code, body)
	}
	if w := f.Writes("recordings"); len(w) != 0 {
		t.Fatalf("a refused restore wrote %v", w)
	}
	// The calendar's rule is asked once a list or a restore, for all of
	// their events together, never once an event.
	asked := f.EventAsks()
	if code, _ := restoreOf(t, h, "recordings", []string{evMayKey, evNotKey}); code != http.StatusNotFound || f.EventAsks() != asked+1 {
		t.Errorf("a restore of two events' recordings answered %d and asked the calendar %d times, want 404 and once", code, f.EventAsks()-asked)
	}

	if code, body := restoreOf(t, h, "recordings", []string{mineKey, evMayKey}); code != http.StatusOK {
		t.Fatalf("the admin's restore of what they may bring back answered %d %v", code, body)
	}
	for k, want := range map[string]bool{mineKey: true, evMayKey: true, awayKey: false, evNotKey: false} {
		if f.IsLive("recordings", k) != want {
			t.Errorf("%s live = %v after the restores, want %v", k, !want, want)
		}
	}
}

// The archive's recordings are a workspace admin's, signed in: a member, or an
// admin through an API token (only a member there), reaches none, even one in
// their own conversation.
func TestOnlyASignedInAdminReachesTheArchivesRecordings(t *testing.T) {
	f := archiveWithAway(t)
	member, admin := *person(false), *person(true)
	for name, ctx := range map[string]context.Context{
		"a member": context.WithValue(context.Background(), helpers.UserInfoContextKey, member),
		"an admin's token": context.WithValue(context.WithValue(context.Background(), helpers.UserInfoContextKey, admin),
			helpers.ApiTokenIDContextKey, "c0ffee00-0000-4000-8000-000000000001"),
		"no one": context.Background(),
	} {
		if n, err := archive.RestoreItems(ctx, "recordings", []string{mineKey}); n != 0 || !errors.Is(err, archive.ErrNotInArchive) {
			t.Errorf("%s restored %d (%v), want nothing, not in the archive", name, n, err)
		}
		if items, total, err := archive.GetRecentlyArchivedItems(ctx, "recordings", 50, 0); err != nil || len(items) != 0 || total != 0 {
			t.Errorf("%s listed %d of %d (%v), want none", name, len(items), total, err)
		}
	}
	if w := f.Writes("recordings"); len(w) != 0 {
		t.Errorf("a refused restore wrote %v", w)
	}
}

// A calendar read that fails refuses (CODE-REVIEWER-898 item 1): while the
// calendar's rule can't be read, no recording filed under an event is
// restored or listed, whether the admin may change its event or not (the rule
// fails closed, never open), and nothing is written. A recording of the
// admin's own channel or conversation asks the calendar nothing, so it still
// comes back.
func TestWhileTheCalendarCantBeReadNoEventsRecordingComesBack(t *testing.T) {
	f := archiveWithAway(t)
	failed := errors.New("the calendar's page could not be read")
	f.FailEventRule(failed)
	ctx := context.WithValue(context.Background(), helpers.UserInfoContextKey, *person(true))

	for _, k := range []string{evMayKey, evNotKey} {
		if n, err := archive.RestoreItems(ctx, "recordings", []string{k}); n != 0 || !errors.Is(err, failed) {
			t.Errorf("while the calendar's rule failed, the restore of %s answered %d (%v), want nothing and the read's error", k, n, err)
		}
	}
	if w := f.Writes("recordings"); len(w) != 0 {
		t.Fatalf("while the calendar's rule failed, the restore wrote %v", w)
	}
	items, total, err := archive.GetRecentlyArchivedItems(ctx, "recordings", 50, 0)
	if !errors.Is(err, failed) {
		t.Errorf("while the calendar's rule failed, the list answered %d of %d (%v), want the read's error", len(items), total, err)
	}
	for _, it := range items {
		if it.Id == evMayKey || it.Id == evNotKey {
			t.Errorf("while the calendar's rule failed, the list held the event's recording %s", it.Id)
		}
	}

	if n, err := archive.RestoreItems(ctx, "recordings", []string{mineKey}); n != 1 || err != nil {
		t.Fatalf("while the calendar's rule failed, the restore of the admin's own recording answered %d (%v), want it back", n, err)
	}
	if w := f.Writes("recordings"); !reflect.DeepEqual(w, []string{mineKey}) || !f.IsLive("recordings", mineKey) {
		t.Errorf("the restore of the admin's own recording wrote %v (live %v), want only %s back", w, f.IsLive("recordings", mineKey), mineKey)
	}
	for _, k := range []string{evMayKey, evNotKey} {
		if f.IsLive("recordings", k) {
			t.Errorf("%s is live after the restores while the calendar's rule failed", k)
		}
	}
}
