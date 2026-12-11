package notification

import (
	"testing"
	"time"

	weekHours "github.com/akashc777/OneCamp/business/WeekHours"
	emailQueueModels "github.com/akashc777/OneCamp/models/postgres/NotificationEmailQueue"
	prefModels "github.com/akashc777/OneCamp/models/postgres/UserNotificationPreference"
)

// TestQuietHoursDelay covers the four meaningful cases of the daily window
// (QuietHoursUntil with no schedule), unchanged since it was quietHoursDelay:
//   - prefs disabled (returns now)
//   - same-day window (08:00–17:00)
//   - overnight window (22:00–07:00) when "now" is in the night portion
//   - overnight window (22:00–07:00) when "now" is in the morning portion
func TestQuietHoursDelay(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	tz := "UTC"

	makePref := func(enabled bool, start, end string) *prefModels.UserNotificationPreference {
		s, e, t := start, end, tz
		return &prefModels.UserNotificationPreference{
			QuietHoursEnabled: enabled,
			QuietHoursStart:   &s,
			QuietHoursEnd:     &e,
			QuietHoursTZ:      &t,
		}
	}

	t.Run("disabled returns now", func(t *testing.T) {
		now := time.Date(2026, 5, 23, 10, 0, 0, 0, loc)
		got, deferred := (&prefModels.UserNotificationPreference{}).QuietHoursUntil(now)
		if deferred {
			t.Fatalf("expected !deferred when disabled")
		}
		if !got.Equal(now) {
			t.Fatalf("expected return = now")
		}
	})

	t.Run("same-day window inside", func(t *testing.T) {
		// 10:00 with window 08:00-17:00 → defer to 17:00.
		pref := makePref(true, "08:00", "17:00")
		now := time.Date(2026, 5, 23, 10, 0, 0, 0, loc)
		got, deferred := pref.QuietHoursUntil(now)
		if !deferred {
			t.Fatalf("expected deferred inside window")
		}
		expected := time.Date(2026, 5, 23, 17, 0, 0, 0, loc)
		if !got.Equal(expected) {
			t.Fatalf("expected %v got %v", expected, got)
		}
	})

	t.Run("same-day window outside", func(t *testing.T) {
		pref := makePref(true, "08:00", "17:00")
		now := time.Date(2026, 5, 23, 20, 0, 0, 0, loc)
		got, deferred := pref.QuietHoursUntil(now)
		if deferred {
			t.Fatalf("expected !deferred outside window")
		}
		if !got.Equal(now) {
			t.Fatalf("expected return = now")
		}
	})

	t.Run("overnight window — night side", func(t *testing.T) {
		// 23:00 with 22:00-07:00 → defer to 07:00 next day.
		pref := makePref(true, "22:00", "07:00")
		now := time.Date(2026, 5, 23, 23, 0, 0, 0, loc)
		got, deferred := pref.QuietHoursUntil(now)
		if !deferred {
			t.Fatalf("expected deferred")
		}
		expected := time.Date(2026, 5, 24, 7, 0, 0, 0, loc)
		if !got.Equal(expected) {
			t.Fatalf("expected %v got %v", expected, got)
		}
	})

	t.Run("overnight window — morning side", func(t *testing.T) {
		// 03:00 with 22:00-07:00 → defer to 07:00 same day.
		pref := makePref(true, "22:00", "07:00")
		now := time.Date(2026, 5, 23, 3, 0, 0, 0, loc)
		got, deferred := pref.QuietHoursUntil(now)
		if !deferred {
			t.Fatalf("expected deferred")
		}
		expected := time.Date(2026, 5, 23, 7, 0, 0, 0, loc)
		if !got.Equal(expected) {
			t.Fatalf("expected %v got %v", expected, got)
		}
	})

	t.Run("overnight window — outside", func(t *testing.T) {
		pref := makePref(true, "22:00", "07:00")
		now := time.Date(2026, 5, 23, 12, 0, 0, 0, loc)
		got, deferred := pref.QuietHoursUntil(now)
		if deferred {
			t.Fatalf("expected !deferred")
		}
		if !got.Equal(now) {
			t.Fatalf("expected return = now")
		}
	})

	t.Run("invalid HHMM falls back to now", func(t *testing.T) {
		pref := makePref(true, "bad", "07:00")
		now := time.Date(2026, 5, 23, 23, 0, 0, 0, loc)
		got, deferred := pref.QuietHoursUntil(now)
		if deferred {
			t.Fatalf("expected !deferred for invalid input")
		}
		if !got.Equal(now) {
			t.Fatalf("expected return = now")
		}
	})
}

