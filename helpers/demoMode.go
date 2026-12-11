package helpers

import (
	"net/http"
	"os"
	"strings"
)

// DemoMode reports whether this server is the public demo (DEMO_MODE=true),
// where everyone signs in as the same shared visitor.
func DemoMode() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("DEMO_MODE")), "true")
}

// IsDemoVisitor reports whether email is the shared visitor account of the
// public demo (DEMO_USER_EMAIL on a DEMO_MODE server). Everyone who opens the
// demo signs in as that one account; the people who run the demo sign in as
// themselves and are not affected by anything keyed on this.
func IsDemoVisitor(email string) bool {
	visitor := strings.TrimSpace(os.Getenv("DEMO_USER_EMAIL"))
	return DemoMode() && visitor != "" && strings.EqualFold(strings.TrimSpace(email), visitor)
}

// DemoSignInMsg is why the demo keeps its sign-in as it is.
const DemoSignInMsg = "The demo is shared by everyone who opens it, so how it signs in stays as it is. " +
	"Install OneCamp free to set your own password, two-step sign-in and passkeys."

// DemoPersonalAccountMsg is why the demo refuses to connect a personal
// account, in words a visitor can act on.
const DemoPersonalAccountMsg = "The demo is shared by everyone who opens it, so it never connects anyone's own " +
	"Google, GitHub or Slack account: the next visitor would see it. Install OneCamp free to try this with yours."

// DemoDeviceTestMsg is why the demo sends no test notice.
const DemoDeviceTestMsg = "The demo is shared by everyone who opens it, so a test would reach every visitor's " +
	"devices. Install OneCamp free to test notifications on yours."

// DemoSeededMsg is why the demo keeps its own channels, projects, teams and
// docs from the shared visitor (business/DemoGuard).
const DemoSeededMsg = "Everyone who opens the demo shares this, so it can't be archived or deleted here. " +
	"Anything you make yourself, you can archive or delete."

// DemoSharingMsg is why the demo keeps who can open its own docs and boards,
// and their owners and locks, from its shared visitor (controllers/httpx).
const DemoSharingMsg = "Everyone who opens the demo shares this, so who can open it can't be changed here. " +
	"Anything you make yourself, you can share."

// DemoOutsideMsg is why the demo connects to nothing outside itself: no MCP
// server, no remote agent. Their tools act with whoever set them up's
// credentials, and everyone who opens the demo shares it.
const DemoOutsideMsg = "The demo is shared by everyone who opens it, so its agents don't connect to outside tools " +
	"or agents here. Install OneCamp free to connect your own."

// DemoGitHubMsg is why the demo writes nothing to GitHub: no branch, pull
// request, comment or change to an issue. It holds a real GitHub connection,
// and everyone who opens it shares it.
const DemoGitHubMsg = "The demo is shared by everyone who opens it, so it never changes anything on GitHub: " +
	"no branches, pull requests, comments or issue changes. Install OneCamp free to connect your own repositories."

// RefuseDemoVisitor answers 403 with code "demo" and msg when email is the
// demo's shared visitor, and reports whether it did. The one refusal behind
// every route the visitor may not use (middleware.notForDemoVisitor) and the
// handlers that refuse only part of a request.
func RefuseDemoVisitor(w http.ResponseWriter, email, msg string) bool {
	if !IsDemoVisitor(email) {
		return false
	}
	WriteJSON(w, http.StatusForbidden, Envolope{"code": "demo", "msg": msg})
	return true
}
