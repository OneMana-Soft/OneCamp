package docController

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/storesdown"
)

// A read or a change of a doc that the stores didn't answer is the server's
// fault: a 5xx to try again, never the asker's 4xx (ERRCODES-1,
// DESIGN-REVIEWER-10), and never a 404 forced for a fault, which says the doc
// isn't there (CODE-REVIEWER-905, M2). Every Doc handler ERRCODES-1 and
// ERRCODES-2 changed is asked here while the graph, Postgres and Redis are
// down.
func TestADocChangeTheStoresDidNotAnswerIsTheServers(t *testing.T) {
	storesdown.Use(t)
	me := userModels.UserInfo{UserDgraphInfo: dgraphStruct.DgraphUser{Uid: "0x1", Uuid: uuid.NewString()}}
	doc, comment, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	onComment := map[string]any{"doc_comment_uuid": comment, "doc_uuid": doc, "doc_comment_body": "<p>looks good</p>"}
	reaction := map[string]any{"comment_id": comment, "reaction_emoji_id": "1f44d", "reaction_dgraph_id": "0x9"}
	body := "<p>the plan</p>"
	for _, c := range []struct {
		name    string
		handler http.HandlerFunc
		body    any
		params  map[string]string
		query   string
	}{
		{"its comments", GetAllCommentList, nil, map[string]string{"doc_uuid": doc}, ""},
		{"edit a comment", UpdateDocComment, onComment, nil, ""},
		{"delete a comment", DeleteDocComment, onComment, nil, ""},
		{"remove a comment", RemoveDocComment, onComment, nil, ""},
		{"react to a comment", CreateOrUpdateDocCommentReaction, reaction, nil, ""},
		{"take back a reaction", DeleteReactionOnCommentDoc, reaction, nil, ""},
		{"who it's shared with", GetDocPermissions, nil, nil, "doc_uuid=" + doc},
		{"its versions", GetDocSnapshots, nil, nil, "doc_uuid=" + doc},
		{"restore a version", RestoreDocSnapshot, map[string]any{"doc_uuid": doc, "snapshot_id": other}, nil, ""},
		{"its viewers", GetDocViewers, nil, nil, "doc_uuid=" + doc},
		{"its insights", GetDocInsights, nil, nil, "doc_uuid=" + doc},
		{"private docs", GetPrivateDocList, nil, nil, "pageIndex=0&pageSize=10"},
		{"public docs", GetPublicDocList, nil, nil, "pageIndex=0&pageSize=10"},
		{"private docs by name", SearchPrivateDocList, map[string]any{"search_text": "plan", "page_size": 10}, nil, ""},
		{"public docs by name", SearchPublicDocList, map[string]any{"search_text": "plan", "page_size": 10}, nil, ""},
		{"people to share with", SearchUsersForDoc, map[string]any{"searchText": "maya"}, nil, ""},
		{"its body, live", UpdateDocBodyLive, map[string]any{"doc_uuid": doc, "doc_body": body}, nil, ""},
		{"its look", SetDocLook, map[string]any{"doc_uuid": doc}, nil, ""},
	} {
		raw, _ := json.Marshal(c.body)
		rc := chi.NewRouteContext()
		for k, v := range c.params {
			rc.URLParams.Add(k, v)
		}
		ctx, cancel := context.WithTimeout(context.WithValue(context.WithValue(context.Background(), helpers.UserInfoContextKey, me), chi.RouteCtxKey, rc), 10*time.Second)
		rec := httptest.NewRecorder()
		c.handler(rec, httptest.NewRequest(http.MethodPost, "/?"+c.query, bytes.NewReader(raw)).WithContext(ctx))
		cancel()
		var out struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if rec.Code < 500 || strings.HasPrefix(strings.ToLower(out.Msg), "failed to") {
			t.Errorf("%s while the stores don't answer: %d %q, want a 5xx in words for people", c.name, rec.Code, out.Msg)
		}
	}
}
