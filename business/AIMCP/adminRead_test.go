package business

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/safefetch"
	model "github.com/akashc777/OneCamp/models/postgres/AIMCP"
	"github.com/google/uuid"
)

// V-1399: what an MCP server may reach follows whether whoever added it is
// an admin now. A no is the person's, refused in its words. A read of that
// which failed is never "not an admin": it is ours, logged once where the
// check runs, answered in plain words with no cause, and nothing is saved or
// sent. An address no one may reach is refused whatever the read said, in
// the words that hold for everyone.

var errAdminReadDown = errors.New("pq: connection refused")

const (
	memberWords   = "That address is on this server's own network. Only an admin can add a server or agent there."
	everyoneWords = "That address can't be reached from here: it is a cloud metadata, link-local or other special address."
)

// answersAdminRead makes every read of whether a creator is an admin answer
// (admin, err) for the rest of the test.
func answersAdminRead(t *testing.T, admin bool, err error) {
	t.Helper()
	old := creatorIsAdmin
	t.Cleanup(func() { creatorIsAdmin = old })
	creatorIsAdmin = func(context.Context, *uuid.UUID) (bool, error) { return admin, err }
}

type errorLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *errorLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *errorLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func captureErrorLog(t *testing.T) *errorLog {
	t.Helper()
	prev := helpers.Logger
	l := &errorLog{}
	helpers.Logger = slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelError}))
	t.Cleanup(func() { helpers.Logger = prev })
	return l
}

// ours is a failed admin read answered as ours: no refusal, plain words with
// no cause, and the cause logged once, at where.
func ours(t *testing.T, name string, err error, log *errorLog, where string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: went ahead on a read that failed", name)
		return
	}
	if !helpers.IsCheckFailed(err) {
		t.Errorf("%s: %q answered as the person's, want ours (a 500)", name, err)
	}
	if strings.Contains(err.Error(), "Only an admin") || strings.Contains(err.Error(), errAdminReadDown.Error()) {
		t.Errorf("%s: the answer reads %q: \"not an admin\" or the cause", name, err)
	}
	line := log.String()
	if strings.Count(line, errAdminReadDown.Error()) != 1 || !strings.Contains(line, where) {
		t.Errorf("%s: want the cause logged once at %s, got %q", name, where, line)
	}
}

// Saving a server (UpdateServer, mcpBusiness.go:218): the read decides
// whether an address on this server's own network may be saved.
func TestAFailedAdminReadNeverSavesAServerAsAMembers(t *testing.T) {
	ctx := context.Background()
	inside := ServerInput{Name: "Inside", URL: "http://10.0.0.5:8082/mcp"}

	in := inside
	if err := validate(ctx, &in, false, nil); err == nil || helpers.IsCheckFailed(err) || err.Error() != memberWords {
		t.Errorf("a member's server on this network: %v, want refused in %q", err, memberWords)
	}
	in = inside
	if err := validate(ctx, &in, true, nil); err != nil {
		t.Errorf("an admin's server on this network: %v", err)
	}

	log := captureErrorLog(t)
	in = inside
	ours(t, "a save whose admin read failed", validate(ctx, &in, false, errAdminReadDown), log, "business/AIMCP validate")

	// An address any member may use doesn't hang on the read.
	in = ServerInput{Name: "Public", URL: "https://mcp.example.com/mcp"}
	if err := validate(ctx, &in, false, errAdminReadDown); err != nil {
		t.Errorf("a public address on a read that failed: %v", err)
	}
	// One no one may reach is refused whatever the read said, in the words
	// that hold for everyone, never as if the person weren't an admin.
	in = ServerInput{Name: "Metadata", URL: "http://169.254.169.254/latest/meta-data/"}
	if err := validate(ctx, &in, false, errAdminReadDown); err == nil || helpers.IsCheckFailed(err) || err.Error() != everyoneWords {
		t.Errorf("the metadata address on a read that failed: %v, want refused in %q", err, everyoneWords)
	}
}

