//go:build integration

package controllers

// A password reset or change finishes everything it says it did, or changes
// nothing and says so: the reset link is used once, and the person's other
// devices are signed out before the new password counts. Through the handlers
// (ResetPassword, ChangePassword), with Postgres and Redis real.
//
// Run: go test -tags=integration ./controllers/Auth/ -run 'TestAReset|TestAPassword|TestASignIn|TestASessionStore' -v

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/authcookie"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	passwordResetModels "github.com/akashc777/OneCamp/models/postgres/PasswordReset"
	models "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/models/redis/registry"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

const (
	oldPassword    = "the-old-password-1"
	newPassword    = "the-new-password-1"
	nothingChanged = "Nothing was changed. Try again in a moment."
	linkRefused    = "invalid or expired reset token"
)

// passwordWorld is one person with a password, a mailed reset link and two
// signed-in devices, phone and laptop.
type passwordWorld struct {
	t    *testing.T
	pg   *sql.DB
	user uuid.UUID
	link string
}

func newPasswordWorld(t *testing.T, ssoManaged bool) *passwordWorld {
	t.Helper()
	env := integration.ConnectServerPostgres(t)
	integration.SetupRedis(t)
	w := &passwordWorld{t: t, pg: env.PG, user: uuid.New(), link: "link-" + uuid.NewString()}
	hash, err := bcrypt.GenerateFromPassword([]byte(oldPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	method := "email"
	if ssoManaged {
		method = "saml"
	}
	w.sql(`INSERT INTO users (id, email_id, password_hash, is_sso_managed, signup_method, last_login_method, created_at, updated_at)
		VALUES ($1, 'maya@example.com', $2, $3, $4, $4, NOW(), NOW())`, w.user, string(hash), ssoManaged, method)
	if err := passwordResetModels.CreateResetToken(w.user, w.link, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	w.signIn("phone")
	w.signIn("laptop")
	return w
}

func (w *passwordWorld) sql(q string, args ...any) {
	w.t.Helper()
	if _, err := w.pg.Exec(q, args...); err != nil {
		w.t.Fatalf("%s: %v", q, err)
	}
}

// refuseWrites makes Postgres refuse every update of table, as a store error
// would, until the returned func is called.
func (w *passwordWorld) refuseWrites(table string) (allow func()) {
	w.t.Helper()
	w.sql(`CREATE OR REPLACE FUNCTION refuse_for_test() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'refused for the test'; END $$`)
	w.sql(fmt.Sprintf(`CREATE TRIGGER refuse_for_test BEFORE UPDATE ON %s FOR EACH ROW EXECUTE PROCEDURE refuse_for_test()`, table))
	return func() { w.sql(fmt.Sprintf(`DROP TRIGGER refuse_for_test ON %s`, table)) }
}

func (w *passwordWorld) signIn(device string) {
	w.t.Helper()
	key := registry.UserRefreshToken.Build(w.user.String(), device)
	if err := redisInit.RedisClient.Set(context.Background(), key, "refresh-"+device, time.Hour).Err(); err != nil {
		w.t.Fatal(err)
	}
}

func (w *passwordWorld) signedIn(device string) bool {
	w.t.Helper()
	key := registry.UserRefreshToken.Build(w.user.String(), device)
	n, err := redisInit.RedisClient.Exists(context.Background(), key).Result()
	if err != nil {
		w.t.Fatal(err)
	}
	return n == 1
}

func (w *passwordWorld) passwordIs(password string) bool {
	w.t.Helper()
	var hash string
	if err := w.pg.QueryRow(`SELECT password_hash FROM users WHERE id = $1`, w.user).Scan(&hash); err != nil {
		w.t.Fatal(err)
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func (w *passwordWorld) linkUsable() bool {
	token, err := passwordResetModels.GetValidResetToken(w.link)
	return err == nil && token != nil
}

func (w *passwordWorld) reset(password string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"token": w.link, "password": password})
	rec := httptest.NewRecorder()
	ResetPassword(rec, httptest.NewRequest(http.MethodPost, "/auth/reset-password", bytes.NewReader(body)))
	return rec
}

// change is POST /auth/change-password from device.
func (w *passwordWorld) change(device, current, next string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"current_password": current, "new_password": next})
	req := httptest.NewRequest(http.MethodPost, "/auth/change-password", bytes.NewReader(body))
	req.AddCookie(&http.Cookie{Name: authcookie.Device, Value: device})
	req.AddCookie(&http.Cookie{Name: authcookie.Name(authcookie.Device), Value: device})
	who := models.UserInfo{UserPostgresInfo: models.User{Id: w.user, EmailID: "maya@example.com"}}
	req = req.WithContext(context.WithValue(req.Context(), helpers.UserInfoContextKey, who))
	rec := httptest.NewRecorder()
	ChangePassword(rec, req)
	return rec
}

func wantAnswer(t *testing.T, rec *httptest.ResponseRecorder, code int, msg string) {
	t.Helper()
	var body struct {
		Msg string `json:"msg"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != code || (msg != "" && body.Msg != msg) {
		t.Errorf("answered %d %q, want %d %q", rec.Code, body.Msg, code, msg)
	}
}

// swapSeam puts with in *seam until the returned func is called or the
// test ends.
func swapSeam[F any](t *testing.T, seam *F, with F) (restore func()) {
	prev := *seam
	*seam = with
	t.Cleanup(func() { *seam = prev })
	return func() { *seam = prev }
}

var errStoreAway = errors.New("the session store is away")

func TestAResetEndsEverySessionOrChangesNothing(t *testing.T) {
	w := newPasswordWorld(t, false)
	restore := swapSeam(t, &endAllSessions, func(context.Context, string) error { return errStoreAway })
	wantAnswer(t, w.reset(newPassword), http.StatusServiceUnavailable, nothingChanged)
	restore()
	if !w.passwordIs(oldPassword) {
		t.Error("the password changed although the other devices were not signed out")
	}
	if !w.linkUsable() {
		t.Error("the link was used up by a reset that changed nothing")
	}

	// The same request again, with the store back, goes through.
	wantAnswer(t, w.reset(newPassword), http.StatusOK, "")
	if !w.passwordIs(newPassword) || w.linkUsable() || w.signedIn("phone") || w.signedIn("laptop") {
		t.Errorf("after the retry: new password %v, link usable %v, phone %v, laptop %v; want true, false, false, false",
			w.passwordIs(newPassword), w.linkUsable(), w.signedIn("phone"), w.signedIn("laptop"))
	}
}

func TestAPasswordChangeEndsOtherDevicesOrSaysSo(t *testing.T) {
	w := newPasswordWorld(t, false)
	restore := swapSeam(t, &endOtherSessions, func(context.Context, string, string) error { return errStoreAway })
	wantAnswer(t, w.change("laptop", oldPassword, newPassword), http.StatusServiceUnavailable, nothingChanged)
	restore()
	if !w.passwordIs(oldPassword) {
		t.Error("the password changed although the other devices were not signed out")
	}

	wantAnswer(t, w.change("laptop", oldPassword, newPassword), http.StatusOK, "")
	if !w.passwordIs(newPassword) || w.signedIn("phone") || !w.signedIn("laptop") {
		t.Errorf("after the retry: new password %v, phone %v, laptop %v; want true, false, true",
			w.passwordIs(newPassword), w.signedIn("phone"), w.signedIn("laptop"))
	}
}

func TestAPasswordChangeTheDatabaseRefusesChangesNothing(t *testing.T) {
	w := newPasswordWorld(t, false)
	allow := w.refuseWrites("users")
	wantAnswer(t, w.change("laptop", oldPassword, newPassword), http.StatusServiceUnavailable, nothingChanged)
	allow()
	if !w.passwordIs(oldPassword) || !w.signedIn("phone") {
		t.Errorf("old password %v, phone signed in %v; want both true", w.passwordIs(oldPassword), w.signedIn("phone"))
	}
	wantAnswer(t, w.change("laptop", oldPassword, newPassword), http.StatusOK, "")
}

// The link is used up before anything else is written: a link Postgres won't
// mark used changes no password, not even inside a transaction rolled back.
// A sequence counts the writes to users, and a sequence never rolls back.
func TestAResetLinkThatCannotBeUsedUpChangesNothing(t *testing.T) {
	w := newPasswordWorld(t, false)
	w.sql(`CREATE SEQUENCE password_writes`)
	w.sql(`CREATE FUNCTION count_password_write() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM nextval('password_writes'); RETURN NEW; END $$`)
	w.sql(`CREATE TRIGGER count_password_write BEFORE UPDATE ON users FOR EACH ROW EXECUTE PROCEDURE count_password_write()`)
	allow := w.refuseWrites("password_reset_tokens")
	wantAnswer(t, w.reset(newPassword), http.StatusServiceUnavailable, nothingChanged)
	allow()
	var written bool
	if err := w.pg.QueryRow(`SELECT is_called FROM password_writes`).Scan(&written); err != nil {
		t.Fatal(err)
	}
	if written || !w.passwordIs(oldPassword) || !w.linkUsable() {
		t.Errorf("users written %v, old password %v, link usable %v; want false, true, true",
			written, w.passwordIs(oldPassword), w.linkUsable())
	}
	wantAnswer(t, w.reset(newPassword), http.StatusOK, "")
	if w.linkUsable() {
		t.Error("the link still works after the reset it made")
	}
}

func TestAResetLinkWorksOnce(t *testing.T) {
	w := newPasswordWorld(t, false)
	const racers = 6
	// Every racer has read the link as valid before any goes on.
	var read sync.WaitGroup
	read.Add(racers)
	look := validResetToken
	restore := swapSeam(t, &validResetToken, func(token string) (*passwordResetModels.PasswordResetToken, error) {
		found, err := look(token)
		read.Done()
		read.Wait()
		return found, err
	})
	codes := make([]int, racers)
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = w.reset(fmt.Sprintf("racer-%d-password", i)).Code
		}(i)
	}
	wg.Wait()
	restore()
	won := -1
	for i, code := range codes {
		switch {
		case code == http.StatusOK && won < 0:
			won = i
		case code == http.StatusOK:
			t.Errorf("racers %d and %d both reset the password with one link (codes %v)", won, i, codes)
		case code != http.StatusBadRequest:
			t.Errorf("racer %d answered %d, want 400 (codes %v)", i, code, codes)
		}
	}
	if won < 0 {
		t.Fatalf("no racer reset the password (codes %v)", codes)
	}
	if !w.passwordIs(fmt.Sprintf("racer-%d-password", won)) {
		t.Errorf("the password isn't the one racer %d set", won)
	}
	wantAnswer(t, w.reset(newPassword), http.StatusBadRequest, linkRefused)
}

// A sign-in with the old password can land between the sign-out and the
// new password's commit; the session it starts ends too.
func TestASignInWhileAResetCommitsIsEndedToo(t *testing.T) {
	w := newPasswordWorld(t, false)
	end := endAllSessions
	signedInMeanwhile := false
	swapSeam(t, &endAllSessions, func(ctx context.Context, userID string) error {
		err := end(ctx, userID)
		if !signedInMeanwhile {
			signedInMeanwhile = true
			w.signIn("tablet")
		}
		return err
	})
	wantAnswer(t, w.reset(newPassword), http.StatusOK, "")
	if w.signedIn("tablet") {
		t.Error("a session started while the reset committed is still signed in")
	}
}

// refuseSessionDeletes makes the session store answer reads and refuse
// deletes until the returned func is called: with no replica to copy them to,
// Redis refuses writes and still reads.
func (w *passwordWorld) refuseSessionDeletes() (allow func()) {
	w.t.Helper()
	ctx := context.Background()
	if err := redisInit.RedisClient.ConfigSet(ctx, "min-replicas-to-write", "1").Err(); err != nil {
		w.t.Fatal(err)
	}
	allow = func() {
		if err := redisInit.RedisClient.ConfigSet(ctx, "min-replicas-to-write", "0").Err(); err != nil {
			w.t.Error(err)
		}
	}
	w.t.Cleanup(allow)
	return allow
}

// A session store that answers but won't delete is a sign-out that failed.
func TestASessionStoreThatWontDeleteChangesNothing(t *testing.T) {
	w := newPasswordWorld(t, false)
	allow := w.refuseSessionDeletes()
	wantAnswer(t, w.reset(newPassword), http.StatusServiceUnavailable, nothingChanged)
	allow()
	if !w.passwordIs(oldPassword) || !w.linkUsable() || !w.signedIn("phone") {
		t.Errorf("old password %v, link usable %v, phone %v; want all true",
			w.passwordIs(oldPassword), w.linkUsable(), w.signedIn("phone"))
	}
	wantAnswer(t, w.reset(newPassword), http.StatusOK, "")
}

// The same for a password change: the old password still works and the other
// devices stay signed in until a retry signs them out.
func TestAChangeThroughASessionStoreThatWontDeleteChangesNothing(t *testing.T) {
	w := newPasswordWorld(t, false)
	allow := w.refuseSessionDeletes()
	wantAnswer(t, w.change("laptop", oldPassword, newPassword), http.StatusServiceUnavailable, nothingChanged)
	allow()
	if !w.passwordIs(oldPassword) || !w.signedIn("phone") || !w.signedIn("laptop") {
		t.Errorf("old password %v, phone %v, laptop %v; want all true",
			w.passwordIs(oldPassword), w.signedIn("phone"), w.signedIn("laptop"))
	}
	wantAnswer(t, w.change("laptop", oldPassword, newPassword), http.StatusOK, "")
	if !w.passwordIs(newPassword) || w.signedIn("phone") || !w.signedIn("laptop") {
		t.Errorf("after the retry: new password %v, phone %v, laptop %v; want true, false, true",
			w.passwordIs(newPassword), w.signedIn("phone"), w.signedIn("laptop"))
	}
}

// A link read as valid that expires before it is used changes nothing: the
// claim itself checks the expiry, not only the earlier read.
func TestAResetLinkThatExpiresBeforeItIsUsedChangesNothing(t *testing.T) {
	w := newPasswordWorld(t, false)
	look := validResetToken
	restore := swapSeam(t, &validResetToken, func(token string) (*passwordResetModels.PasswordResetToken, error) {
		found, err := look(token)
		if found != nil {
			w.sql(`UPDATE password_reset_tokens SET expires_at = NOW() - interval '1 minute' WHERE id = $1`, found.ID)
		}
		return found, err
	})
	wantAnswer(t, w.reset(newPassword), http.StatusBadRequest, linkRefused)
	restore()
	if !w.passwordIs(oldPassword) || w.linkUsable() || !w.signedIn("phone") {
		t.Errorf("old password %v, link usable %v, phone %v; want true, false, true",
			w.passwordIs(oldPassword), w.linkUsable(), w.signedIn("phone"))
	}
}

func TestAResetLinkForASingleSignOnAccountIsUsedUp(t *testing.T) {
	w := newPasswordWorld(t, true)
	wantAnswer(t, w.reset(newPassword), http.StatusForbidden, "")
	if w.linkUsable() || !w.passwordIs(oldPassword) {
		t.Errorf("link usable %v, old password %v; want false, true", w.linkUsable(), w.passwordIs(oldPassword))
	}
}
