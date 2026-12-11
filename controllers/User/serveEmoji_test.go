package controllers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	models "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// GET /emoji/{name}/picture: a name with no live custom emoji (never one, or
// deleted) is not found, and a read that fails says try again; never a
// redirect to a picture.
func TestServeEmojiAnswersNotFoundForANameWithNoLiveEmoji(t *testing.T) {
	was := emojiPicture
	t.Cleanup(func() { emojiPicture = was })
	ask := func(key string, err error) int {
		emojiPicture = func(context.Context, string) (string, error) { return key, err }
		req := httptest.NewRequest(http.MethodGet, "/emoji/partyparrot/picture", nil)
		rc := chi.NewRouteContext()
		rc.URLParams.Add("name", "partyparrot")
		var u models.UserInfo
		u.UserPostgresInfo.Id = uuid.New()
		ctx := context.WithValue(context.WithValue(req.Context(), chi.RouteCtxKey, rc), helpers.UserInfoContextKey, u)
		rec := httptest.NewRecorder()
		ServeEmoji(rec, req.WithContext(ctx))
		return rec.Code
	}
	if got := ask("", nil); got != http.StatusNotFound {
		t.Errorf("a deleted emoji's picture: %d, want 404", got)
	}
	if got := ask("", errors.New("db down")); got != http.StatusServiceUnavailable {
		t.Errorf("a failed read: %d, want 503", got)
	}
}
