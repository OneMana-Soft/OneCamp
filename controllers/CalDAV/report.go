package CalDAV

import (
	"errors"
	"net/http"

	calDAVBusiness "github.com/akashc777/OneCamp/business/CalDAV"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/User"
)

// report answers a REPORT (gcal-8 H5b) on one of the token's member's
// calendars: calendar-query, calendar-multiget or sync-collection, each
// entry as a GET of it would answer. Not on the root, a principal, the
// home or an event (405). Depth widens nothing: a calendar's events are
// its only members.
func report(w http.ResponseWriter, r *http.Request, who *model.UserInfo, at calDAVBusiness.Path) {
	if at.Kind != calDAVBusiness.KindCalendar {
		w.Header().Set("Allow", "OPTIONS, PROPFIND")
		if at.Kind == calDAVBusiness.KindItem {
			w.Header().Set("Allow", "OPTIONS, GET, HEAD, PROPFIND")
		}
		helpers.WriteError(w, http.StatusMethodNotAllowed, "a REPORT is asked of a calendar")
		return
	}
	asked, err := calDAVBusiness.ParseReport(r.Body)
	switch {
	case errors.Is(err, calDAVBusiness.ErrUnsupportedFilter):
		precondition(w, http.StatusForbidden, calDAVBusiness.NSCalDAV, "supported-filter")
		return
	case errors.Is(err, calDAVBusiness.ErrUnsupportedReport):
		precondition(w, http.StatusForbidden, calDAVBusiness.NSDAV, "supported-report")
		return
	case err != nil:
		helpers.WriteBadRequest(w, "that isn't a REPORT body")
		return
	}
	ctx, me := r.Context(), who.UserDgraphInfo.Uuid
	withData := asked.Asked.Wants(calDAVBusiness.NSCalDAV, "calendar-data")
	item := func(id string) string { return calDAVBusiness.ItemPath(me, at.Calendar, id) }
	var out []calDAVBusiness.Response
	objects := func(got []calendarBusiness.DAVObject) {
		for _, o := range got {
			out = append(out, calDAVBusiness.ObjectResponse(item(o.ID), o.ETag, o.ICS))
		}
	}
	switch asked.Kind {
	case calDAVBusiness.ReportQuery:
		got, err := calendarBusiness.Events.DAVQuery(ctx, who, at.Calendar, asked.From, asked.To, withData)
		if err != nil {
			refuse(w, r, err)
			return
		}
		objects(got)
	case calDAVBusiness.ReportMultiget:
		// Every href is answered: this member's shown events on this
		// calendar with their fields, every other one 404 with none.
		ids := make([]string, len(asked.Hrefs))
		for i, h := range asked.Hrefs {
			// An href escapes its name as a PUT's path does: read the same way.
			if p, ok := calDAVBusiness.ParsePath(h); ok && p.Kind == calDAVBusiness.KindItem && p.Person == me && p.Calendar == at.Calendar {
				if name, ok := calDAVBusiness.ItemName(p.Event); ok {
					ids[i] = name
				}
			}
		}
		got, err := calendarBusiness.Events.DAVMultiget(ctx, who, at.Calendar, ids, withData)
		if errors.Is(err, calendarBusiness.ErrDAVTooMany) {
			precondition(w, http.StatusInsufficientStorage, calDAVBusiness.NSDAV, "number-of-matches-within-limits")
			return
		}
		if err != nil {
			refuse(w, r, err)
			return
		}
		found := make(map[string]calendarBusiness.DAVObject, len(got))
		for _, o := range got {
			found[o.ID] = o
		}
		for i, h := range asked.Hrefs {
			if o, ok := found[ids[i]]; ok && ids[i] != "" {
				out = append(out, calDAVBusiness.ObjectResponse(item(o.ID), o.ETag, o.ICS))
				continue
			}
			out = append(out, calDAVBusiness.GoneResponse(h))
		}
	case calDAVBusiness.ReportSync:
		delta, err := calendarBusiness.Events.DAVSync(ctx, who, at.Calendar, asked.SyncToken, withData)
		if errors.Is(err, calendarBusiness.ErrSyncToken) {
			precondition(w, http.StatusForbidden, calDAVBusiness.NSDAV, "valid-sync-token")
			return
		}
		if err != nil {
			refuse(w, r, err)
			return
		}
		objects(delta.Changed)
		for _, id := range delta.Gone {
			out = append(out, calDAVBusiness.GoneResponse(item(id)))
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write(calDAVBusiness.SyncMultistatus(asked.Asked, out, delta.Token))
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = w.Write(calDAVBusiness.Multistatus(asked.Asked, out))
}
