package httpx

import (
	"net/http/httptest"
	"testing"
	"time"

	userModel "github.com/akashc777/OneCamp/models/postgres/User"
)

// Only the demo's shared visitor, only on the demo, meets the lock, and
// nobody else's request reads when the thing was made.
func TestDemoSharingLockIsTheVisitorsAlone(t *testing.T) {
	t.Setenv("DEMO_USER_EMAIL", "visitor@demo.example")
	for _, c := range []struct {
		name, demo, email string
	}{{"a member on the demo", "true", "member@demo.example"}, {"the visitor's address off the demo", "", "visitor@demo.example"}} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("DEMO_MODE", c.demo)
			var user userModel.UserInfo
			user.UserPostgresInfo.EmailID = c.email
			read := false
			created := func() *time.Time { read = true; return nil }
			w := httptest.NewRecorder()
			if RefuseDemoSharing(w, user, created) || DemoKeepsSharing(user, created) {
				t.Errorf("the lock kept it from %s", c.name)
			}
			if read || w.Code != 200 || w.Body.Len() != 0 {
				t.Errorf("read=%v, answered %d %q: want no read and no answer", read, w.Code, w.Body.String())
			}
		})
	}
}
