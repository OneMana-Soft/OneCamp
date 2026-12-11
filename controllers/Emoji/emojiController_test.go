package controllers

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	business "github.com/akashc777/OneCamp/business/Emoji"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

func signedIn(r *http.Request) *http.Request {
	var u userModels.UserInfo
	u.UserPostgresInfo.Id = uuid.New()
	return r.WithContext(context.WithValue(r.Context(), helpers.UserInfoContextKey, u))
}

func form(t *testing.T, fields map[string][]string, picture []byte) (*bytes.Buffer, string) {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for k, vs := range fields {
		for _, v := range vs {
			_ = m.WriteField(k, v)
		}
	}
	if picture != nil {
		f, _ := m.CreateFormFile("file", "parrot.gif")
		_, _ = f.Write(picture)
	}
	_ = m.Close()
	return &b, m.FormDataContentType()
}

// POST /emoji reads the name, the aliases (comma separated or repeated) and
// the picture, and answers a refusal in its words and status; a body far
// over the picture's limit is refused before it is read; no picture is a 400.
func TestAddReadsTheFormAndAnswersARefusalInItsWords(t *testing.T) {
	was := add
	t.Cleanup(func() { add = was })
	var gotName string
	var gotAliases []string
	var gotBody []byte
	add = func(_ context.Context, _ uuid.UUID, n string, aliases []string, body []byte, file string) (business.View, error) {
		gotName, gotAliases, gotBody = n, aliases, body
		if n == "taken" {
			return business.View{}, &business.Refusal{Status: http.StatusConflict, Msg: ":taken: is taken"}
		}
		if n == "fault" {
			return business.View{}, errors.New("db down")
		}
		return business.View{Name: n}, nil
	}
	send := func(body *bytes.Buffer, kind string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/emoji", body)
		r.Header.Set("Content-Type", kind)
		w := httptest.NewRecorder()
		Add(w, signedIn(r))
		return w
	}

	body, kind := form(t, map[string][]string{"name": {"partyparrot"}, "aliases": {"birb,party-bird", "pp"}}, []byte("GIF89a"))
	if w := send(body, kind); w.Code != http.StatusCreated || gotName != "partyparrot" || !slices.Equal(gotAliases, []string{"birb", "party-bird", "pp"}) || string(gotBody) != "GIF89a" {
		t.Fatalf("add: %d %s %q %v %q", w.Code, w.Body, gotName, gotAliases, gotBody)
	}
	body, kind = form(t, map[string][]string{"name": {"taken"}}, []byte("x"))
	if w := send(body, kind); w.Code != http.StatusConflict || !bytes.Contains(w.Body.Bytes(), []byte(":taken: is taken")) {
		t.Fatalf("refusal: %d %s", w.Code, w.Body)
	}
	body, kind = form(t, map[string][]string{"name": {"fault"}}, []byte("x"))
	if w := send(body, kind); w.Code < 500 {
		t.Fatalf("fault: %d %s", w.Code, w.Body)
	}
	body, kind = form(t, map[string][]string{"name": {"nopicture"}}, nil)
	if w := send(body, kind); w.Code != http.StatusBadRequest {
		t.Fatalf("no picture: %d %s", w.Code, w.Body)
	}
	gotName = ""
	body, kind = form(t, map[string][]string{"name": {"huge"}}, make([]byte, business.MaxBytes+200<<10))
	if w := send(body, kind); w.Code != http.StatusRequestEntityTooLarge || gotName != "" || !bytes.Contains(w.Body.Bytes(), []byte("under 256 KB")) {
		t.Fatalf("huge: %d %s, reached the business as %q", w.Code, w.Body, gotName)
	}
	// A form that can't be read is a 400 that says so, never "too large":
	// one cut off before its closing boundary, and one that isn't multipart.
	body, kind = form(t, map[string][]string{"name": {"cut"}}, []byte("GIF89a"))
	body.Truncate(body.Len() - 10)
	for name, w := range map[string]*httptest.ResponseRecorder{
		"cut short":     send(body, kind),
		"not multipart": send(bytes.NewBufferString(`{"name":"json"}`), "application/json"),
	} {
		if w.Code != http.StatusBadRequest || bytes.Contains(w.Body.Bytes(), []byte("256 KB")) || !bytes.Contains(w.Body.Bytes(), []byte("isn't a file upload")) || gotName != "" {
			t.Errorf("%s: %d %s, reached the business as %q", name, w.Code, w.Body, gotName)
		}
	}
}
