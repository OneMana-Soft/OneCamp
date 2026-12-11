package domain

import (
	"reflect"
	"testing"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// A profile save sends every field it shows, so a job title or hobbies sent
// empty is written empty on the person the upsert names; a field sent filled
// is the person's own set's, never emptied.
func TestAProfileSaveEmptiesTheFreeTextFieldsSentEmpty(t *testing.T) {
	for _, c := range []struct {
		name           string
		title, hobbies string
		want           map[string]any
	}{
		{"both emptied", "", "", map[string]any{"uid": "uid(user)", "user_job_title": "", "user_hobbies": ""}},
		{"title emptied", "", "Chess", map[string]any{"uid": "uid(user)", "user_job_title": ""}},
		{"hobbies emptied", "Designer", "", map[string]any{"uid": "uid(user)", "user_hobbies": ""}},
		{"both filled", "Designer", "Chess", nil},
	} {
		got := profileClears(&dgraphStruct.DgraphUser{Title: c.title, Hobbies: c.hobbies})
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: profileClears = %v, want %v", c.name, got, c.want)
		}
	}
}
