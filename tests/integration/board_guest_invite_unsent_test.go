//go:build integration
// +build integration

package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	emailService "github.com/akashc777/OneCamp/services/Email"
)

// leavesThenRefuses is the mailer while the inviter goes away: their request
// is cancelled while the mail waits, and then the mailer refuses the mail.
type leavesThenRefuses struct {
	leave context.CancelFunc
	next  http.RoundTripper
}

func (m leavesThenRefuses) RoundTrip(r *http.Request) (*http.Response, error) {
	m.leave()
	return m.next.RoundTrip(r)
}

// An invite whose mail is refused after its inviter has gone away is revoked
// all the same: the address isn't left holding a live invite nobody received,
// which turned the next invite to it away with a 409 until someone turned it
// off by hand.
func TestAnUnsentInviteIsRevokedWhenItsInviterHasGone(t *testing.T) {
	w := newInviteWorld(t)
	w.mail.refuse = http.StatusUnprocessableEntity
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	mailer := emailService.SharedHTTPClient
	emailService.SharedHTTPClient = &http.Client{Transport: leavesThenRefuses{leave: leave, next: w.mail}}
	t.Cleanup(func() { emailService.SharedHTTPClient = mailer })

	addr := guestAddr("ula")
	req := httptest.NewRequest(http.MethodPost, "/board/inviteGuest",
		strings.NewReader(inviteBody(map[string]any{"board_uuid": w.board, "email": addr, "role": "comment"}))).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "Authorization", Value: w.session("owner")})
	req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-owner"})
	rec := httptest.NewRecorder()
	w.routes.ServeHTTP(rec, req)
	if ctx.Err() == nil {
		t.Fatalf("the invite never reached the mailer: %s", said(rec))
	}
	r, err := w.row(w.board, addr)
	if err != nil || !r.Revoked.Valid {
		t.Errorf("the unsent invite after its inviter went: %+v %v, want its row kept and revoked", r, err)
	}

	emailService.SharedHTTPClient = mailer
	w.mail.refuse = 0
	if again := w.invite("owner", addr, "comment", nil); again.Code != http.StatusOK {
		t.Errorf("inviting the address again: %s, want 200", said(again))
	}
}