// Connecting (NewClient, mcpClient.go:123): on a read that failed, a server
// whose reach hangs on it gets no client, so nothing is sent.
func TestAFailedAdminReadSendsNothingToAServer(t *testing.T) {
	ctx := context.Background()
	oldClient := newMCPHTTPClient
	t.Cleanup(func() { newMCPHTTPClient = oldClient })
	var policy safefetch.Policy
	newMCPHTTPClient = func(p safefetch.Policy) *http.Client { policy = p; return http.DefaultClient }
	id := uuid.New()
	server := func(url string) *model.McpServer {
		return &model.McpServer{URL: url, AuthType: model.AuthNone, CreatedBy: &id}
	}

	answersAdminRead(t, false, errAdminReadDown)
	log := captureErrorLog(t)
	c, err := NewClient(ctx, server("http://10.0.0.5:8082/mcp"))
	if c != nil {
		t.Error("a server on this network got a client on an admin read that failed")
	}
	ours(t, "connecting on an admin read that failed", err, log, "business/AIMCP NewClient")

	if c, err := NewClient(ctx, server("https://mcp.example.com/mcp")); c == nil || err != nil || policy.PrivateNetwork {
		t.Errorf("a public server on a read that failed: %v, %v, policy %+v; want a member's reach", c, err, policy)
	}
	c, err = NewClient(ctx, server("http://169.254.169.254/latest/meta-data/"))
	if c != nil || err == nil || helpers.IsCheckFailed(err) || err.Error() != "could not connect: "+everyoneWords {
		t.Errorf("the metadata address on a read that failed: %v, %v; want no client, refused in %q", c, err, everyoneWords)
	}
}

// refuseInside is a connection refused as the dial does for a name that
// points inside the network.
type refuseInside struct{}

func (refuseInside) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("dial %s: %w", r.URL.Host, safefetch.ErrResolvesInside)
}

// Testing a connection (introspect, mcpBusiness.go:336): a name the address
// check let through can still point inside as it connects. Its refusal is
// in words for whoever added the server; on a read that failed it hangs on
// that read, so it is ours.
func TestARefusedDialOnAFailedAdminReadIsOurs(t *testing.T) {
	ctx := context.Background()
	oldClient := newMCPHTTPClient
	t.Cleanup(func() { newMCPHTTPClient = oldClient })
	newMCPHTTPClient = func(safefetch.Policy) *http.Client { return &http.Client{Transport: refuseInside{}} }
	id := uuid.New()
	s := &model.McpServer{URL: "https://mcp.example.com/mcp", AuthType: model.AuthNone, CreatedBy: &id}

	answersAdminRead(t, true, nil)
	if _, err := introspect(ctx, s); err == nil || helpers.IsCheckFailed(err) || err.Error() != "could not connect: "+everyoneWords {
		t.Errorf("an admin's server: %v, want %q", err, everyoneWords)
	}
	answersAdminRead(t, false, nil)
	if _, err := introspect(ctx, s); err == nil || helpers.IsCheckFailed(err) || err.Error() != "could not connect: "+memberWords {
		t.Errorf("a member's server: %v, want %q", err, memberWords)
	}

	answersAdminRead(t, false, errAdminReadDown)
	log := captureErrorLog(t)
	_, err := introspect(ctx, s)
	ours(t, "a test whose admin read failed", err, log, "business/AIMCP introspect")

	// A refusal that doesn't depend on who added the server (here a redirect
	// to another address) keeps its words on a read that failed: the read
	// can't change the answer, so it isn't ours and nothing is logged.
	newMCPHTTPClient = func(safefetch.Policy) *http.Client { return &http.Client{Transport: refuseOffOrigin{}} }
	offOrigin := captureErrorLog(t)
	const movedWords = "could not connect: The server sent us to another address, so nothing was sent there. Enter the address it moved to."
	if _, err := introspect(ctx, s); err == nil || helpers.IsCheckFailed(err) || err.Error() != movedWords {
		t.Errorf("a redirect on a read that failed: %v, want %q", err, movedWords)
	}
	if got := offOrigin.String(); got != "" {
		t.Errorf("a redirect on a read that failed logged %q, want nothing logged", got)
	}
}

