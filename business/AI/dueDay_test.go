package business

import (
	"context"
	"encoding/binary"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	memoryModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceMemory"
)

// A stated day is that day where its person is (V-1544, V-1545, bughunt-1
// C6, 25 Nov 2026).

func zoneOf(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// A task the AI reads as due on 24 Nov is still due on 24 Nov for a person
// in Singapore (UTC+8): it was kept as 17:00 UTC, already the 25th there.
// With their zone known it is their midnight; without, noon UTC.
func TestAIDueDayStaysItsDay(t *testing.T) {
	zones := []string{"Asia/Singapore", "Asia/Kolkata", "America/Los_Angeles", "Pacific/Auckland"}
	for _, reader := range append([]string{""}, zones...) {
		out := normalizeDueDate(WithReaderZone(context.Background(), reader), "2026-11-24")
		ts, err := time.Parse(time.RFC3339, out)
		if err != nil {
			t.Fatalf("stored %q: %v", out, err)
		}
		for _, z := range zones {
			if reader != "" && z != reader {
				continue
			}
			if reader == "" && z == "Pacific/Auckland" {
				continue // UTC+13, the fallback's stated limit: TestAZonelessDueDayIsTheNextDayFromUTCPlus12
			}
			if d := ts.In(zoneOf(t, z)).Day(); d != 24 {
				t.Errorf("a task due 24 Nov (reader %q) reads as day %d in %s (stored %s)", reader, d, z, out)
			}
		}
	}
}

// The no-zone fallback's limit, pinned. A stated day whose reader's zone
// isn't known (and every day on the meeting action-item path) is kept at noon
// UTC, which is that day from UTC−12 to UTC+11 and already the next day from
// UTC+12 east: a task due 24 Nov reads as 25 Nov in Fiji, Auckland (UTC+13
// in November) and Kiritimati. With the reader's zone known it is their day.
func TestAZonelessDueDayIsTheNextDayFromUTCPlus12(t *testing.T) {
	out := normalizeDueDate(context.Background(), "2026-11-24")
	ts, err := time.Parse(time.RFC3339, out)
	if err != nil {
		t.Fatalf("stored %q: %v", out, err)
	}
	for z, want := range map[string]int{
		"Etc/GMT+12":          24, // UTC−12
		"Pacific/Pago_Pago":   24, // UTC−11
		"America/Los_Angeles": 24,
		"Asia/Kolkata":        24,
		"Pacific/Noumea":      24, // UTC+11
		"Etc/GMT-12":          25, // UTC+12
		"Pacific/Fiji":        25, // UTC+12
		"Pacific/Auckland":    25, // UTC+13 in November
		"Pacific/Kiritimati":  25, // UTC+14
	} {
		if d := ts.In(zoneOf(t, z)).Day(); d != want {
			t.Errorf("a zoneless task due 24 Nov (stored %s) reads as day %d in %s; want %d", out, d, z, want)
		}
	}
	known := normalizeDueDate(WithReaderZone(context.Background(), "Pacific/Auckland"), "2026-11-24")
	at, err := time.Parse(time.RFC3339, known)
	if err != nil {
		t.Fatalf("stored %q: %v", known, err)
	}
	if d := at.In(zoneOf(t, "Pacific/Auckland")).Day(); d != 24 {
		t.Errorf("a task due 24 Nov for a reader in Auckland (stored %s) reads as day %d there; want 24", known, d)
	}
}

// A commitment due 24 Nov whose owner is in Los Angeles isn't overdue at
// 17:00 there on the 24th, though the server, in India, is on the 25th.
func TestCommitmentOverdueInItsOwnersZone(t *testing.T) {
	server := time.Local
	time.Local = zoneOf(t, "Asia/Kolkata")
	defer func() { time.Local = server }()
	la := zoneOf(t, "America/Los_Angeles")
	due, _ := memoryDueAt("2026-11-24")
	old, _ := time.Parse("2006-01-02", "2026-11-24") // kept before 25 Nov 2026: midnight UTC
	for _, at := range []time.Time{due, old} {
		it := &memoryModels.MemoryItem{Kind: memoryModels.KindCommitment, Status: memoryModels.StatusOpen, DueAt: &at}
		for _, c := range []struct {
			now  time.Time
			want int
		}{
			{time.Date(2026, 11, 24, 0, 30, 0, 0, la), 0},
			{time.Date(2026, 11, 24, 17, 0, 0, 0, la), 0},
			{time.Date(2026, 11, 25, 0, 30, 0, 0, la), 1},
			{time.Date(2026, 11, 23, 23, 30, 0, 0, la), -1},
		} {
			if days, _ := commitmentOverdueDays(it, c.now.In(time.Local), la); days != c.want {
				t.Errorf("due 24 Nov (kept %s), at %s in Los Angeles: %d days overdue, want %d", at.UTC().Format(time.RFC3339), c.now.Format("Jan 2 15:04"), days, c.want)
			}
		}
	}
}

// A day picked for a commitment comes back as that day whatever zone the
// server reads the stored time in: west of UTC, midnight UTC was the day before.
func TestMemoryDueDaySurvivesTheRoundTrip(t *testing.T) {
	stored, ok := memoryDueAt("2026-11-24")
	if !ok {
		t.Fatal("a picked day was refused")
	}
	if _, ok := memoryDueAt("2026-02-31"); ok {
		t.Error("31 Feb was kept as a day")
	}
	for _, z := range []string{"UTC", "Asia/Kolkata", "America/Los_Angeles", "Pacific/Auckland"} {
		read := stored.In(zoneOf(t, z))
		v := toMemoryView(&memoryModels.MemoryItem{Kind: memoryModels.KindCommitment, Status: memoryModels.StatusOpen, DueAt: &read}, time.UTC)
		if v.DueAt != "2026-11-24" {
			t.Errorf("a server in %s sends a day picked as 24 Nov as %q", z, v.DueAt)
		}
	}
}

// Where a clock change skips midnight west of UTC (America/Santiago on 6 Sep
// 2026) a commitment due that day is due that day there, not overdue at noon
// (CR-643 F4): the day's start is its first time that exists, 01:00, never
// 23:00 the day before.
func TestACommitmentDueOnADayWithNoMidnightIsDueThatDay(t *testing.T) {
	santiago := zoneOf(t, "America/Santiago")
	due, _ := memoryDueAt("2026-09-06")
	it := &memoryModels.MemoryItem{Kind: memoryModels.KindCommitment, Status: memoryModels.StatusOpen, DueAt: &due}
	if days, _ := commitmentOverdueDays(it, time.Date(2026, 9, 6, 12, 0, 0, 0, santiago), santiago); days != 0 {
		t.Errorf("owner in America/Santiago, due 2026-09-06, at noon that day: %d days overdue, want 0", days)
	}
	if commitmentNeedsMeNow(it, time.Date(2026, 9, 6, 12, 0, 0, 0, santiago), santiago) {
		t.Error("owner in America/Santiago: nudged \"Overdue commitment\" at noon on 2026-09-06, the day it is due")
	}
}

// scanned is at as the store hands it back: encoded as Postgres sends a
// binary timestamptz and decoded by pgx's own codec, which reads it in the
// server's own zone (time.Local; no ScanLocation is set).
func scanned(t *testing.T, at time.Time) time.Time {
	t.Helper()
	us := at.Sub(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)).Microseconds()
	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, uint64(us))
	var out time.Time
	if err := pgtype.NewMap().Scan(pgtype.TimestamptzOID, pgtype.BinaryFormatCode, buf, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// A kept due reads as its day in every text that names it, whatever zone the
// server runs in (CR-643 F5): a new row (noon UTC) on a server in New Zealand,
// where it is already the next day, and an old one (midnight UTC) on a server
// in Los Angeles, where it is still the day before.
func TestAKeptDueReadsAsItsDayOnAnyServer(t *testing.T) {
	server := time.Local
	defer func() { time.Local = server }()
	kept, _ := memoryDueAt("2026-11-24")
	old := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC) // kept before 25 Nov 2026
	for _, c := range []struct {
		server, row string
		at          time.Time
	}{
		{"Pacific/Auckland", "a new row (noon UTC)", kept},
		{"America/Los_Angeles", "an old row (midnight UTC)", old},
	} {
		time.Local = zoneOf(t, c.server)
		got := scanned(t, c.at)
		it := &memoryModels.MemoryItem{Kind: memoryModels.KindCommitment, Status: memoryModels.StatusOpen, Content: "Send the shortlist", DueAt: &got}
		if line := digestLine(it); !strings.Contains(line, "(due Nov 24)") {
			t.Errorf("server in %s, %s: the digest email says %q; want due Nov 24", c.server, c.row, line)
		}
		graph := []*dgraphStruct.DgraphMemoryItem{{Kind: memoryModels.KindCommitment, Content: "Send the shortlist", DueAt: &got}}
		if s := formatGraphOwnedItemsForLLM(graph); !strings.Contains(s, "due 2026-11-24") {
			t.Errorf("server in %s, %s: the assistant's own items say %q; want due 2026-11-24", c.server, c.row, s)
		}
		var section, report strings.Builder
		writeGraphSection(&section, "Open", graph, false)
		if !strings.Contains(section.String(), "(due 2026-11-24)") {
			t.Errorf("server in %s, %s: the memory graph's section says %q; want due 2026-11-24", c.server, c.row, section.String())
		}
		writeReportSection(&report, "Open", graph, false)
		if !strings.Contains(report.String(), "(due 2026-11-24)") {
			t.Errorf("server in %s, %s: the team report says %q; want due 2026-11-24", c.server, c.row, report.String())
		}
	}
}

