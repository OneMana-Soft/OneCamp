package controllers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
)

// Inviting a guest to a board, and the board's links and invites, read the
// board through the one shared read (boardBusiness.ReadableBoard) and answer
// as it does: a board the person can't open is the board's 404; the graph
// failing is a 503 the app offers Try again for, never a 404 that says the
// board isn't there.
func TestTheBoardsGuestRoutesAnswerAFailedReadWith503(t *testing.T) {
	t.Setenv("GUEST_ACCESS_ENABLED", "true")
	old := readableBoard
	t.Cleanup(func() { readableBoard = old })
	const board = "6a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	me := userModels.UserInfo{}
	me.UserDgraphInfo.Uid, me.UserDgraphInfo.Uuid = "0x9", "person"
	var answer error
	reads := 0
	readableBoard = func(_ context.Context, id, uid, person string) (*dgraphStruct.DgraphBoard, error) {
		reads++
		if id != board || uid != "0x9" || person != "person" {
			t.Errorf("read board %q as %q/%q, want %q as 0x9/person", id, uid, person, board)
		}
		return nil, answer
	}
	ctx := context.WithValue(context.Background(), helpers.UserInfoContextKey, me)
	for _, c := range []struct {
		name string
		err  error
		want int
	}{
		{"the graph is down", errors.New("dgraph is down"), http.StatusServiceUnavailable},
		{"a board the person can't open", boardBusiness.ErrBoardNotFound, http.StatusNotFound},
	} {
		answer = c.err
		check := func(route string, rec *httptest.ResponseRecorder) {
			t.Helper()
			if rec.Code != c.want || reads != 1 {
				t.Errorf("%s, %s: %d %q after %d reads; want %d after one", route, c.name, rec.Code, rec.Body.String(), reads, c.want)
			}
			if c.want == http.StatusNotFound && !strings.Contains(rec.Body.String(), "Board not found") {
				t.Errorf("%s, %s: %q; want the board's 404 words", route, c.name, rec.Body.String())
			}
		}

		reads = 0
		rec := httptest.NewRecorder()
		InviteBoardGuest(rec, httptest.NewRequest(http.MethodPost, "/board/inviteGuest",
			strings.NewReader(`{"board_uuid":"`+board+`","email":"una@example.com","role":"comment"}`)).WithContext(ctx))
		check("POST /board/inviteGuest", rec)

		reads = 0
		rec = httptest.NewRecorder()
		ListResourceGuestLinks(rec, httptest.NewRequest(http.MethodGet,
			"/guest/links?resource_type=board&resource_id="+board, nil).WithContext(ctx))
		check("GET /guest/links", rec)
	}
}