// refuseOffOrigin is a connection the dial stopped because the server sent it
// to another address: a refusal whoever added the server gets in the same words.
type refuseOffOrigin struct{}

func (refuseOffOrigin) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("redirect: %w", safefetch.ErrOffOrigin)
}

// A name the address check let through that points, as it connects, at an
// address no one reaches (a cloud's metadata service) is refused whatever the
// admin read said: on a read that failed it is everyone's refusal, in
// everyone's words, not ours, and nothing is logged (V-1440). An inside
// address, which an admin's reach lifts, stays ours.
func TestADialToAnAddressNoOneReachesOnAFailedAdminReadIsEveryones(t *testing.T) {
	ctx := context.Background()
	oldClient := newMCPHTTPClient
	t.Cleanup(func() { newMCPHTTPClient = oldClient })
	newMCPHTTPClient = func(safefetch.Policy) *http.Client { return &http.Client{Transport: refuseNoOnes{}} }
	id := uuid.New()
	s := &model.McpServer{URL: "https://mcp.example.com/mcp", AuthType: model.AuthNone, CreatedBy: &id}

	for _, read := range []struct {
		admin bool
		err   error
	}{{true, nil}, {false, errAdminReadDown}, {true, errAdminReadDown}} {
		answersAdminRead(t, read.admin, read.err)
		log := captureErrorLog(t)
		if _, err := introspect(ctx, s); err == nil || helpers.IsCheckFailed(err) || err.Error() != "could not connect: "+everyoneWords {
			t.Errorf("read (%v, %v): %v, want %q", read.admin, read.err, err, everyoneWords)
		}
		if got := log.String(); got != "" {
			t.Errorf("read (%v, %v) logged %q, want nothing: the read can't change the answer", read.admin, read.err, got)
		}
	}
}

// refuseNoOnes is a connection the dial stopped because the name points at
// an address no policy reaches, labelled so (safefetch.ErrSpecial).
type refuseNoOnes struct{}

func (refuseNoOnes) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("dial %s: %w", r.URL.Host, errors.Join(safefetch.ErrResolvesInside, safefetch.ErrSpecial))
}

// An address out of the reach the read answered is refused before a client is
// built, in the same words a connection would have met, whoever's no it is:
// a member's, or no one's by that id (V-1440). NewClient decides that from the
// one rule's answer, not from the read it was given.
func TestAnAddressOutOfReachGetsNoClient(t *testing.T) {
	ctx := context.Background()
	oldClient := newMCPHTTPClient
	t.Cleanup(func() { newMCPHTTPClient = oldClient })
	newMCPHTTPClient = func(safefetch.Policy) *http.Client { return http.DefaultClient }
	id := uuid.New()
	s := &model.McpServer{URL: "http://10.0.0.5:8082/mcp", AuthType: model.AuthNone, CreatedBy: &id}

	for _, readErr := range []error{nil, helpers.ErrNotFound} {
		answersAdminRead(t, false, readErr)
		c, err := NewClient(ctx, s)
		if c != nil || err == nil || helpers.IsCheckFailed(err) || err.Error() != "could not connect: "+memberWords {
			t.Errorf("a member's inside address (read error %v): client %v, %v; want no client and %q", readErr, c != nil, err, memberWords)
		}
	}
	answersAdminRead(t, true, nil)
	if c, err := NewClient(ctx, s); c == nil || err != nil {
		t.Errorf("an admin's inside address: client %v, %v; want a client", c != nil, err)
	}
}
