package helpers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

type emptyListView struct {
	Name  string   `json:"name"`
	Tasks []string `json:"tasks"`
}

// V-52, V-1485: what an answer says for each kind of "none".
func TestEmptyListsInResponseAnswersANilListAsEmpty(t *testing.T) {
	var nilViews []emptyListView
	var nilByProject map[string][]emptyListView
	var nilPointer *emptyListView
	cases := []struct {
		name string
		data interface{}
		want string
	}{
		{"a nil slice in an envelope", Envolope{"data": nilViews}, `{"data":[]}`},
		{"a nil slice in a nested envelope", Envolope{"data": Envolope{"milestones": nilViews, "can_manage": true}}, `{"data":{"can_manage":true,"milestones":[]}}`},
		{"a plain map envelope, nested", map[string]interface{}{"data": map[string]interface{}{"docs": []string(nil), "boards": []int(nil)}}, `{"data":{"boards":[],"docs":[]}}`},
		{"a nil map", Envolope{"by_project": nilByProject}, `{"by_project":{}}`},
		{"a nil []interface{}", Envolope{"items": []interface{}(nil)}, `{"items":[]}`},
		{"a list with items, as it was", Envolope{"data": []string{"a"}}, `{"data":["a"]}`},
		{"an empty list, as it was", Envolope{"data": []string{}}, `{"data":[]}`},
		{"an untyped nil: none of one thing", Envolope{"data": nil}, `{"data":null}`},
		{"a nil pointer", Envolope{"data": nilPointer}, `{"data":null}`},
		{"nil bytes", Envolope{"raw": []byte(nil)}, `{"raw":null}`},
		{"a nil RawMessage", Envolope{"raw": json.RawMessage(nil)}, `{"raw":null}`},
		{"a nil envelope inside", Envolope{"data": Envolope(nil)}, `{"data":null}`},
		// V-1485: a struct's own fields, which the walk once left alone.
		{"a struct's own nil field", Envolope{"data": emptyListView{Name: "Beta"}}, `{"data":{"name":"Beta","tasks":[]}}`},
		{"a struct behind a pointer", Envolope{"data": &emptyListView{Name: "Beta"}}, `{"data":{"name":"Beta","tasks":[]}}`},
		{"structs in a list", Envolope{"data": []emptyListView{{Name: "Beta"}}}, `{"data":[{"name":"Beta","tasks":[]}]}`},
		{"a struct answer whole", emptyListView{Name: "Beta"}, `{"name":"Beta","tasks":[]}`},
		{"a list answer whole", []string(nil), `[]`},
	}
	for _, c := range cases {
		got, err := json.Marshal(EmptyListsInResponse(c.data))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if string(got) != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestEmptyListsInResponseLeavesItsInputAsItWas(t *testing.T) {
	inner := Envolope{"tasks": []string(nil)}
	outer := Envolope{"data": inner, "msg": "ok"}
	_ = EmptyListsInResponse(outer)
	if outer["data"].(Envolope)["tasks"].([]string) != nil {
		t.Fatal("the caller's envelope was changed")
	}
	// Nothing to change: the same map back, not a copy.
	same := Envolope{"data": []string{"a"}}
	if got := EmptyListsInResponse(same).(Envolope); reflect.ValueOf(got).Pointer() != reflect.ValueOf(same).Pointer() {
		t.Fatal("an envelope with nothing to change was copied")
	}
	// A struct reached through a pointer is copied, never written to.
	view := &emptyListView{Name: "Beta"}
	_ = EmptyListsInResponse(Envolope{"data": view})
	if view.Tasks != nil {
		t.Fatal("the caller's struct was changed")
	}
	// Nothing to change in a pointer's struct: the same pointer back.
	full := &emptyListView{Name: "Beta", Tasks: []string{"a"}}
	if got := EmptyListsInResponse(full); got.(*emptyListView) != full {
		t.Fatal("a struct with nothing to change was copied")
	}
}

// Through the one writer every handler answers with.
func TestWriteJSONAnswersANilListAsEmpty(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteJSON(rec, http.StatusOK, Envolope{"msg": "ok", "data": Envolope{"views": []emptyListView(nil)}})
	var got struct {
		Data struct {
			Views json.RawMessage `json:"views"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v: %s", err, rec.Body.String())
	}
	if string(got.Data.Views) != "[]" {
		t.Fatalf("views went as %s, want []", got.Data.Views)
	}
}

type shapeLeaf struct {
	Tags []string `json:"tags"`
}

// EmbeddedShape is exported so json and the walk both reach its fields.
type EmbeddedShape struct {
	Notes []string `json:"notes"`
}

// hiddenShape's type isn't exported: json still writes its fields, but reflect
// can't set them, so the walk leaves them as they are.
type hiddenShape struct {
	Hidden []string `json:"hidden"`
}

// selfWritten and textWritten write themselves, and say whether they were
// handed a nil list: the walk must not reach in.
type selfWritten struct{ Items []string }

func (s selfWritten) MarshalJSON() ([]byte, error) {
	if s.Items == nil {
		return []byte(`"as it was"`), nil
	}
	return []byte(`"changed"`), nil
}

type textWritten []string

func (s textWritten) MarshalText() ([]byte, error) {
	if s == nil {
		return []byte("as it was"), nil
	}
	return []byte("changed"), nil
}

type shapeTree struct {
	Name string       `json:"name"`
	Kids []*shapeTree `json:"kids"`
}

type everyShape struct {
	EmbeddedShape
	hiddenShape
	Leaf    shapeLeaf              `json:"leaf"`
	LeafPtr *shapeLeaf             `json:"leaf_ptr"`
	NilPtr  *shapeLeaf             `json:"nil_ptr"`
	Leaves  []shapeLeaf            `json:"leaves"`
	ByName  map[string]shapeLeaf   `json:"by_name"`
	Pair    [2]shapeLeaf           `json:"pair"`
	Any     interface{}            `json:"any"`
	ListPtr *[]string              `json:"list_ptr"`
	Lists   [][]string             `json:"lists"`
	Counts  map[string]int         `json:"counts"`
	Meta    map[string]interface{} `json:"meta"`
	Env     Envolope               `json:"env"`
	Opt     []string               `json:"opt,omitempty"`
	Zero    []string               `json:"zero,omitzero"`
	Skip    []string               `json:"-"`
	Raw     json.RawMessage        `json:"raw"`
	Bin     []byte                 `json:"bin"`
	Self    selfWritten            `json:"self"`
	Text    textWritten            `json:"text"`
	Data    interface{}            `json:"data"`
	Tree    *shapeTree             `json:"tree"`
}

func everyShapeValue() everyShape {
	return everyShape{
		LeafPtr: &shapeLeaf{},
		Leaves:  []shapeLeaf{{}, {Tags: []string{"a"}}},
		ByName:  map[string]shapeLeaf{"x": {}},
		Any:     shapeLeaf{},
		ListPtr: new([]string),
		Lists:   [][]string{nil, {"b"}},
		Tree:    &shapeTree{Name: "root", Kids: []*shapeTree{{Name: "kid"}}},
	}
}

// BH1-C1 (V-1485): the walk closes every shape an answer takes, at any depth,
// leaves what it must, and never changes what it was handed.
func TestEmptyListsInResponseWalksEveryShape(t *testing.T) {
	in := everyShapeValue()
	before, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(EmptyListsInResponse(Envolope{"data": in}))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"data":{"notes":[],"hidden":null,"leaf":{"tags":[]},"leaf_ptr":{"tags":[]},"nil_ptr":null,` +
		`"leaves":[{"tags":[]},{"tags":["a"]}],"by_name":{"x":{"tags":[]}},"pair":[{"tags":[]},{"tags":[]}],` +
		`"any":{"tags":[]},"list_ptr":[],"lists":[[],["b"]],"counts":{},"meta":null,"env":null,` +
		`"raw":null,"bin":null,"self":"as it was","text":"as it was","data":null,` +
		`"tree":{"name":"root","kids":[{"name":"kid","kids":[]}]}}}`
	if string(got) != want {
		t.Errorf("walked:\n got %s\nwant %s", got, want)
	}
	if after, _ := json.Marshal(in); string(after) != string(before) {
		t.Errorf("the walk changed its input:\n%s\n%s", before, after)
	}
	if !reflect.DeepEqual(in, everyShapeValue()) {
		t.Error("the walk changed its input")
	}
}

// A value that refers to itself is left to json, which answers a cycle with
// an error; the walk must stop rather than overflow the stack.
func TestEmptyListsInResponseStopsOnACycle(t *testing.T) {
	type loop struct {
		Next *loop    `json:"next"`
		Tags []string `json:"tags"`
	}
	l := &loop{}
	l.Next = l
	_ = EmptyListsInResponse(Envolope{"data": l})
	if l.Tags != nil {
		t.Fatal("the walk changed its input")
	}
}

// tableRowLike is a row as a big answer carries thousands of: nothing in it can
// be a nil list on the wire.
type tableRowLike struct {
	ID    string          `json:"id"`
	At    time.Time       `json:"at"`
	Cells json.RawMessage `json:"cells"`
	Tags  []string        `json:"tags,omitempty"`
	Owner *string         `json:"owner"`
}

type treeNoLists struct {
	Name string         `json:"name"`
	Kids []*treeNoLists `json:"kids,omitempty"`
}

// The walk skips, by type, every value that can't hold a nil list below it, so
// a 3,000-row answer of such rows is not walked row by row (BH1-C1 bench).
func TestEmptyListsInResponseKnowsWhichTypesHoldNoList(t *testing.T) {
	for _, v := range []interface{}{tableRowLike{}, []*tableRowLike(nil), map[string]tableRowLike(nil), treeNoLists{}, selfWritten{}, []string(nil)} {
		if listInfoOf(reflect.TypeOf(v)).holds {
			t.Errorf("%T can't hold a nil list, but the walk would walk it", v)
		}
	}
	for _, v := range []interface{}{emptyListView{}, []*emptyListView(nil), shapeTree{}, Envolope(nil), [][]string(nil), (*[]string)(nil)} {
		if !listInfoOf(reflect.TypeOf(v)).holds {
			t.Errorf("%T can hold a nil list, but the walk would skip it", v)
		}
	}
}
