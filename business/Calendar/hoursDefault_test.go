package Calendar

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	weekHours "github.com/akashc777/OneCamp/business/WeekHours"
	"github.com/google/uuid"
)

// V-1698 (G2 b): working hours a person keeps that can't be used as a pair
// (from 20:00 to an end that is no time of day) are the default hours, Monday
// to Friday 09:00 to 18:00 in the person's own zone, never no hours (any
// time): every slot found over them is inside the defaults.
func TestStoredHoursThatCantBeUsedAreTheDefaultHours(t *testing.T) {
	ist := zone(t, "Asia/Kolkata")
	asker := uuid.New()
	prev := preferencesOf
	t.Cleanup(func() { preferencesOf = prev })
	kept := map[string]json.RawMessage{
		PrefWorkingHours: json.RawMessage(`{"1":[{"start":"20:00","end":"30:00"}],"2":[{"start":"20:00","end":"30:00"}],"3":[{"start":"20:00","end":"30:00"}],"4":[{"start":"20:00","end":"30:00"}],"5":[{"start":"20:00","end":"30:00"}]}`),
		"zone":           json.RawMessage(`"Asia/Kolkata"`),
	}
	preferencesOf = func(_ context.Context, people []uuid.UUID, name string) (map[uuid.UUID]json.RawMessage, error) {
		out := map[uuid.UUID]json.RawMessage{}
		for _, p := range people {
			if p == asker {
				out[p] = kept[name]
			}
		}
		return out, nil
	}
	got, err := HoursOf(context.Background(), []uuid.UUID{asker})
	if err != nil {
		t.Fatalf("reading the asker's hours: %v", err)
	}
	h, ok := got[asker]
	if !ok {
		t.Fatalf("the asker keeps no hours, so is searched at any hour; want the default hours")
	}
	now := time.Now().In(ist)
	slots := FreeSlots(nil, now, now.AddDate(0, 0, 14), h, SlotRules{Duration: 30 * time.Minute})
	if len(slots) == 0 {
		t.Fatalf("no slots over the asker's hours %+v, want slots in the default hours", h)
	}
	for _, s := range slots {
		st, en := s.Start.In(ist), s.End.In(ist)
		day := time.Date(st.Year(), st.Month(), st.Day(), 0, 0, 0, 0, ist)
		in := st.Weekday() >= time.Monday && st.Weekday() <= time.Friday &&
			!st.Before(day.Add(9*time.Hour)) && !en.After(day.Add(18*time.Hour))
		if !in {
			t.Errorf("a slot %s to %s where the asker is: outside Monday to Friday, 09:00 to 18:00", st.Format("Mon 2 Jan 15:04"), en.Format("15:04"))
		}
	}
}

// V-1698 (I, engine side): the read that turns saved hours that can't be
// used into the default hours says so (HoursKeptInvalid), and says a
// person's own usable hours are theirs (HoursKept), in the same two reads:
// "Find a better time" words the asker's hours from it alone.
func TestKeptHoursSayWhetherTheyAreTheDefaultHours(t *testing.T) {
	asker, guest := uuid.New(), uuid.New()
	prev := preferencesOf
	t.Cleanup(func() { preferencesOf = prev })
	weeks := map[uuid.UUID]json.RawMessage{
		asker: json.RawMessage(`{"1":[{"start":"20:00","end":"30:00"}],"2":[{"start":"20:00","end":"30:00"}]}`),
		guest: json.RawMessage(`{"1":[{"start":"10:00","end":"16:00"}],"2":[{"start":"10:00","end":"16:00"}]}`),
	}
	reads := 0
	preferencesOf = func(_ context.Context, people []uuid.UUID, name string) (map[uuid.UUID]json.RawMessage, error) {
		reads++
		out := map[uuid.UUID]json.RawMessage{}
		for _, p := range people {
			if name == PrefWorkingHours {
				out[p] = weeks[p]
			} else {
				out[p] = json.RawMessage(`"Asia/Kolkata"`)
			}
		}
		return out, nil
	}
	got, err := KeptHoursOf(context.Background(), []uuid.UUID{asker, guest})
	if err != nil {
		t.Fatalf("reading the hours: %v", err)
	}
	if reads != 2 {
		t.Errorf("%d reads of saved preferences, want 2", reads)
	}
	if h := got[asker]; h.Source != HoursKeptInvalid || !reflect.DeepEqual(h.Hours, weekHours.Default("Asia/Kolkata")) {
		t.Errorf("saved hours that can't be used read as %+v, want the default hours in their zone, from HoursKeptInvalid", h)
	}
	ownWeek := map[string][]Span{"1": {{Start: "10:00", End: "16:00"}}, "2": {{Start: "10:00", End: "16:00"}}}
	if h := got[guest]; h.Source != HoursKept || !reflect.DeepEqual(h.Hours, WorkingHours{TZ: "Asia/Kolkata", Week: ownWeek}) {
		t.Errorf("saved hours read as %+v, want their own, from HoursKept", h)
	}
}

// V-1698 (K, F3): saved hours in a zone this server can't load (a stored
// zone name no tz database holds) are HoursKeptInvalid with no hours, as
// there is no zone of theirs to put the default hours in: the Availability
// Engine puts them in the request's zone. HoursOf, which has no request
// zone, leaves that person with none, as it did.
func TestSavedHoursInAZoneThisServerCantLoadSaySo(t *testing.T) {
	person := uuid.New()
	prev := preferencesOf
	t.Cleanup(func() { preferencesOf = prev })
	preferencesOf = func(_ context.Context, people []uuid.UUID, name string) (map[uuid.UUID]json.RawMessage, error) {
		out := map[uuid.UUID]json.RawMessage{}
		for _, p := range people {
			if name == PrefWorkingHours {
				out[p] = json.RawMessage(`{"1":[{"start":"10:00","end":"16:00"}]}`)
			} else {
				out[p] = json.RawMessage(`"Nowhere/Atlantis"`)
			}
		}
		return out, nil
	}
	kept, err := KeptHoursOf(context.Background(), []uuid.UUID{person})
	if err != nil {
		t.Fatalf("reading the hours: %v", err)
	}
	if h, ok := kept[person]; !ok || !reflect.DeepEqual(h, SearchedHours{Source: HoursKeptInvalid}) {
		t.Errorf("saved hours in a zone this server can't load read as %+v (read: %v), want HoursKeptInvalid with no hours", h, ok)
	}
	hours, err := HoursOf(context.Background(), []uuid.UUID{person})
	if err != nil {
		t.Fatalf("reading the hours: %v", err)
	}
	if h, ok := hours[person]; ok {
		t.Errorf("HoursOf gives saved hours in a zone this server can't load as %+v, want none", h)
	}
}
