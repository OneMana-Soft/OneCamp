package business

import (
	"strings"
	"testing"
)

// A find's words are matched as themselves anywhere in a row's text: a
// word's own %, _ and \ are never LIKE's wildcards or escape.
func TestAFindsWordsAreMatchedAsThemselves(t *testing.T) {
	for w, want := range map[string]string{
		"pune":    `%pune%`,
		"50%":     `%50\%%`,
		"a_b":     `%a\_b%`,
		`c:\temp`: `%c:\\temp%`,
		`\%_`:     `%\\\%\_%`,
	} {
		if got := likeAnywhere(w); got != want {
			t.Errorf("likeAnywhere(%q) = %q, want %q", w, got, want)
		}
	}
	a := &sqlArgs{base: 1}
	got := searchSQL("Pune  50%", a)
	if strings.Count(got, `data_table_row_text(r."values") LIKE `) != 2 || len(a.vals) != 2 || a.vals[0] != "%pune%" || a.vals[1] != `%50\%%` {
		t.Errorf("searchSQL: %s with %v; want one LIKE a word, lower case, escaped", got, a.vals)
	}
	if got := searchSQL("   ", &sqlArgs{base: 1}); got != "TRUE" {
		t.Errorf("searchSQL of no words: %s, want TRUE", got)
	}
}

// A find with a word of three letters or more is the index's to answer (read
// as its set); one of shorter words only isn't.
func TestAFindTheIndexAnswersIsReadAsItsSet(t *testing.T) {
	for search, want := range map[string]bool{"": false, "7": false, "ab 12": false, "pun": true, "a pune": true, "日本語": true, "日本": false} {
		if got := indexedFind(search); got != want {
			t.Errorf("indexedFind(%q) = %v, want %v", search, got, want)
		}
	}
}

// The start-up message about a missing or invalid find index gives the
// repair that works (CODE-REVIEWER-875): make check_indexes and the REINDEX
// it prints. Running the migrations again never mends it: the server starts
// only once 641 is recorded, and a rerun after a stopped build skips the
// invalid index (IF NOT EXISTS) and is recorded too.
func TestTheUnindexedFindMessageGivesARepairThatWorks(t *testing.T) {
	for _, want := range []string{
		"idx_table_rows_find",
		"make check_indexes",
		"make psql SQL='REINDEX INDEX CONCURRENTLY public.idx_table_rows_find;'",
		"make psql < migrations/641_table_row_find_index.up.sql",
	} {
		if !strings.Contains(findUnindexedSays, want) {
			t.Errorf("the message doesn't say %q: %s", want, findUnindexedSays)
		}
	}
	for _, never := range []string{"drop it", "run the migration", "run the migrations again"} {
		if strings.Contains(strings.ToLower(findUnindexedSays), never) {
			t.Errorf("the message says %q, a repair that doesn't work: %s", never, findUnindexedSays)
		}
	}
}
