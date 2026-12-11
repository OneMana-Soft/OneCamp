package controllers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	linkPreviewBusiness "github.com/akashc777/OneCamp/business/LinkPreview"
)

// POST /unfurl/hide answers each of the business's answers in its own status,
// and passes the signed-in person's ids, never the request's, as who asks.
func TestAHidePreviewAnswersInItsOwnWords(t *testing.T) {
	old := hidePreview
	t.Cleanup(func() { hidePreview = old })
	for _, c := range []struct {
		err  error
		want int
	}{
		{nil, http.StatusOK},
		{linkPreviewBusiness.ErrBadRequest, http.StatusBadRequest},
		{linkPreviewBusiness.ErrNotFound, http.StatusNotFound},
		{linkPreviewBusiness.ErrRefused, http.StatusForbidden},
		{context.DeadlineExceeded, http.StatusServiceUnavailable},
	} {
		var asked linkPreviewBusiness.Viewer
		var kind, id, url string
		hidePreview = func(_ context.Context, v linkPreviewBusiness.Viewer, k, i, u string) (bool, error) {
			asked, kind, id, url = v, k, i, u
			return c.err == nil, c.err
		}
		rec := httptest.NewRecorder()
		body := `{"kind":"post","id":"p-1","url":"https://example.com/","uuid":"someone-else"}`
		Hide(rec, signedIn(httptest.NewRequest(http.MethodPost, "/unfurl/hide", strings.NewReader(body))))
		if rec.Code != c.want {
			t.Errorf("business answered %v: %d %s; want %d", c.err, rec.Code, rec.Body.String(), c.want)
		}
		if asked.UUID != sam.UserDgraphInfo.Uuid || asked.UID != sam.UserDgraphInfo.Uid || kind != "post" || id != "p-1" || url != "https://example.com/" {
			t.Errorf("asked as %+v for %s %s %s; want the signed-in person and the request's message", asked, kind, id, url)
		}
	}
	rec := httptest.NewRecorder()
	Hide(rec, signedIn(httptest.NewRequest(http.MethodPost, "/unfurl/hide", strings.NewReader("{"))))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("an unreadable body: %d; want 400", rec.Code)
	}
}
