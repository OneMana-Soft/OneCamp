package router

import (
	eventController "github.com/akashc777/OneCamp/controllers/Calendar"
)

// mountCalendarTimeOff is V-1705 H1: a workspace admin sets someone's time
// off (/admin: VerifyAdminAuthOnlyPostgres; business/Calendar setTimeOffFor
// asks again, and refuses a token and an agent).
func mountCalendarTimeOff(rt calendarRouters) {
	rt.Admin.Post("/calendar/people/{userId}/time-off", eventController.SetTimeOffFor)
}
