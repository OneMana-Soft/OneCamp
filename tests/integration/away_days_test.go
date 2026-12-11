//go:build integration
// +build integration

package integration_test

import (
	"context"
	"strings"
	"testing"
	"time"

	fcmDomain "github.com/akashc777/OneCamp/domain/UserFCMToken"
	"github.com/akashc777/OneCamp/helpers"
	prefModels "github.com/akashc777/OneCamp/models/postgres/UserNotificationPreference"
	"github.com/akashc777/OneCamp/tests/integration"
)

// Time off holds on its own days in its own zone, and not a day longer: a
// whole-day one through its last day there (its end date is the day back), a
// timed one until its end. Each case is a person of their own; the push gate
// and the row's away_until and away_back read the same rule
// (prefModels.FocusStore RunningKinds). Before the move no time off is known:
// nothing is held.
func TestTimeOffEndsOnItsDayInItsZone(t *testing.T) {
	integration.ForEachCalendarStore(t, timeOffEndsOnItsDayInItsZone)
}

func timeOffEndsOnItsDayInItsZone(t *testing.T) {
	env, dg := calendarStores(t)
	integration.SetupRedis(t)
	integration.SetupLiveKit(t)
	ctx := context.Background()
	moved := helpers.CalendarReadsFromStore()

	// A zone whose date isn't UTC's now: Kiritimati (UTC+14) is a day ahead
	// from 10:00 UTC, Etc/GMT+12 (UTC-12) a day behind until 12:00 UTC.
	far := "Pacific/Kiritimati"
	if time.Now().UTC().Hour() < 12 {
		far = "Etc/GMT+12"
	}
	farLoc, _ := time.LoadLocation(far)
	kol, _ := time.LoadLocation("Asia/Kolkata")
	day := func(loc *time.Location, d int) string {
		return time.Now().In(loc).AddDate(0, 0, d).Format("2006-01-02")
	}
	if day(farLoc, 0) == day(time.UTC, 0) {
		t.Fatalf("%s's date is UTC's", far)
	}
	whole := func(zone, from, to string) string {
		return `{"kind":"out_of_office","title":"Off","start":{"date":"` + from + `","zone":"` + zone + `"},"end":{"date":"` + to + `"}}`
	}
	timed := func(from, to time.Time) string {
		return `{"kind":"out_of_office","title":"Off","start":{"at":"` + from.UTC().Format(time.RFC3339) +
			`","zone":"Asia/Kolkata"},"end":{"at":"` + to.UTC().Format(time.RFC3339) + `"}}`
	}
	now := time.Now()
	cases := []struct {
		name, body string
		held       bool
		back       string
	}{
		// (i) its last day was yesterday there: back today, not held.
		{"Ida", whole("Asia/Kolkata", day(kol, -3), day(kol, 0)), false, ""},
		// (ii) its last day is today there: held today, back tomorrow.
		{"Ivo", whole("Asia/Kolkata", day(kol, -2), day(kol, 1)), true, day(kol, 1)},
		// (iii) timed: ended an hour ago, not held; running now, held.
		{"Ira", timed(now.Add(-3*time.Hour), now.Add(-time.Hour)), false, ""},
		{"Ian", timed(now.Add(-time.Hour), now.Add(time.Hour)), true, now.Add(time.Hour).In(kol).Format("2006-01-02")},
		// (iv) the day is the event's zone's, not UTC's.
		{"Ines", whole(far, day(farLoc, 0), day(farLoc, 1)), true, day(farLoc, 1)},
		{"Iris", whole(far, day(time.UTC, 0), day(time.UTC, 1)), false, ""},
	}
	for _, c := range cases {
		who := seedCalendarPerson(t, env.PG, dg, c.name)
		id := who.UserPostgresInfo.Id
		if moved {
			makeEvent(t, who, c.body)
		}
		want, wantBack := c.held && moved, ""
		if want {
			wantBack = c.back
		}
		h, err := prefModels.CalendarHoldOf(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if (h.AwayUntil != nil) != want || h.AwayBack != wantBack {
			t.Errorf("%s (%s): away_until %v, back %q; want held %v, back %q", c.name, c.body, h.AwayUntil, h.AwayBack, want, wantBack)
		}
		reachable, _, err := fcmDomain.ReachableNow(ctx, []string{id.String()})
		if err != nil {
			t.Fatal(err)
		}
		if held := !containsFold(reachable, id.String()); held != want {
			t.Errorf("%s (%s): push held %v, want %v", c.name, c.body, held, want)
		}
	}
}

// The push gate and the preference row read never enumerate pg_timezone_names
// (about 40 ms a query on Postgres 12), and every read of a person's events is
// an index range: their id and a bound on the time, never every event they
// ever made. Read from the plans of the real queries, with sequential scans
// off so the tiny test tables still show the index each would use.
func TestTheHoldReadsEventsByAnIndexRange(t *testing.T) {
	integration.ForEachCalendarStore(t, theHoldReadsEventsByAnIndexRange)
}

func theHoldReadsEventsByAnIndexRange(t *testing.T) {
	env, dg := calendarStores(t)
	integration.SetupRedis(t)
	integration.SetupLiveKit(t)
	who := seedCalendarPerson(t, env.PG, dg, "Pia")
	moved := helpers.CalendarReadsFromStore()
	if moved {
		// A past focus block and a past day off, copied 300 times further
		// back in the transaction below: a person with history, so the plan
		// chooses among the indexes as it would on a real workspace.
		at := time.Now().Add(-48 * time.Hour).UTC()
		makeEvent(t, who, `{"kind":"focus","title":"Deep work","start":{"at":"`+at.Format(time.RFC3339)+
			`","zone":"UTC"},"end":{"at":"`+at.Add(time.Hour).Format(time.RFC3339)+`"}}`)
		makeEvent(t, who, `{"kind":"out_of_office","title":"Off","start":{"date":"`+at.AddDate(0, 0, -3).Format("2006-01-02")+
			`","zone":"UTC"},"end":{"date":"`+at.Format("2006-01-02")+`"}}`)
	}
	plan := func(query string) string {
		t.Helper()
		tx, err := env.PG.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`SET LOCAL enable_seqscan = off`); err != nil {
			t.Fatal(err)
		}
		if moved {
			if _, err := tx.Exec(`INSERT INTO events SELECT (jsonb_populate_record(NULL::events, to_jsonb(p) || jsonb_build_object(
				'id', md5(random()::text), 'ical_uid', md5(random()::text), 'dav_name', NULL,
				'start_at', p.start_at - g * interval '3 days', 'end_at', p.end_at - g * interval '3 days',
				'start_date', p.start_date - 3 * g, 'end_date', p.end_date - 3 * g))).*
				FROM events p, generate_series(1, 300) g WHERE p.created_by = $1`, who.UserPostgresInfo.Id); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`ANALYZE events`); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := tx.Query(`EXPLAIN `+query, who.UserPostgresInfo.Id)
		if err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var l string
			if err := rows.Scan(&l); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, l)
		}
		return strings.Join(lines, "\n")
	}
	for name, q := range map[string]string{
		"push gate": `SELECT u.id FROM users u WHERE u.id = $1 AND ` + fcmDomain.NotPausedAtForTest("u.id", "NOW()"),
		"row read":  `SELECT ` + prefModels.AllColumns() + ` FROM users_notification_preferences WHERE user_id = $1`,
	} {
		p := plan(q)
		if strings.Contains(p, "pg_timezone_names") {
			t.Errorf("the %s scans pg_timezone_names:\n%s", name, p)
		}
		if strings.Contains(p, "Seq Scan on events") || strings.Contains(p, "Seq Scan on calendar_events") {
			t.Errorf("the %s reads events with no index:\n%s", name, p)
		}
		ranged := 0
		for _, l := range strings.Split(p, "\n") {
			if !strings.Contains(l, "Index Cond:") || !strings.Contains(l, "created_by") {
				continue
			}
			if !strings.Contains(l, " AND ") {
				t.Errorf("the %s reads every event its person made: %s\n%s", name, strings.TrimSpace(l), p)
			}
			ranged++
		}
		if ranged == 0 {
			t.Errorf("the %s reads no person's events by an index:\n%s", name, p)
		}
	}
}