// TestRecipientsFromStrings covers the dedup/parse contract used by every
// wiring helper.
func TestRecipientsFromStrings(t *testing.T) {
	good := "11111111-1111-1111-1111-111111111111"
	got := recipientsFromStrings([]string{good, good, "", "not-a-uuid"})
	if len(got) != 1 {
		t.Fatalf("expected exactly 1 recipient, got %d", len(got))
	}
	if got[0].UserUUID.String() != good {
		t.Fatalf("expected %s, got %s", good, got[0].UserUUID.String())
	}
}

// TestDeliveryTime: a pause holds email until it ends, and quiet hours are
// then read at that moment, not at the time the email was raised.
func TestDeliveryTime(t *testing.T) {
	now := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return time.Date(2026, 10, 5, h, m, 0, 0, time.UTC) }
	ptr := func(v time.Time) *time.Time { return &v }
	str := func(s string) *string { return &s }
	cases := []struct {
		name     string
		pref     prefModels.UserNotificationPreference
		want     time.Time
		deferred bool
	}{
		{"nothing set", prefModels.UserNotificationPreference{}, now, false},
		{"pause ended", prefModels.UserNotificationPreference{NotificationsPausedUntil: ptr(at(9, 0))}, now, false},
		{"paused", prefModels.UserNotificationPreference{NotificationsPausedUntil: ptr(at(11, 30))}, at(11, 30), true},
		{"pause ends inside quiet hours", prefModels.UserNotificationPreference{
			NotificationsPausedUntil: ptr(at(12, 30)),
			QuietHoursEnabled:        true, QuietHoursStart: str("12:00"), QuietHoursEnd: str("13:00"),
		}, at(13, 0), true},
		{"empty quiet window", prefModels.UserNotificationPreference{
			QuietHoursEnabled: true, QuietHoursStart: str("09:00"), QuietHoursEnd: str("09:00"),
		}, now, false},
	}
	for _, c := range cases {
		got, deferred := deliveryTime(now, &c.pref)
		if !got.Equal(c.want) || deferred != c.deferred {
			t.Errorf("%s: got %v %v, want %v %v", c.name, got, deferred, c.want, c.deferred)
		}
	}
}

// An email raised during a pause that ends outside the person's schedule
// waits on for the schedule's next range, as it waits past the daily window.
func TestDeliveryTimeKeepsTheSchedule(t *testing.T) {
	friday := time.Date(2026, 11, 6, 16, 0, 0, 0, time.UTC)
	pausedUntil := time.Date(2026, 11, 6, 18, 0, 0, 0, time.UTC)
	p := &prefModels.UserNotificationPreference{
		NotificationsPausedUntil: &pausedUntil,
		Schedule:                 &prefModels.Schedule{TZ: "UTC", Week: map[string][]weekHours.Span{"1": {{Start: "09:00", End: "17:00"}}, "5": {{Start: "09:00", End: "17:00"}}}},
	}
	if got, deferred := deliveryTime(friday, p); !deferred || !got.Equal(time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("got %v %v, want Monday at nine", got, deferred)
	}
	p.NotificationsPausedUntil = nil
	if got, deferred := deliveryTime(friday, p); deferred || !got.Equal(friday) {
		t.Errorf("inside the schedule: got %v %v, want now", got, deferred)
	}
}

