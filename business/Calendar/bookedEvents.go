package Calendar

// A booked event keeps its booking in step (CAL-BUG-4).
//
// A booking is an ordinary event on its organiser's calendar: its page's
// owner's, or a round-robin booking's host's, who is then told and asked as
// an owner is. When the owner
// deleted it (the panel says "It's removed from everyone's calendar") or moved
// it, the guest heard nothing, the booking stayed active at the old time (the
// guest's link still showed it, with "Cancel booking"), and the page kept
// refusing the old slot to everyone else. The guest turned up to a meeting
// that no longer existed, or at the wrong time.
//
// DeleteEvent and UpdateEvent now end by telling the booking: it is cancelled
// by its host, or moved with its event; the slot is free again at once; and
// the guest is emailed, with the invite's CANCEL or a new REQUEST so their
// calendar follows, where notification email is on. Where it's off the guest
// can't be told, and the owner's calendar says so before they confirm
// (markBookedEvents' guest_told). A meeting that has happened is left as it
// was.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	bookingModel "github.com/akashc777/OneCamp/models/postgres/Booking"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// eventPeople are the people an event makes busy: its creator and guests.
func eventPeople(ev *dgraphStruct.DgraphEvent) []string {
	var out []string
	if ev.CreatedBy != nil {
		out = append(out, ev.CreatedBy.Uuid)
	}
	for _, p := range ev.Participants {
		if p != nil {
			out = append(out, p.Uuid)
		}
	}
	return out
}

// hostName is the name a guest knows the event's creator by.
func hostName(ev *dgraphStruct.DgraphEvent) string {
	if ev.CreatedBy != nil {
		if name := bookingOwnerName(ev.CreatedBy); name != "" {
			return name
		}
	}
	return "Your host"
}

// pageZone is a page's zone, for the time in words.
func pageZone(p *bookingModel.Page) string {
	var hours WorkingHours
	_ = json.Unmarshal(p.Hours, &hours)
	return hours.TZ
}

// guestZone is the zone a booking's guest reads times in: the one they booked
// in, or the page's for a booking made before it was kept.
func guestZone(b *bookingModel.Booking, p *bookingModel.Page) string {
	if loc, ok := helpers.FirstLocation(b.GuestTZ); ok {
		return loc.String()
	}
	return pageZone(p)
}

// pageLive is whether a page takes bookings, for a guest its owner (still in
// the workspace, making the change) can point at it.
func pageLive(p *bookingModel.Page) bool { return p.Active && p.DeletedAt == nil }

// tellGuest emails a booking's guest about a change their host made, without
// holding up the host: their calendar shows it already. Whether the guest is
// mailed (outsidersMailed, as in mailGuest) is decided now, at the change.
func tellGuest(ctx context.Context, m guestMail) {
	if !outsidersMailed() {
		return
	}
	helpers.GoSafeNamed("business/Calendar/tellGuest", func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		mailGuest(ctx, m)
	})
}

// bookingEventDeleted is DeleteEvent's last step: the event's people are free
// again, and a booking it was cancels, by its host, with its reminders,
// telling the guest.
func bookingEventDeleted(ctx context.Context, ev *dgraphStruct.DgraphEvent) {
	if ev == nil {
		return
	}
	pageCache.forgetBusy(eventPeople(ev)...)
	id, err := uuid.Parse(ev.Uuid)
	if err != nil {
		return
	}
	b, err := bookingModel.CancelByEvent(id, time.Now())
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Calendar/bookingEventDeleted cancel err: %+v", err)
		return
	}
	if b == nil {
		return
	}
	p, err := bookingModel.PageById(b.PageId)
	if err != nil || p == nil {
		helpers.LogErrorWithContext(ctx, "business/Calendar/bookingEventDeleted page %s err: %+v", b.PageId, err)
		return
	}
	pageCache.forgetOwner(p.UserId.String())
	cancelGuestReminders(ctx, p.UserId, b.Id)
	host := hostName(ev)
	tellGuest(ctx, guestMail{
		to: b.GuestEmail, name: b.GuestName,
		subject:  fmt.Sprintf("Cancelled: %s with %s", p.Title, host),
		title:    host + " cancelled your meeting",
		subtitle: p.Title,
		body:     FormatWhen(b.StartsAt, b.EndsAt, guestZone(b, p)),
		ctaText:  "Book another time", ctaURL: bookAgainURL(p, pageLive(p)),
		footer: "If it's in your calendar, the update attached takes it off.",
		invite: bookingInvite(inviteCancel, b, p.Title, host, false, time.Now()),
	})
}

