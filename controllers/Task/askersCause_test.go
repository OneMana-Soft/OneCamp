package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
)

// The person a task is assigned to, read by the id the asker sent: nobody by
// that id is theirs to correct (400, in words that say so); a read that
// failed is the server's, a 503 to try again (ERRCODES-2, M4).
func TestAnAssigneeNobodyHasIsTheAskersAndAFailedReadIsTheServers(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{"nobody by that id", helpers.NotFound("failed to get dgraph user"), http.StatusBadRequest, "Couldn't find the person to assign it to."},
		{"nobody, wrapped", fmt.Errorf("domain: %w", helpers.NotFound("x")), http.StatusBadRequest, "Couldn't find the person to assign it to."},
		{"a read that failed", errors.New("rpc error: Unavailable"), http.StatusServiceUnavailable, "Couldn't load the person. Try again in a moment."},
	} {
		rec := httptest.NewRecorder()
		writeAssigneeReadFailure(rec, httptest.NewRequest(http.MethodPost, "/", nil), c.err, "controllers/test")
		var body struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != c.code || body.Msg != c.msg {
			t.Errorf("%s: %d %q, want %d %q", c.name, rec.Code, body.Msg, c.code, c.msg)
		}
	}
}

// A file id that isn't a uuid names no file: 404 "File not found", as one
// with no row, never the store's 503 (Postgres answers a non-uuid with an
// error, 22P02). The id is checked before any store is asked, so this runs
// with none (ERRCODES-2, CODE-REVIEWER-905 item 4).
func TestAFileIdThatIsntAUUIDIsAFileThatIsntThere(t *testing.T) {
	me := userModels.UserInfo{UserDgraphInfo: dgraphStruct.DgraphUser{Uid: "0x1", Uuid: uuid.NewString()}}
	for _, id := range []string{"not-a-file", "", "1 OR 1=1"} {
		raw, _ := json.Marshal(map[string]string{"attachment_obj_key": id, "task_uuid": uuid.NewString()})
		ctx := context.WithValue(context.Background(), helpers.UserInfoContextKey, me)
		rec := httptest.NewRecorder()
		RemoveAttachmentFromTask(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(ctx))
		var body struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusNotFound || body.Msg != "File not found" {
			t.Errorf("removing file %q: %d %q, want 404 \"File not found\"", id, rec.Code, body.Msg)
		}
	}
}
