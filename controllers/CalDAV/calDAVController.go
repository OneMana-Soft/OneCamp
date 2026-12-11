// Package CalDAV serves CalDAV read (gcal-8 H5a) and write (H6): a calendar app (Thunderbird,
// Evolution, DAVx5, Apple Calendar) signed in with a member's API token sees
// the calendars and events that member's calendar shows them. Behind
// VerifyCalDAVToken, ApiTokenRateLimit, calendar:read and no apps
// (router.go); every path names its person, and only the token's member's
// paths answer: anyone else's are 404.
package CalDAV

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	calDAVBusiness "github.com/akashc777/OneCamp/business/CalDAV"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	"github.com/akashc777/OneCamp/controllers/httpx"
	"github.com/akashc777/OneCamp/helpers"
)

// allow is every method CalDAV answers.
const allow = "OPTIONS, GET, HEAD, PROPFIND, REPORT, PUT, DELETE"

// WellKnown sends a calendar app looking for CalDAV (RFC 6764) to /caldav/.
func WellKnown(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, calDAVBusiness.Root, http.StatusMovedPermanently)
}

// Options says what CalDAV answers, to anyone: no data.
func Options(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("DAV", calDAVBusiness.Header)
	w.Header().Set("Allow", allow)
	w.WriteHeader(http.StatusOK)
}