// bookingEventUpdated is UpdateEvent's last step: the event's people may be
// free at other times now, and a booking it was moves with it, telling the
// guest the new time.
func bookingEventUpdated(ctx context.Context, ev *dgraphStruct.DgraphEvent, start, end time.Time) {
	if ev == nil {
		return
	}
	pageCache.forgetBusy(eventPeople(ev)...)
	id, err := uuid.Parse(ev.Uuid)
	if err != nil {
		return
	}
	b, wasStart, wasEnd, err := bookingModel.MoveByEvent(id, start.UTC(), end.UTC())
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Calendar/bookingEventUpdated move err: %+v", err)
		return
	}
	if b == nil {
		return
	}
	// A guest's move read its page already; any other change reads it.
	p := guestMoveOf(ctx, b)
	guestMoved := p != nil
	if !guestMoved {
		if p, err = bookingModel.PageById(b.PageId); err != nil || p == nil {
			helpers.LogErrorWithContext(ctx, "business/Calendar/bookingEventUpdated page %s err: %+v", b.PageId, err)
			return
		}
	}
	pageCache.forgetOwner(p.UserId.String())
	// Its guest's reminders follow it: the old start's are cancelled, and a
	// time gone by plans none.
	planGuestReminders(ctx, b, p, true, time.Now())
	if !b.EndsAt.After(time.Now()) {
		return // moved into the past: the record keeps it, nobody is told
	}
	host, zone := hostName(ev), guestZone(b, p)
	// A link from before links were sealed, or one whose seal the server's key
	// no longer opens, can't be sent again; it still cancels, so the guest is
	// pointed back to it.
	link, cancelBy := "", "the link you got when you booked"
	if raw := helpers.OpenLinkSecret(b.CancelSealed, b.CancelHash); raw != "" {
		link, cancelBy = cancelURL(raw), "the button above"
	}
	// The guest's own move by their link reads as theirs (gcal-7 H2): the
	// same mail and invite, in their words.
	title, footer := host+" moved your meeting", "If the new time doesn't suit you, cancel it with "+cancelBy+"."
	if guestMoved {
		title, footer = "You moved your meeting", "You moved it with your booking's link, which still moves or cancels it."
	}
	tellGuest(ctx, guestMail{
		to: b.GuestEmail, name: b.GuestName,
		subject:  fmt.Sprintf("Moved: %s with %s", p.Title, host),
		title:    title,
		subtitle: p.Title,
		body:     "Now " + FormatWhen(b.StartsAt, b.EndsAt, zone) + ". It was " + FormatWhen(wasStart, wasEnd, zone) + ".",
		ctaText:  "Cancel this booking", ctaURL: link,
		footer: footer + " If it's in your calendar, the update attached moves it.",
		invite: bookingInvite(inviteRequest, b, p.Title, host, false, time.Now()),
	})
}

// markBookedEvents is GetEventsList's last step: the reader's own events that
// a guest booked, still to come, say who booked them, through which page, and
// whether the guest would be told of a change, so the calendar can ask before
// one is deleted or moved. One query an answer, and only for the reader's own.
func markBookedEvents(ctx context.Context, reader *model.UserInfo, events []*dgraphStruct.DgraphEvent) {
	if reader == nil || reader.UserDgraphInfo.Uuid == "" || len(events) == 0 {
		return
	}
	mine := map[string]*dgraphStruct.DgraphEvent{}
	for _, e := range events {
		if e != nil && e.CreatedBy != nil && e.CreatedBy.Uuid == reader.UserDgraphInfo.Uuid {
			mine[e.Uuid] = e
		}
	}
	for id, b := range bookingsFor(ctx, reader, len(mine)) {
		if e := mine[id]; e != nil {
			e.Booking = b
		}
	}
}

// bookingsOf is what the calendar's API says of the reader's own events that
// a guest booked, by event id, as markBookedEvents says it.
func bookingsOf(ctx context.Context, reader *model.UserInfo, events []*models.Event) map[string]*dgraphStruct.EventBooking {
	mine := 0
	for _, e := range events {
		if e.CreatedBy == personOf(reader) {
			mine++
		}
	}
	return bookingsFor(ctx, reader, mine)
}

// upcomingBookings is the bookings still to come that someone organises (a
// round-robin booking's host, any other's page owner); a seam for tests.
var upcomingBookings = bookingModel.UpcomingBookedEvents

// bookingsFor is the reader's upcoming booked events, by event id: one query,
// and none when they have no events of their own in the answer (mine). A
// round-robin host's are theirs: the event is on their calendar alone.
func bookingsFor(ctx context.Context, reader *model.UserInfo, mine int) map[string]*dgraphStruct.EventBooking {
	out := map[string]*dgraphStruct.EventBooking{}
	if reader == nil || mine == 0 {
		return out
	}
	organiser, err := uuid.Parse(reader.UserDgraphInfo.Uuid)
	if err != nil {
		return out
	}
	booked, err := upcomingBookings(organiser, time.Now())
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Calendar/markBookedEvents err: %+v", err)
		return out
	}
	if len(booked) == 0 {
		return out
	}
	told := outsidersMailed() // what tellGuest decides at a change
	for _, b := range booked {
		out[b.EventUUID.String()] = &dgraphStruct.EventBooking{GuestName: b.GuestName, PageTitle: b.PageTitle, GuestTold: told}
	}
	return out
}
