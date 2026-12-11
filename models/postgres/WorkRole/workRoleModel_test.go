package models

import (
	"context"
	"errors"
	"testing"

	domain "github.com/akashc777/OneCamp/domain/WorkRole"
	"github.com/google/uuid"
)

// A removed role leaves every status rule that names it, in the removal's own
// transaction: a rule never names a role that isn't there, which its editor
// couldn't show or save (CR-871 F2). A role that isn't there removes nothing.
func TestARemovedRoleLeavesTheStatusRulesInItsTransaction(t *testing.T) {
	oldExec, oldTx := exec, inTx
	t.Cleanup(func() { exec, inTx = oldExec, oldTx })
	type ran struct {
		q    string
		args []any
		tx   bool
	}
	var log []ran
	var touched int64
	// The transaction's ctx carries a mark; a statement run on any other ctx
	// (outside the transaction, on the pool) is recorded without it.
	type txMark struct{}
	inTx = func(ctx context.Context, fn func(ctx context.Context) error) error {
		return fn(context.WithValue(ctx, txMark{}, true))
	}
	exec = func(ctx context.Context, q string, args ...any) (int64, error) {
		log = append(log, ran{q, args, ctx.Value(txMark{}) != nil})
		return touched, nil
	}
	id, who := uuid.New(), uuid.New()

	touched = 1
	if err := Remove(context.Background(), id, who); err != nil {
		t.Fatal(err)
	}
	if len(log) != 2 || log[0].q != domain.Remove || log[1].q != domain.Unrule || !log[0].tx || !log[1].tx {
		t.Fatalf("ran %+v, want the removal then the rules' cleanup, both in one transaction", log)
	}
	if log[1].args[0] != id.String() || log[1].args[1] != who {
		t.Errorf("cleanup args %v, want the role's id as text and who", log[1].args)
	}

	log, touched = nil, 0
	if err := Remove(context.Background(), id, who); !errors.Is(err, ErrNotFound) || len(log) != 1 {
		t.Errorf("a role that isn't there: %v after %d statements, want ErrNotFound after the removal alone", err, len(log))
	}
}