// No code in this package reads a kept due off its instant (CR-663 F1). The
// instant's day moves with the zone the server runs in; the kept day does not.
// The test above renders some of the texts that name a due; this scan sees
// every one, including the nudge's "was due" and catch-up's "(due ...)", and
// any new one, by reading the package's own source.
func TestEveryKeptDueIsReadAsItsDay(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	onTheInstant := []string{".DueAt.Format(", ".DueAt.In(", ".DueAt.Date(", ".DueAt.Local("}
	// The floor keeps the scan from passing blind (a wrong folder, or a reader
	// that changed shape, finds nothing to flag). Six texts name a kept due,
	// each through memoryDueDay(*it.DueAt): memoryDigest, nudgeEngine,
	// memoryExtractor, memoryGraph, teamReportAgent and catchup (CR-643 F5).
	// Today there are nine calls: memoryGraph has two, and memoryBusiness (the
	// wire form) and commitmentNow (the overdue count) read it the same way.
	const floor = 6
	files, readers := 0, 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		files++
		readers += strings.Count(string(src), "memoryDueDay(*it.DueAt)")
		for i, line := range strings.Split(string(src), "\n") {
			for _, call := range onTheInstant {
				if strings.Contains(line, call) {
					t.Errorf("%s:%d calls %s) on the kept instant: a kept due is a day: read it through memoryDueDay", name, i+1, call)
				}
			}
		}
	}
	if files == 0 {
		t.Fatal("read no .go files in business/AI: the scan is blind")
	}
	if readers < floor {
		t.Errorf("found %d memoryDueDay(*it.DueAt) calls in %d files, want at least %d: the scan is blind", readers, files, floor)
	}
}
