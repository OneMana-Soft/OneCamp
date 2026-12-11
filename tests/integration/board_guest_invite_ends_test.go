//go:build integration
// +build integration

package integration_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Someone who can't read the private board, and a viewer, who can't read its
// sharing, are given one answer, the same 403, whomever an end (until{})
// names: the board's owner, someone on it and someone not on it alike, so the
// answer tells them nothing of who owns it or who is on it. No end is stored.
func TestAnEndTellsNoOneWhoIsOnThePrivateBoard(t *testing.T) {
	w := newInviteWorld(t)
	week := time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)
	for _, asker := range []string{"stranger", "viewer"} {
		answers := map[string]string{}
		for _, named := range []string{"owner", "editor", "stranger"} {
			rec := w.as(asker, http.MethodPost, "/board/updateBoardPermissions", map[string]any{
				"board_uuid": w.board, "until": map[string]any{w.ids[named].String(): week}})
			answers[named] = said(rec)
			if rec.Code != http.StatusForbidden {
				t.Errorf("the %s sets the %s's end: %s, want 403", asker, named, said(rec))
			}
			if _, at := w.expiry(named); at.Valid {
				t.Errorf("the %s's end set by the %s was stored: %v", named, asker, at)
			}
		}
		if answers["owner"] != answers["editor"] || answers["editor"] != answers["stranger"] {
			t.Errorf("the %s tells the private board's people apart by until{}: owner %s, someone on it %s, someone not %s",
				asker, answers["owner"], answers["editor"], answers["stranger"])
		}
	}
}

// An end on someone who already holds a role is set only by whoever may set
// that role: an editor who may share (the switch on), adding a newcomer in
// the same change, may not end the viewer's, the commenter's or another
// editor's access, and a viewer may not end an editor's. Each is a 403 that
// stores no end and adds nobody.
func TestAnEndOnAHolderIsSetOnlyByWhoMaySetTheirRole(t *testing.T) {
	w := newInviteWorld(t)
	week := time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)
	newcomer := w.ids["stranger"].String()
	onBoard := func(what string) {
		t.Helper()
		rec := w.as("owner", http.MethodGet, "/board/getBoardPermissions?board_uuid="+w.board, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("the owner reads the board's sharing: %s", said(rec))
		}
		if strings.Contains(rec.Body.String(), newcomer) {
			t.Errorf("%s: the newcomer was added", what)
		}
	}
	for _, held := range []string{"viewer", "commenter", "editor"} {
		rec := w.as("editor", http.MethodPost, "/board/updateBoardPermissions", map[string]any{
			"board_uuid": w.board, "add_viewers": []string{newcomer},
			"until": map[string]any{w.ids[held].String(): week}})
		if rec.Code != http.StatusForbidden {
			t.Errorf("an editor sets the %s's end: %s, want 403", held, said(rec))
		}
		if _, at := w.expiry(held); at.Valid {
			t.Errorf("an editor's end for the %s was stored: %v", held, at)
		}
		onBoard("an editor sets the " + held + "'s end")
	}
	rec := w.as("viewer", http.MethodPost, "/board/updateBoardPermissions", map[string]any{
		"board_uuid": w.board, "until": map[string]any{w.ids["editor"].String(): week}})
	if rec.Code != http.StatusForbidden {
		t.Errorf("a viewer sets the editor's end: %s, want 403", said(rec))
	}
	if _, at := w.expiry("editor"); at.Valid {
		t.Errorf("a viewer's end for the editor was stored: %v", at)
	}
}
