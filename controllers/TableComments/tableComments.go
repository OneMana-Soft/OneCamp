// Package controllers (TableComments) is a table's one list of comments
// (gsheets-collab-02): GET /tables/{id}/comments, for the table's Comments
// panel. Who may read it is business/TableComments ListTable's: whoever may
// open the table.
package controllers

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	tableCommentsBusiness "github.com/akashc777/OneCamp/business/TableComments"
	threadBusiness "github.com/akashc777/OneCamp/business/Thread"
	"github.com/akashc777/OneCamp/helpers"
)

// ListTableComments is GET /tables/{id}/comments?status=open|resolved&before=&limit=:
// a page of the table's threads on its live rows, newest first.
func ListTableComments(w http.ResponseWriter, r *http.Request) {
	_, who := accessBusiness.RequestSubject(r)
	if who.UserUUID == "" {
		helpers.WriteUnauthorized(w)
		return
	}
	q := r.URL.Query()
	limit := helpers.SizeParam(q, "limit", tableCommentsBusiness.ListDefault, tableCommentsBusiness.ListMost)
	page, err := tableCommentsBusiness.ListTable(r.Context(), who, chi.URLParam(r, "id"),
		tableCommentsBusiness.ListQuery{Status: q.Get("status"), Before: q.Get("before"), Limit: limit})
	switch {
	case errors.Is(err, tableCommentsBusiness.ErrBadList):
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a list of comments there is."})
	case errors.Is(err, threadBusiness.ErrNotFound):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "That table isn't here."})
	case err != nil:
		helpers.LogErrorWithContext(r.Context(), "controllers/TableComments ListTableComments: %+v", err)
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"msg": "Couldn't read the comments. Try again in a moment."})
	default:
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "ok", "data": page})
	}
}