// A focus-time event set far in the future can't stall an email: the
// schedule's next range after it is found at once. Its end is the person's
// own (nothing caps it), and on 31 December 2040 Go's ZoneBounds gave the
// year's end as the instant itself, where NextOpen never moved again. Past
// 2037 every zone file leaves the years to the rule, so on any host's data.
func TestDeliveryTimeAfterAFarFocusEnd(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	focusUntil := time.Date(2040, 12, 30, 18, 0, 0, 0, time.UTC) // Sunday, 20:00 in Kyiv
	weekdays := []weekHours.Span{{Start: "09:00", End: "17:00"}}
	p := &prefModels.UserNotificationPreference{
		FocusUntil: &focusUntil,
		Schedule:   &prefModels.Schedule{TZ: "Europe/Kyiv", Week: map[string][]weekHours.Span{"1": weekdays, "2": weekdays, "3": weekdays, "4": weekdays, "5": weekdays}},
	}
	type answer struct {
		at       time.Time
		deferred bool
	}
	done := make(chan answer, 1)
	go func() {
		at, deferred := deliveryTime(now, p)
		done <- answer{at, deferred}
	}()
	select {
	case a := <-done:
		// Monday 31 December 2040, nine in Kyiv (UTC+2).
		if want := time.Date(2040, 12, 31, 7, 0, 0, 0, time.UTC); !a.deferred || !a.at.Equal(want) {
			t.Errorf("got %v %v, want %v", a.at, a.deferred, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deliveryTime hasn't answered in 5 s")
	}
}

// At the claim the worker asks again of the person (stillWanted): removed
// since, email off or the kind's switch off (the same switch the enqueue
// asked, eventEnabledForPref) closes the row, saying why; no settings row is
// the defaults, every switch on; a kind with no switch goes while email is on.
func TestTheClaimAsksAgainOfThePerson(t *testing.T) {
	on := func() *prefModels.UserNotificationPreference {
		return &prefModels.UserNotificationPreference{EmailEnabled: true, EmailMentions: true, EmailDMs: true, EmailTaskAssigned: true,
			EmailTaskStatus: true, EmailComments: true, EmailCalls: true, EmailCalendarInvites: true, EmailCalendarChanges: true,
			EmailCalendarAnswers: true, EmailCalendarRecaps: true, EmailChannelInvites: true}
	}
	off := func(change func(*prefModels.UserNotificationPreference)) *prefModels.UserNotificationPreference {
		p := on()
		change(p)
		return p
	}
	allOff := &prefModels.UserNotificationPreference{EmailEnabled: true}
	for _, c := range []struct {
		name string
		kind EventType
		to   emailQueueModels.Recipient
		want string
	}{
		{"every switch on", EventChatDM, emailQueueModels.Recipient{Prefs: on()}, ""},
		{"no settings row: the defaults", EventChatDM, emailQueueModels.Recipient{}, ""},
		{"removed", EventChatDM, emailQueueModels.Recipient{Removed: true, Prefs: on()}, whyRemoved},
		{"removed, with no settings row", EventTaskAssigned, emailQueueModels.Recipient{Removed: true}, whyRemoved},
		{"email off", EventTaskAssigned, emailQueueModels.Recipient{Prefs: off(func(p *prefModels.UserNotificationPreference) { p.EmailEnabled = false })}, whyEmailOff},
		{"DMs off", EventChatDM, emailQueueModels.Recipient{Prefs: off(func(p *prefModels.UserNotificationPreference) { p.EmailDMs = false })}, whyKindOff},
		{"DMs off, a mention", EventChannelMention, emailQueueModels.Recipient{Prefs: off(func(p *prefModels.UserNotificationPreference) { p.EmailDMs = false })}, ""},
		{"comments off, a proposal", EventDocProposal, emailQueueModels.Recipient{Prefs: off(func(p *prefModels.UserNotificationPreference) { p.EmailComments = false })}, whyKindOff},
		{"tasks off, an SLA alert", EventTaskSLA, emailQueueModels.Recipient{Prefs: off(func(p *prefModels.UserNotificationPreference) { p.EmailTaskAssigned = false })}, whyKindOff},
		{"every switch off, a kind with none", EventCalendarReminder, emailQueueModels.Recipient{Prefs: allOff}, ""},
		{"email off, a reminder they asked for", EventCalendarReminder, emailQueueModels.Recipient{Requested: true, Prefs: off(func(p *prefModels.UserNotificationPreference) { p.EmailEnabled = false })}, ""},
		{"tasks off, an email they asked for", EventTaskAssigned, emailQueueModels.Recipient{Requested: true, Prefs: off(func(p *prefModels.UserNotificationPreference) { p.EmailTaskAssigned = false })}, ""},
		{"removed, a reminder they asked for", EventCalendarReminder, emailQueueModels.Recipient{Removed: true, Requested: true, Prefs: on()}, whyRemoved},
		{"settings unreadable", EventChatDM, emailQueueModels.Recipient{Unreadable: true}, whyUnreadable},
		{"settings unreadable, a reminder they asked for", EventCalendarReminder, emailQueueModels.Recipient{Unreadable: true, Requested: true}, whyUnreadable},
		{"removed, settings unreadable", EventChatDM, emailQueueModels.Recipient{Removed: true, Unreadable: true}, whyRemoved},
	} {
		// A retry (attempts > 0) is asked the same as the first try.
		for _, tries := range []int{0, 2} {
			got := stillWanted(&emailQueueModels.QueueItem{EventType: string(c.kind), Attempts: tries, To: c.to})
			if want := map[bool]string{true: "", false: "suppressed: " + c.want}[c.want == ""]; got != want {
				t.Errorf("%s, after %d tries: the claim says %q, want %q", c.name, tries, got, want)
			}
		}
	}
}
