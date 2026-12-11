package httpx

import (
	"net/http"
	"time"

	demoGuard "github.com/akashc777/OneCamp/business/DemoGuard"
	"github.com/akashc777/OneCamp/helpers"
	userModel "github.com/akashc777/OneCamp/models/postgres/User"
)

// DemoKeepsSharing says whether the demo keeps who can open something from
// the person: they are its shared visitor and it is one of the demo's own
// (business/DemoGuard), made when created says. created is asked only for the
// visitor, so nobody else pays for its read; nil counts as the demo's.
func DemoKeepsSharing(user userModel.UserInfo, created func() *time.Time) bool {
	email := user.UserPostgresInfo.EmailID
	return helpers.IsDemoVisitor(email) && demoGuard.KeepsFromVisitor(email, created())
}

// RefuseDemoSharing answers 403 (code "demo", helpers.DemoSharingMsg) when the
// demo keeps the sharing from the person (DemoKeepsSharing), and reports
// whether it did: the one lock on who can open the demo's own docs and boards.
func RefuseDemoSharing(w http.ResponseWriter, user userModel.UserInfo, created func() *time.Time) bool {
	if !DemoKeepsSharing(user, created) {
		return false
	}
	helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"code": "demo", "msg": helpers.DemoSharingMsg})
	return true
}
