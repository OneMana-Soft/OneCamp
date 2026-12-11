package controllers

// What changed in a table since you last looked (claude-sheets-02): the
// list, the grid's marks and the reader's seen point. Who may read and move
// them is the business layer's (business/DataTable changesSeen.go).

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	business "github.com/akashc777/OneCamp/business/DataTable"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/google/uuid"
)

// ChangesUnseen GET /tables/{id}/changes?after_set=&after_seq=: a page of
// what OneCamp's AI, agents and automations changed since the reader last
// looked, newest first; after_set and after_seq name the last change of the
// page before (none: the first page, which counts them too). count_only=1
// answers the first page's count and seen point without its changes: the
// header's count on each open of the table; the list reads its page when it
// opens.
func ChangesUnseen(w http.ResponseWriter, r *http.Request) {
	id, ok := tableID(w, r)
	if !ok {
		return
	}
	var out *business.Unseen
	var err error
	if r.URL.Query().Get("count_only") == "1" {
		out, err = business.ChangesUnseenCount(r.Context(), id, actorFrom(r))
	} else {
		var after *business.UnseenAfter
		if set, perr := uuid.Parse(r.URL.Query().Get("after_set")); perr == nil {
			seq, _ := strconv.Atoi(r.URL.Query().Get("after_seq"))
			after = &business.UnseenAfter{ChangeSet: set, Seq: seq}
		}
		out, err = business.ChangesUnseen(r.Context(), id, after, actorFrom(r))
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// ChangeMarks GET /tables/{id}/changes/marks?rows=<id>,<id>: the cells among
// those rows (the rows a page shows) to mark as changed since the reader last
// looked. An id that isn't one is left out.
func ChangeMarks(w http.ResponseWriter, r *http.Request) {
	id, ok := tableID(w, r)
	if !ok {
		return
	}
	var rows []uuid.UUID
	for _, s := range strings.Split(r.URL.Query().Get("rows"), ",") {
		if row, err := uuid.Parse(strings.TrimSpace(s)); err == nil {
			rows = append(rows, row)
		}
	}
	out, err := business.ChangeMarks(r.Context(), id, rows, actorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// MarkChangesSeen POST /tables/{id}/changes/seen {"upto_set"}: the reader
// has seen what changed up to change set upto_set, the newest change the list
// showed them (its first item's change_set), not up to the moment they
// clicked. Naming none, or another table's, is a 400 and moves nothing. It
// answers their seen point.
func MarkChangesSeen(w http.ResponseWriter, r *http.Request) {
	id, ok := tableID(w, r)
	if !ok {
		return
	}
	var in struct {
		UptoSet uuid.UUID `json:"upto_set"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "invalid request body"})
		return
	}
	seen, err := business.MarkChangesSeen(r.Context(), id, in.UptoSet, actorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": map[string]time.Time{"seen_at": seen}})
}
