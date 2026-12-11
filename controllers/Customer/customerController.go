package customerController

// Customers and their requests (linear-25), as business/Customer decides
// them: members list and add customers and add requests to the tasks they
// can see; revenue goes only to the people money is for.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	business "github.com/akashc777/OneCamp/business/Customer"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	"github.com/akashc777/OneCamp/controllers/httpx"
	"github.com/akashc777/OneCamp/helpers"
)

// bodyMax is the largest body these routes read: a quote is at most 4,000
// characters, and a counts read names at most 500 tasks.
const bodyMax = 64 << 10

// decode reads r's body into v, or answers 400.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, bodyMax)).Decode(v); err != nil {
		helpers.WriteBadRequest(w, "That request couldn't be read.")
		return false
	}
	return true
}

// answer writes err in the words a person can act on: not a member (403), a
// thing they can't see (404, as if it weren't there), not theirs to do (403),
// a refusal they can fix (422); anything else is logged and is a 500.
func answer(w http.ResponseWriter, r *http.Request, err error, where string) {
	var refusal *business.Refusal
	switch {
	case errors.Is(err, business.ErrNotMember):
		helpers.WriteForbidden(w, "Customers are for the workspace's members.")
	case errors.Is(err, business.ErrNotVisible), errors.Is(err, helpers.ErrNotFound):
		helpers.WriteNotFound(w, "That isn't there.")
	case errors.Is(err, workAccess.ErrNotAllowed):
		helpers.WriteForbidden(w, "That isn't yours to change.")
	case errors.As(err, &refusal):
		helpers.WriteError(w, http.StatusUnprocessableEntity, refusal.Words)
	default:
		helpers.LogErrorWithContext(r.Context(), "%s: %v", where, err)
		helpers.WriteError(w, http.StatusInternalServerError, "Customers couldn't be read just now. Try again.")
	}
}

// List handles GET /customers?q=: the workspace's customers whose name or
// domain holds q, revenue for an admin only.
func List(w http.ResponseWriter, r *http.Request) {
	who, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	list, err := business.Customers(r.Context(), &who, r.URL.Query().Get("q"))
	if err != nil {
		answer(w, r, err, "controllers/Customer List")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"customers": list})
}

// Add handles POST /customers {name, domain}: a new customer, or the one
// already listed with that domain.
func Add(w http.ResponseWriter, r *http.Request) {
	who, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	var in business.NewCustomer
	if !decode(w, r, &in) {
		return
	}
	c, err := business.AddCustomer(r.Context(), &who, in)
	if err != nil {
		answer(w, r, err, "controllers/Customer Add")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"customer": c})
}

// AddRequest handles POST /customers/requests {task_uuid, customer_id |
// new_customer, quote, source_kind, source_id, source_link}: the task's
// requests as they read now.
func AddRequest(w http.ResponseWriter, r *http.Request) {
	who, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	var in business.RequestInput
	if !decode(w, r, &in) {
		return
	}
	out, err := business.AddRequest(r.Context(), &who, in)
	if err != nil {
		answer(w, r, err, "controllers/Customer AddRequest")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, out)
}

// TaskRequests handles GET /task/{task_uuid}/requests: the task's requests,
// newest first, with how many customers asked (and their revenue, for the
// people money is for).
func TaskRequests(w http.ResponseWriter, r *http.Request) {
	who, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	taskID, ok := helpers.UUIDParam(w, r, "task_uuid")
	if !ok {
		return
	}
	out, err := business.RequestsOf(r.Context(), &who, taskID)
	if err != nil {
		answer(w, r, err, "controllers/Customer TaskRequests")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, out)
}

// RemoveRequest handles POST /task/{task_uuid}/requests/delete {id}: the
// request is taken off (kept, stamped with who), and the task's requests are
// answered as they read now.
func RemoveRequest(w http.ResponseWriter, r *http.Request) {
	who, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	taskID, ok := helpers.UUIDParam(w, r, "task_uuid")
	if !ok {
		return
	}
	var in struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := business.RemoveRequest(r.Context(), &who, taskID, in.ID); err != nil {
		answer(w, r, err, "controllers/Customer RemoveRequest")
		return
	}
	out, err := business.RequestsOf(r.Context(), &who, taskID)
	if err != nil {
		answer(w, r, err, "controllers/Customer RemoveRequest")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, out)
}

// Demand handles POST /customers/demand {tasks}: for each task the person
// can see that customers asked for, how many asked and in how many requests
// (and their revenue, for the people money is for), by task id.
func Demand(w http.ResponseWriter, r *http.Request) {
	who, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	var in struct {
		Tasks []string `json:"tasks"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := business.DemandFor(r.Context(), &who, in.Tasks)
	if err != nil {
		answer(w, r, err, "controllers/Customer Demand")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"demand": out})
}
