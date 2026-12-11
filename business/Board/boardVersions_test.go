package business

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/akashc777/OneCamp/business/Board/scene"
)

// TestACopiedVersionCarriesNoHeldWords: a version restored into a copy keeps
// the notes everyone sees, and of a note held in private mode (miro-25)
// nothing: not the held note, not what is bound to it, not its words, even
// were a stored version ever to hold them. Its comments, votes and
// protection stay with the board it came from; its look and its notes'
// makers come along.
func TestACopiedVersionCarriesNoHeldWords(t *testing.T) {
	open := scene.Base("open", "rectangle", 0, 0, 200, 200, 1)
	open["customData"] = map[string]any{"kind": "note"}
	openText := scene.Base("open-text", "text", 10, 10, 180, 40, 1)
	openText["text"], openText["containerId"] = "Ship it", "open"
	held := scene.Base("held", "rectangle", 300, 0, 200, 200, 1)
	held["locked"] = true
	held["customData"] = map[string]any{"kind": "note", "privateBy": "u-sam", "privateName": "Sam"}
	heldText := scene.Base("held-text", "text", 310, 10, 180, 40, 1)
	heldText["text"], heldText["containerId"] = "Secret plan", "held"
	gone := scene.Base("gone", "ellipse", 0, 300, 50, 50, 1)
	gone["isDeleted"] = true
	elements := []scene.Element{open, openText, held, heldText, gone}
	scene.Index(elements)
	version, _, err := scene.State(7, elements, []scene.File{{ID: "f1", ObjectUUID: "obj-1", MimeType: "image/png"}},
		map[string]any{"style": "clean"},
		scene.NoteAuthors(map[string]scene.Maker{"open": {ID: "u-ada", Name: "Ada"}, "held": {ID: "u-sam", Name: "Sam"}}),
		scene.Root{Name: "comments", Entries: []scene.Entry{{Key: "c1", Value: map[string]any{"authorName": "Ada"}}}},
		scene.Root{Name: "protected", Entries: []scene.Entry{{Key: "open", Value: true}}},
	)
	if err != nil {
		t.Fatal(err)
	}

	copied, live, err := versionCopy(9, version, nil)
	if err != nil {
		t.Fatal(err)
	}
	roots, err := scene.StateRoots(copied)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for id := range roots["elements"] {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if strings.Join(ids, ",") != "open,open-text" || live != 2 {
		t.Errorf("the copy holds %v (%d showing), want the open note and its words alone", ids, live)
	}
	all, _ := json.Marshal(roots)
	if strings.Contains(string(all), "Secret plan") || strings.Contains(string(all), "privateBy") {
		t.Errorf("a held note reached the copy: %s", all)
	}
	for _, root := range []string{"comments", "protected"} {
		if len(roots[root]) > 0 {
			t.Errorf("the copy carries the board's %s: %v", root, roots[root])
		}
	}
	if roots["boardMeta"]["style"] != "clean" || len(roots["files"]) != 1 {
		t.Errorf("the copy lost the version's look or its files: %v %v", roots["boardMeta"], roots["files"])
	}
	if a, ok := roots["noteAuthors"]["open"].(map[string]any); !ok || a["name"] != "Ada" || roots["noteAuthors"]["held"] != nil {
		t.Errorf("the copy's note makers: %v, want Ada's open note alone", roots["noteAuthors"])
	}
}

// TestAVersionShowsItsElementsInStackingOrder: a preview draws a version's
// elements as Excalidraw stacks them (scene.StackedBefore: fractional index,
// ties and elements without one by id), never a deleted one.
func TestAVersionShowsItsElementsInStackingOrder(t *testing.T) {
	roots := map[string]map[string]any{"elements": {
		"top":  map[string]any{"id": "top", "index": "a3"},
		"b":    map[string]any{"id": "b", "index": "a1"},
		"a":    map[string]any{"id": "a", "index": "a1"},
		"gone": map[string]any{"id": "gone", "index": "a0", "isDeleted": true},
		"bare": map[string]any{"id": "bare"},
	}}
	var got []string
	for _, el := range shownElements(roots, nil) {
		got = append(got, el["id"].(string))
	}
	if strings.Join(got, ",") != "bare,a,b,top" {
		t.Errorf("a version's elements stack as %v, want [bare a b top]", got)
	}
}
