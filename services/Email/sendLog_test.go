package email

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
)

// sendLog is what the server logged while a test ran, on both of its log
// sinks.
type sendLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *sendLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *sendLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func captureSendLog(t *testing.T) *sendLog {
	t.Helper()
	l := &sendLog{}
	prevLogger, prevMessages := helpers.Logger, helpers.MessageLogs
	helpers.Logger = slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
	lg := log.New(l, "", 0)
	helpers.MessageLogs = &helpers.Message{InfoLog: lg, ErrorLog: lg}
	t.Cleanup(func() { helpers.Logger, helpers.MessageLogs = prevLogger, prevMessages })
	return l
}

// stubResend answers every send with status and body, and takes every
// recipient's domain for one that receives mail.
func stubResend(t *testing.T, status int, body string) {
	t.Helper()
	oldClient, oldKey, oldMX := SharedHTTPClient, apiKeyFrom, lookupMX
	t.Cleanup(func() { SharedHTTPClient, apiKeyFrom, lookupMX = oldClient, oldKey, oldMX })
	apiKeyFrom = func() string { return "re_test" }
	lookupMX = func(context.Context, string) ([]*net.MX, error) {
		return []*net.MX{{Host: "mx.guests-of-acme.dev.", Pref: 10}}, nil
	}
	SharedHTTPClient = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
}

func noAddressIn(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, "@") {
		t.Errorf("%s carries an address: %s", what, text)
	}
}

// The server's log lines go to otel_logs, which whoever reads the logs can
// search, so no send writes an address there (V-1265): not the recipient's,
// nor one the provider's answer quotes, nor one inside an error a caller logs.
// And not the subject, which can carry a person's name: a sent line names the
// kind of email instead.
func TestASendLogsNoAddressAndNoSubject(t *testing.T) {
	ctx := context.Background()
	const to = "ada.lovelace@guests-of-acme.dev"
	const subject = "Ada Lovelace invited you to Acme"

	t.Run("sent", func(t *testing.T) {
		stubResend(t, http.StatusOK, `{"id":"m1"}`)
		logs := captureSendLog(t)
		if _, err := SendEmailWithOptions(ctx, SendOptions{From: "noreply@acme.dev", To: to, Subject: subject,
			HTML: "<p>Hi</p>", Tags: map[string]string{"kind": "invitation"}}); err != nil {
			t.Fatal(err)
		}
		got := logs.String()
		noAddressIn(t, "the sent line", got)
		if strings.Contains(got, "Lovelace") {
			t.Errorf("the sent line carries the subject: %s", got)
		}
		if !strings.Contains(got, "invitation") || !strings.Contains(got, "m1") {
			t.Errorf("the sent line names neither the kind nor the provider's id: %s", got)
		}
	})

	t.Run("a password reset", func(t *testing.T) {
		stubResend(t, http.StatusOK, `{"id":"m2"}`)
		logs := captureSendLog(t)
		if err := SendPasswordResetEmail(ctx, to, "noreply@acme.dev", "https://app.acme.dev/reset-password?token=t"); err != nil {
			t.Fatal(err)
		}
		noAddressIn(t, "a reset's sent line", logs.String())
	})

	t.Run("refused", func(t *testing.T) {
		stubResend(t, http.StatusForbidden, `{"statusCode":403,"name":"validation_error",`+
			`"message":"You can only send testing emails to your own email address (owner@acme.dev)."}`)
		logs := captureSendLog(t)
		_, err := SendEmailWithOptions(ctx, SendOptions{From: "noreply@acme.dev", To: to, Subject: subject, HTML: "<p>Hi</p>"})
		if err == nil {
			t.Fatal("a refused send went")
		}
		noAddressIn(t, "the refusal's log", logs.String())
		noAddressIn(t, "the refusal's error", err.Error())
		noAddressIn(t, "the refusal's reason", Reason(err))
		if !strings.Contains(Reason(err), "You can only send testing emails") {
			t.Errorf("the reason lost what the provider said: %s", Reason(err))
		}
	})

	t.Run("a bad recipient or sender", func(t *testing.T) {
		stubResend(t, http.StatusOK, `{"id":"m3"}`)
		_, err := SendEmailWithOptions(ctx, SendOptions{From: "noreply@acme.dev", To: "Ada <" + to, Subject: subject, HTML: "<p>Hi</p>"})
		if !errors.Is(err, ErrBadRecipient) {
			t.Fatalf("a malformed recipient: %v", err)
		}
		noAddressIn(t, "a bad recipient's error", err.Error())
		_, err = SendEmailWithOptions(ctx, SendOptions{From: "Acme <noreply@acme.dev", To: to, Subject: subject, HTML: "<p>Hi</p>"})
		if !errors.Is(err, ErrBadSender) {
			t.Fatalf("a malformed sender: %v", err)
		}
		noAddressIn(t, "a bad sender's error", err.Error())
	})
}
