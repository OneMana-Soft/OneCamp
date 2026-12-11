package business

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// slack-23 H1: the outbox never logs whom it tells (a user's id or an
// address) or a key that may hold them (a DM's key is its two people's ids):
// a line that has to say which names it by its hash (helpers.HashString).

// captureLogs points the default logger at a buffer for one test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestFirstTimeLogsNoRawID(t *testing.T) {
	logs := captureLogs(t)
	prev := redisInit.RedisClient
	t.Cleanup(func() { redisInit.RedisClient = prev })
	// A Redis that doesn't answer, so FirstTime logs that it couldn't ask.
	redisInit.RedisClient = redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = redisInit.RedisClient.Close() })

	ev := Event{EventID: uuid.NewString()}
	for _, recipient := range []string{uuid.NewString(), "priya@example.test"} {
		logs.Reset()
		if !FirstTime(context.Background(), ev, "chat.notify:push", recipient) {
			t.Fatalf("a Redis that doesn't answer said %s was told already", recipient)
		}
		line := logs.String()
		if !strings.Contains(line, "chat.notify:push") {
			t.Fatalf("FirstTime logged nothing when Redis didn't answer: %q", line)
		}
		if strings.Contains(line, recipient) || strings.Contains(line, "@") {
			t.Errorf("FirstTime logged whom it tells as they are: %s", line)
		}
	}
}

// TestTheOutboxLogsNoRecipientOrKey reads every log call in the outbox path:
// none says a recipient, an actor or a key as it is.
func TestTheOutboxLogsNoRecipientOrKey(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	more, _ := filepath.Glob("../../models/postgres/Outbox/*.go")
	fset := token.NewFileSet()
	var hits []string
	for _, path := range append(files, more...) {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isLogCall(call) {
				return true
			}
			for _, arg := range call.Args {
				if raw := rawName(arg); raw != "" {
					hits = append(hits, fset.Position(arg.Pos()).String()+": "+raw)
				}
			}
			return true
		})
	}
	if len(hits) > 0 {
		t.Errorf("the outbox logs a recipient, an actor or a key as it is; log helpers.HashString of it:\n%s", strings.Join(hits, "\n"))
	}
}

func isLogCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "helpers" && strings.HasPrefix(sel.Sel.Name, "Log")
}

// rawName is what arg says as it is of a recipient, an actor or a key: ""
// when it says none, or only through helpers.HashString.
func rawName(arg ast.Expr) string {
	found := ""
	ast.Inspect(arg, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "HashString" {
				return false
			}
		}
		switch x := n.(type) {
		case *ast.Ident:
			if strings.EqualFold(x.Name, "recipient") || strings.EqualFold(x.Name, "recipients") {
				found = x.Name
			}
		case *ast.SelectorExpr:
			if x.Sel.Name == "Key" || x.Sel.Name == "Actor" {
				found = "." + x.Sel.Name
				return false
			}
		}
		return found == ""
	})
	return found
}
