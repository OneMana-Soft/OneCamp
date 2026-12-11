package business

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/google/uuid"
)

const (
	taskID = "3b1f6a0e-8c4d-4e57-9a2b-6f0d1c2e3a44"
	reader = "0f9a1d2e-3b4c-4d5e-8f60-718293a4b5c6"
	kept   = "1e2d3c4b-5a69-4788-9a1b-2c3d4e5f6a7b"
)

// readersAre stands the task's read rule (domain/Task Readers) in: only the
// people named may read it.
func readersAre(t *testing.T, ids ...string) {
	t.Helper()
	old := taskReaders
	t.Cleanup(func() { taskReaders = old })
	taskReaders = func(_ context.Context, task string, people []string) (map[string]bool, error) {
		out := map[string]bool{}
		for _, p := range people {
			for _, id := range ids {
				if p == id && task == taskID {
					out[p] = true
				}
			}
		}
		return out, nil
	}
}

// A task is followed (or unfollowed) only by someone who may read it now: no
// row is written for anyone else, and they learn nothing about it.
func TestATaskIsFollowedOnlyByItsReaders(t *testing.T) {
	store := followStore{}
	withFollowSeams(t, store)
	readersAre(t, reader)
	if _, err := Set(context.Background(), who(kept), accessBusiness.KindTask, taskID, "all"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("someone kept from the task followed it: %v", err)
	}
	if len(store) != 0 {
		t.Fatalf("a row was written for someone kept from the task: %v", store)
	}
	st, err := Set(context.Background(), who(reader), accessBusiness.KindTask, taskID, "none")
	if err != nil || st.Mode != "none" || store[reader] != "none" {
		t.Fatalf("a reader's unfollow: %+v %v %v", st, err, store)
	}
	// With no choice made, a task is followed by nobody: Following lists only
	// what someone chose or took part in.
	if st, err := Get(context.Background(), who(reader), accessBusiness.KindTask, uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a task nobody may read: %+v %v", st, err)
	}
}

// Commenting on or being mentioned in a task follows it, once, only for
// those who may read it now, in one write that never overwrites a choice
// (ON CONFLICT DO NOTHING in the statement). Quiet writes follow nobody.
func TestAutoFollowOnlyReadersInOneWrite(t *testing.T) {
	readersAre(t, reader)
	var calls []string
	old := followIfNone
	t.Cleanup(func() { followIfNone = old })
	followIfNone = func(_ context.Context, kind, resource string, modes map[uuid.UUID]string) error {
		var got []string
		for u, m := range modes {
			got = append(got, u.String()+"="+m)
		}
		sort.Strings(got)
		calls = append(calls, kind+":"+resource+":"+strings.Join(got, ","))
		return nil
	}
	AutoFollowTask(context.Background(), taskID, map[string]string{reader: "all", kept: "mentions"})
	if want := "task:" + taskID + ":" + reader + "=all"; len(calls) != 1 || calls[0] != want {
		t.Fatalf("auto-follow wrote %v, want one write %s", calls, want)
	}
	calls = nil
	AutoFollowTask(context.Background(), taskID, map[string]string{kept: "mentions"})
	AutoFollowTask(helpers.Quietly(context.Background()), taskID, map[string]string{reader: "all"})
	if len(calls) != 0 {
		t.Fatalf("auto-follow wrote %v for nobody who may read it, or for a quiet write", calls)
	}
}