// Serve answers PROPFIND, REPORT, GET and HEAD on a /caldav path, as the token's
// member: a path naming anyone else is 404 before anything is read.
func Serve(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	who, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	me := who.UserDgraphInfo.Uuid
	at, ok := calDAVBusiness.ParsePath(r.URL.Path)
	if !ok || me == "" || at.Kind != calDAVBusiness.KindRoot && at.Person != me {
		helpers.WriteNotFound(w, "not found")
		return
	}
	w.Header().Set("DAV", calDAVBusiness.Header)
	if r.Method == "REPORT" {
		report(w, r, &who, at)
		return
	}
	if r.Method != "PROPFIND" {
		if at.Kind != calDAVBusiness.KindItem {
			// The helper answers JSON; a DAV client reads only the status
			// and the Allow header, set first.
			w.Header().Set("Allow", allow)
			helpers.WriteError(w, http.StatusMethodNotAllowed, "a collection is read with PROPFIND")
			return
		}
		ics, etag, err := calendarBusiness.Events.DAVEvent(ctx, &who, at.Calendar, at.Event)
		if err != nil {
			refuse(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		w.Header().Set("ETag", etag)
		if match := r.Header.Get("If-None-Match"); match != "" && match == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(ics)
		}
		return
	}
	asked, err := calDAVBusiness.ParsePropfind(r.Body)
	if err != nil {
		helpers.WriteBadRequest(w, "that isn't a PROPFIND body")
		return
	}
	deep, ok := depthOf(w, r)
	if !ok {
		return
	}
	var out []calDAVBusiness.Response
	switch at.Kind {
	case calDAVBusiness.KindRoot:
		out = append(out, calDAVBusiness.RootResponse(calDAVBusiness.Root, calDAVBusiness.PrincipalPath(me)))
	case calDAVBusiness.KindPrincipal:
		out = append(out, calDAVBusiness.PrincipalResponse(calDAVBusiness.PrincipalPath(me), calDAVBusiness.HomePath(me), who.UserDgraphInfo.DisplayName()))
	case calDAVBusiness.KindHome:
		out = append(out, calDAVBusiness.HomeResponse(calDAVBusiness.HomePath(me)))
		if deep {
			cals, err := calendarBusiness.Events.DAVCalendars(ctx, &who)
			if err != nil {
				refuse(w, r, err)
				return
			}
			for _, c := range cals {
				out = append(out, calDAVBusiness.CalendarResponse(calDAVBusiness.CalendarPath(me, c.ID), c.Name, c.CTag, calDAVBusiness.MayWrite(helpers.GetApiScopes(ctx), c.MayAdd)))
			}
		}
	case calDAVBusiness.KindCalendar:
		// The sync token costs a read of the tombstones: only when named
		// (RFC 6578 4: never for allprop).
		listing, err := calendarBusiness.Events.DAVItems(ctx, &who, at.Calendar, !asked.All && asked.Wants(calDAVBusiness.NSDAV, "sync-token"))
		if err != nil {
			refuse(w, r, err)
			return
		}
		cal := calDAVBusiness.CalendarResponse(calDAVBusiness.CalendarPath(me, at.Calendar), listing.Name, listing.CTag, calDAVBusiness.MayWrite(helpers.GetApiScopes(ctx), listing.MayAdd))
		if listing.SyncToken != "" {
			cal.Props = append(cal.Props, calDAVBusiness.SyncTokenProp(listing.SyncToken))
		}
		out = append(out, cal)
		if deep {
			for _, it := range listing.Items {
				out = append(out, calDAVBusiness.ItemResponse(calDAVBusiness.ItemPath(me, at.Calendar, it.ID), it.ETag))
			}
		}
	case calDAVBusiness.KindItem:
		_, etag, err := calendarBusiness.Events.DAVEvent(ctx, &who, at.Calendar, at.Event)
		if err != nil {
			refuse(w, r, err)
			return
		}
		out = append(out, calDAVBusiness.ItemResponse(calDAVBusiness.ItemPath(me, at.Calendar, at.Event), etag))
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = w.Write(calDAVBusiness.Multistatus(asked, out))
}

// Write answers PUT and DELETE on an event's href (gcal-8 H6), as the token's
// member: a path naming anyone else is 404 before anything is read. The name
// is read from the escaped path, so a name holding a slash is refused 400.
// A PUT answers 201 (made) or 204 (changed) with the event's new ETag; a
// DELETE 204.
func Write(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	who, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	me := who.UserDgraphInfo.Uuid
	at, ok := calDAVBusiness.ParsePath(r.URL.EscapedPath())
	if !ok || me == "" || at.Person != me {
		helpers.WriteNotFound(w, "not found")
		return
	}
	w.Header().Set("DAV", calDAVBusiness.Header)
	if at.Kind != calDAVBusiness.KindItem {
		w.Header().Set("Allow", allow)
		helpers.WriteError(w, http.StatusMethodNotAllowed, "only an event is written")
		return
	}
	name, ok := calDAVBusiness.ItemName(at.Event)
	if !ok {
		helpers.WriteBadRequest(w, "an event's name is one path segment of text, at most 255 bytes")
		return
	}
	if r.Method == http.MethodDelete {
		if err := calendarBusiness.Events.DAVDelete(ctx, &who, at.Calendar, name, r.Header.Get("If-Match")); err != nil {
			refuseWrite(w, r, at, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			helpers.WriteError(w, http.StatusRequestEntityTooLarge, "an event is at most 256 KB")
			return
		}
		helpers.WriteBadRequest(w, "the event couldn't be read")
		return
	}
	done, err := calendarBusiness.Events.DAVPut(ctx, &who, at.Calendar, name, body, r.Header.Get("If-Match"), r.Header.Get("If-None-Match"))
	if err != nil {
		refuseWrite(w, r, at, err)
		return
	}
	w.Header().Set("ETag", done.ETag)
	if done.Created {
		w.WriteHeader(http.StatusCreated)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// refuseWrite answers a PUT or DELETE that wrote nothing: 412 for an etag
// that no longer holds, 403 with the precondition refused (RFC 4791 5.3.2.1,
// RFC 3744 7.1.1) for what may not be written, 400 for an event the web
// would refuse too, else as a read is refused.
func refuseWrite(w http.ResponseWriter, r *http.Request, at calDAVBusiness.Path, err error) {
	var conflict *calendarBusiness.DAVUIDConflictError
	var stale *calendarBusiness.StaleError
	var bad *calendarBusiness.EventInputError
	var refused *calendarBusiness.EventRefusal
	switch {
	case errors.Is(err, calendarBusiness.ErrDAVPrecondition), errors.As(err, &stale):
		helpers.WriteError(w, http.StatusPreconditionFailed, "the event changed since the app read it")
	case errors.Is(err, calendarBusiness.ErrDAVNeedPrivileges), errors.Is(err, calendarBusiness.ErrOnlyCreatorChanges), errors.Is(err, calendarBusiness.ErrNotEventCreator), errors.As(err, &refused):
		precondition(w, http.StatusForbidden, calDAVBusiness.NSDAV, "need-privileges")
	case errors.Is(err, calendarBusiness.ErrDAVInvalidObject):
		precondition(w, http.StatusForbidden, calDAVBusiness.NSCalDAV, "valid-calendar-object-resource")
	case errors.Is(err, calendarBusiness.ErrDAVInvalidData):
		precondition(w, http.StatusForbidden, calDAVBusiness.NSCalDAV, "valid-calendar-data")
	case errors.Is(err, calendarBusiness.ErrDAVUnsupported):
		precondition(w, http.StatusForbidden, calDAVBusiness.NSCalDAV, "supported-calendar-component")
	case errors.As(err, &conflict) && conflict.Href == "":
		precondition(w, http.StatusForbidden, calDAVBusiness.NSCalDAV, "no-uid-conflict")
	case errors.As(err, &conflict):
		precondition(w, http.StatusForbidden, calDAVBusiness.NSCalDAV, "no-uid-conflict", calDAVBusiness.ItemPath(at.Person, at.Calendar, conflict.Href))
	case errors.As(err, &bad):
		helpers.WriteBadRequest(w, bad.Error())
	default:
		refuse(w, r, err)
	}
}

// depthOf is a PROPFIND's Depth: "0", or "1" for the children too. A
// missing header is taken as 1, as SabreDAV takes it: a client that sends
// none wants the children. Infinity is refused, 403 with the
// DAV:propfind-finite-depth precondition (RFC 4918 9.1), never answered
// short; anything else is 400.
func depthOf(w http.ResponseWriter, r *http.Request) (deep, ok bool) {
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Depth"))) {
	case "0":
		return false, true
	case "1", "":
		return true, true
	case "infinity":
		precondition(w, http.StatusForbidden, calDAVBusiness.NSDAV, "propfind-finite-depth")
		return false, false
	}
	helpers.WriteBadRequest(w, "a PROPFIND's Depth is 0 or 1")
	return false, false
}

// refuse answers a read that failed: not found for what isn't there or isn't
// theirs to see, else logged by its route and answered 503.
func refuse(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, calendarBusiness.ErrEventNotFound) {
		helpers.WriteNotFound(w, "not found")
		return
	}
	helpers.WriteReadFailure(w, r, err, "calendar", "controllers/CalDAV")
}

// precondition answers status with the DAV:error body naming the
// precondition refused (RFC 4918 16): finite depth, a valid sync token, a
// supported filter, a UID already taken (naming the href that has it).
func precondition(w http.ResponseWriter, status int, ns, local string, href ...string) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(calDAVBusiness.Error(ns, local, href...))
}

// PROPFIND is WebDAV's read (RFC 4918 9.1) and REPORT its query (RFC 3253
// 3.6), which the router learns here before any route is put on them.
func init() {
	chi.RegisterMethod("PROPFIND")
	chi.RegisterMethod("REPORT")
}
