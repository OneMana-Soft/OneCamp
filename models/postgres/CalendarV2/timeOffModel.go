package models

import (
	"context"
	"database/sql"

	calendarV2Domain "github.com/akashc777/OneCamp/domain/CalendarV2"
	"github.com/google/uuid"
)

// KindSpansOf is person's own events of kind that could touch w, by their
// times and rules alone (calendarV2Domain.KindSpansOf), for the caller to
// expand: single events and series, the earliest first, at most limit, then
// those series' overrides near w, trashed and cancelled ones too. One query.
// Each row holds its id, kind, times, zone, rule, exceptions, series,
// instance, status and trash time; never a title or notes.
func KindSpansOf(ctx context.Context, db DB, person uuid.UUID, kind string, w Window, limit int) ([]*Event, error) {
	return queryRows(ctx, db, "KindSpansOf", calendarV2Domain.KindSpansOf, func(r *sql.Rows) (*Event, error) {
		e := &Event{}
		var start, end, until, rid, deleted sql.NullTime
		var startDate, endDate sql.NullString
		var series uuid.NullUUID
		var exdates, rdates []byte
		if err := r.Scan(&e.ID, &e.Kind, &start, &end, &startDate, &endDate, &e.TZ,
			&e.RRule, &until, &series, &rid, &exdates, &rdates, &e.Status, &deleted); err != nil {
			return nil, err
		}
		e.StartAt, e.EndAt, e.UntilAt, e.RecurrenceID, e.DeletedAt = utcOrNil(start), utcOrNil(end), utcOrNil(until), utcOrNil(rid), utcOrNil(deleted)
		e.StartDate, e.EndDate = startDate.String, endDate.String
		if series.Valid {
			id := series.UUID
			e.SeriesID = &id
		}
		var err error
		if e.Exdates, err = timesOf(exdates); err != nil {
			return nil, err
		}
		if e.Rdates, err = timesOf(rdates); err != nil {
			return nil, err
		}
		return e, nil
	}, person, w.From, w.To, w.FromDate, w.ToDate, limit, kind)
}
