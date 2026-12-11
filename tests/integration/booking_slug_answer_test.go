//go:build integration
// +build integration

package integration_test

// V-1492: renaming a booking page onto the address of one's own deleted page
// failed on the address's unique key with an untrue answer ("Another booking
// page already uses the address"), while no live page holds it. The key stays
// whole (making a page at that address revives the deleted one, by ON
// CONFLICT (slug)); the answer says whose address it is:
//   - the owner's own deleted page: named, with what to do;
//   - someone else's deleted page: taken, without naming it;
//   - a live page: today's answer.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestBookingSlugClashSaysWhoseAddressItIs$' -v

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestBookingSlugClashSaysWhoseAddressItIs(t *testing.T) {
	ctx := context.Background()
	calendarBusiness.ForgetBookingPagesForTest()
	t.Cleanup(calendarBusiness.ForgetBookingPagesForTest)
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	sam, kim := uuid.New(), uuid.New()
	for _, p := range []struct {
		id   uuid.UUID
		name string
	}{{sam, "sam"}, {kim, "kim"}} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username) VALUES ($1, $2, $3)`, p.id, p.name+"@acme.test", p.name); err != nil {
			t.Fatal(err)
		}
	}
	page := func(owner uuid.UUID, id, slug, title string) (string, error) {
		saved, err := calendarBusiness.SaveBookingPage(ctx, owner, calendarBusiness.PageInput{
			Id: id, Slug: slug, Title: title, DurationMinutes: 30, MaxDaysAhead: 30, Active: true,
			Hours: calendarBusiness.WorkingHours{Days: []int{1}, Start: "09:00", End: "17:00", TZ: "UTC"},
		})
		if err != nil {
			return "", err
		}
		return saved.Id.String(), nil
	}
	must := func(id string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := must(page(sam, "", "sam-old", "Old office hours"))
	oldID, _ := uuid.Parse(old)
	if ok, _, err := calendarBusiness.DeleteBookingPage(ctx, sam, oldID); !ok || err != nil {
		t.Fatalf("deleting sam's page: %v %v", ok, err)
	}
	fresh := must(page(sam, "", "sam-new", "New office hours"))
	kims := must(page(kim, "", "kim-page", "Kim's page"))

	clash := func(what string, err error, want string, never ...string) {
		t.Helper()
		if !errors.Is(err, helpers.ErrConflict) {
			t.Fatalf("%s: %v, want a 409", what, err)
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %q, want %q", what, err.Error(), want)
		}
		for _, n := range never {
			if strings.Contains(err.Error(), n) {
				t.Errorf("%s: %q names %q", what, err.Error(), n)
			}
		}
	}
	_, err := page(sam, fresh, "sam-old", "New office hours")
	clash("sam renaming onto his own deleted page's address", err,
		`That address belonged to your deleted page "Old office hours". Restore it, or choose another address.`)
	_, err = page(kim, kims, "sam-old", "Kim's page")
	clash("kim renaming onto sam's deleted page's address", err, "That address is taken", "Old office hours", "belonged")
	_, err = page(kim, "", "sam-old", "Kim's other page")
	clash("kim making a page at sam's deleted page's address", err, "That address is taken", "Old office hours", "belonged")
	_, err = page(kim, kims, "sam-new", "Kim's page")
	clash("kim renaming onto sam's live page's address", err, `Another booking page already uses the address "sam-new"`)
	// Sam making a page at his old address still gets that page back.
	if again := must(page(sam, "", "sam-old", "Old office hours again")); again != old {
		t.Errorf("sam's page at his old address is %s, want the deleted one %s back", again, old)
	}
}
