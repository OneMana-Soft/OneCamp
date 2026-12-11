package business

import (
	"testing"
	"time"
)

// What this package's outside tests (package business_test) take from it:
// they reach it through its callers, a controller among them, which an
// in-package test can't import (controllers/AI imports this package).

// FakeTasksDoc makes the doc readable, the model answer with out, and Priya a
// member (fakeTasksDoc).
var FakeTasksDoc = fakeTasksDoc

// MeetingNotes is the doc "Find action items" reads in this package's tests.
const MeetingNotes = meetingNotes

// RecDoc is that doc's id (recDoc).
const RecDoc = recDoc

// Member is the person who asks (member).
var Member = member

// FakeExtractionAt makes AI on, the model answer with out and the clock read
// now (fakeExtraction), and hands seen the message the model was given: the
// calendar it counts days from.
func FakeExtractionAt(t *testing.T, out string, now time.Time, seen func(user string)) {
	t.Helper()
	fakeExtraction(t, out, func(_, user string) { seen(user) })
	extractionNow = func() time.Time { return now }
}
