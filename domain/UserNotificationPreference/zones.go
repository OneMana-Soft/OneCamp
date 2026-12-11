package domain

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/models/pgexec"
)

// zonesOfQuery is each of the people's time zone ($1, user ids), for those who
// have one: the zone they keep as a person preference ("zone", migration 517:
// "One zone for a person"; the calendar's working-hours card sets it), else
// their quiet hours' zone, which is where that preference started. One
// statement for any number of people; users_notification_preferences has at
// most one row a person (user_id is unique), person_preferences one a key.
const zonesOfQuery = `SELECT u.id::text, COALESCE(NULLIF(z.value #>> '{}', ''), NULLIF(n.quiet_hours_tz, ''))
	  FROM unnest($1::uuid[]) AS u(id)
	  LEFT JOIN person_preferences z ON z.user_id = u.id AND z.key = 'zone' AND jsonb_typeof(z.value) = 'string'
	  LEFT JOIN users_notification_preferences n ON n.user_id = u.id
	 WHERE COALESCE(NULLIF(z.value #>> '{}', ''), NULLIF(n.quiet_hours_tz, '')) IS NOT NULL`

// ZonesOf is the time zone (an IANA name) each of the people (user ids) keeps,
// by lower-cased id, for those who keep one: their person preference "zone",
// else their quiet hours' zone (zonesOfQuery). The one read of a person's zone
// for the "@" list's "23:40 for Jonas", the nudge pass's overdue days and an
// import's stated days. The quiet hours themselves read their own column.
func ZonesOf(ctx context.Context, userIDs []string) (map[string]string, error) {
	ids := wellFormedIDs(userIDs)
	if len(ids) == 0 {
		return map[string]string{}, nil
	}
	// A uuid's text is lower case, so the answer is keyed by lower-cased id.
	return pgexec.Pairs[string, string](ctx, zonesOfQuery, pgexec.Array(ids))
}

// wellFormedIDs is the uuids among ids, each once; one that isn't a uuid is
// skipped rather than failing the read for everyone else. Pure.
func wellFormedIDs(ids []string) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ids))
	seen := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		u, err := uuid.Parse(strings.TrimSpace(id))
		if err != nil || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	return out
}
