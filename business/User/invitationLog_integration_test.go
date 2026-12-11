//go:build integration

package business

import (
	"context"
	"log"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/tests/integration"
)

// invitationLog is what the server logged while a test ran, on both sinks.
type invitationLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *invitationLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// An invitation that couldn't go is logged for whoever runs the server, and
// those logs go to otel_logs: the line says why it didn't go, never where it
// was going (V-1265), not even inside the send's error.
func TestAFailedInvitationLogsNoAddress(t *testing.T) {
	integration.SetupEnv(t)
	t.Setenv("RESEND_API_KEY", "re_test")
	l := &invitationLog{}
	prevLogger, prevMessages := helpers.Logger, helpers.MessageLogs
	helpers.Logger = slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
	lg := log.New(l, "", 0)
	helpers.MessageLogs = &helpers.Message{InfoLog: lg, ErrorLog: lg}
	t.Cleanup(func() { helpers.Logger, helpers.MessageLogs = prevLogger, prevMessages })

	err := SendInvitationEmail(context.Background(), InvitationEmail{
		To: "Ada <ada.lovelace@guests-of-acme.dev", Token: "tok", InviterName: "Grace", InviterEmail: "grace@acme.dev",
	})
	if err == nil {
		t.Fatal("an invitation to a malformed address went")
	}
	l.mu.Lock()
	got := l.b.String()
	l.mu.Unlock()
	if !strings.Contains(got, "SendInvitationEmail") {
		t.Fatalf("the failure wasn't logged: %q", got)
	}
	if strings.Contains(got, "@") {
		t.Errorf("the failure's log line carries an address: %s", got)
	}
}
