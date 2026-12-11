package Calendar

import (
	"errors"
	"net/http"

	business "github.com/akashc777/OneCamp/business/Calendar"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/go-chi/chi/v5"
)

// SetTimeOffFor is a workspace admin setting someone's time off (V-1705):
// one out-of-office event of theirs, which the answer holds alone. 201; 403
// for anyone but an admin in the app; 422 for someone who isn't an active
// member, or over 366 days; 409 naming the dates of time off it overlaps.
// POST /admin/calendar/people/{userId}/time-off
func SetTimeOffFor(w http.ResponseWriter, r *http.Request) {
	who, ok := member(w, r)
	if !ok {
		return
	}
	var in business.TimeOffInput
	if !decodeEvent(w, r, &in) {
		return
	}
	e, err := business.SetTimeOffFor(r.Context(), who, chi.URLParam(r, "userId"), in)
	if err != nil {
		writeTimeOffError(w, r, err)
		return
	}
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{"data": e})
}

// writeTimeOffError answers a refusal of time off set for someone; any other
// failure is the calendar's (writeCalendarError: a refusal is 403).
func writeTimeOffError(w http.ResponseWriter, r *http.Request, err error) {
	var overlap *business.TimeOffOverlapError
	switch {
	case errors.As(err, &overlap):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"msg": overlap.Error(), "code": "time_off_overlaps", "data": *overlap})
	case errors.Is(err, business.ErrTimeOffNotForThem), errors.Is(err, business.ErrTimeOffTooLong):
		helpers.WriteJSON(w, http.StatusUnprocessableEntity, helpers.Envolope{"msg": err.Error()})
	default:
		writeCalendarError(w, r, "SetTimeOffFor", err)
	}
}
