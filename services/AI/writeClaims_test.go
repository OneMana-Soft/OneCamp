package ai

import "testing"

func TestClaimsWriteFirstPersonOnly(t *testing.T) {
	cases := []struct {
		answer string
		want   bool
	}{
		// The walker's reply (gcal-16 C4): no event was written.
		{"I've scheduled a 30-minute meeting with Maya Chen and Jonas Weber, set for Wednesday at 10:00 AM IST.", true},
		{"**I’ve scheduled** it for 10:00.", true},
		{"Done. I booked the room.", true},
		{"Maya scheduled it", false},
		{"Kai scheduled it yesterday", false},
		{"I haven't scheduled it yet.", false},
		{"I have not created anything.", false},
		{"Maya created the doc on Monday.", false},
		{"I've scheduled it, but the invite failed to send.", false},
		{"", false},
	}
	for _, c := range cases {
		if got := ClaimsWrite(c.answer, FirstPersonWriteClaims); got != c.want {
			t.Errorf("ClaimsWrite(%q, first person) = %v, want %v", c.answer, got, c.want)
		}
	}
	// An agent run reports only its own work, so it checks the reported phrases too.
	if !ClaimsWrite("Maya created the doc on Monday.", FirstPersonWriteClaims, ReportedWriteClaims) {
		t.Error("an agent run's check must still count \"created the\"")
	}
	if !ClaimsWrite("Task created: Launch plan", ReportedWriteClaims) {
		t.Error("a colon after a claim must not hide it")
	}
}
