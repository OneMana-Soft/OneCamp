package router

// BH1-C1 (V-1485, V-1496, V-1497): a nil Go slice inside a struct went out as
// JSON null, because WriteJSON's empty-list pass walked map envelopes only. Each
// test builds an answer exactly as its producer does on its zero-row branch
// (cited), writes it with helpers.WriteJSON as the handler does, and reads the
// list back as []. The producers are unchanged: WriteJSON closes them all.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	aiAgentBusiness "github.com/akashc777/OneCamp/business/AIAgent"
	chatBusiness "github.com/akashc777/OneCamp/business/Chat"
	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	planBusiness "github.com/akashc777/OneCamp/business/ProjectPlan"
	slaBusiness "github.com/akashc777/OneCamp/business/SLA"
	"github.com/akashc777/OneCamp/helpers"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
)

// onTheWire is data as WriteJSON puts it on the wire, read back.
func onTheWire(t *testing.T, data interface{}) map[string]interface{} {
	t.Helper()
	rec := httptest.NewRecorder()
	helpers.WriteJSON(rec, http.StatusOK, data)
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("the answer isn't JSON: %v\n%s", err, rec.Body.String())
	}
	return out
}

// wantEmptyListAt: path ("data.editing.people", "data.rules.0.labels") in out
// is [].
func wantEmptyListAt(t *testing.T, out map[string]interface{}, path string) {
	t.Helper()
	var v interface{} = out
	for _, k := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]interface{}:
			var ok bool
			if v, ok = x[k]; !ok {
				t.Fatalf("%s: %q isn't in the answer", path, k)
			}
		case []interface{}:
			i, err := strconv.Atoi(k)
			if err != nil || i >= len(x) {
				t.Fatalf("%s: no item %q in the answer", path, k)
			}
			v = x[i]
		default:
			t.Fatalf("%s: %q is under a %T", path, k, v)
		}
	}
	if l, isList := v.([]interface{}); !isList || len(l) != 0 {
		t.Errorf("%s = %#v on the wire, want []", path, v)
	}
}

// V-1459: liveEditors (models/postgres/DataTable/editAccess.go) answered nil
// for a table nobody is chosen to edit; GET /tables/{id} sends it, and the web
// reads it with .map (components/table/WhoCanEdit.tsx).
func TestATableNobodyIsChosenToEditAnswersItsPeopleAsAnEmptyList(t *testing.T) {
	b := &tableBusiness.TableBundle{Editing: &tableModel.EditAccess{General: "edit", Editors: nil}}
	wantEmptyListAt(t, onTheWire(t, helpers.Envolope{"data": b}), "data.editing.people")
}

// V-1496: an empty table. ListRows (models/postgres/DataTable/dataTableModel.go,
// `var out []*Row` + append) reads no row, and loadBundle puts it in the bundle
// as is; every new table opens this way. Views too for a reader with none
// (ListViews, same shape). The web's placeHeld returned early on rows: null.
func TestAnEmptyTableAnswersItsRowsAndViewsAsEmptyLists(t *testing.T) {
	b := &tableBusiness.TableBundle{
		Table:  &tableModel.DataTable{Id: uuid.New(), Name: "Launch budget", Visibility: "workspace"},
		Fields: []*tableModel.Field{{Id: uuid.New(), Name: "Name", Type: "text", Config: "{}", Primary: true}},
	}
	out := onTheWire(t, helpers.Envolope{"data": b})
	wantEmptyListAt(t, out, "data.rows")
	wantEmptyListAt(t, out, "data.views")
}

// A project that never saved an SLA rule reads the defaults (business/SLA
// timer.go Defaults), whose literals leave Labels, TypeIDs and Sources out;
// GET /project/{id}/sla answers them.
func TestDefaultSLARulesAnswerTheirListsAsEmptyLists(t *testing.T) {
	v := slaBusiness.View{Rules: slaBusiness.Defaults(uuid.New()), Defaults: true}
	out := onTheWire(t, helpers.Envolope{"data": v})
	wantEmptyListAt(t, out, "data.rules.0.labels")
	wantEmptyListAt(t, out, "data.rules.0.type_ids")
	wantEmptyListAt(t, out, "data.rules.0.sources")
}

// A workspace with no statuses or labels of its own: the plan registry's
// readers are pgexec.Query, nil for no row (models/postgres/ProjectPlan), and
// ReadRegistry puts them in as is (business/ProjectPlan/plan.go).
func TestAPlanRegistryWithNoStatusesOrLabelsAnswersEmptyLists(t *testing.T) {
	r := planBusiness.Registry{Categories: planBusiness.Categories, Colors: []string{"slate"}}
	out := onTheWire(t, helpers.Envolope{"data": r})
	wantEmptyListAt(t, out, "data.statuses")
	wantEmptyListAt(t, out, "data.labels")
}

// V-1497: "Run all" on an agent with no active test: RunSuite
// (business/AIAgent/agentEval.go) appends to a nil Scenarios for each active
// one; the web read res.scenarios.forEach.
func TestASuiteRunOfNoTestAnswersItsScenariosAsAnEmptyList(t *testing.T) {
	r := &aiAgentBusiness.SuiteRunResult{AgentId: uuid.New()}
	wantEmptyListAt(t, onTheWire(t, helpers.Envolope{"data": r}), "data.scenarios")
}

// A person with no DMs on the paged list: domain DMPage answers nil, nil when
// the user has no user_dms (domain/Chat/dmList.go), and GetUserChatListPage
// carries it through.
func TestAPersonWithNoDMsAnswersAnEmptyList(t *testing.T) {
	p := chatBusiness.DMListPage{UserUUID: uuid.NewString()}
	wantEmptyListAt(t, onTheWire(t, helpers.Envolope{"data": p}), "data.user_dms")
}

// An agent run that called no tool: parseRunTranscript
// (business/AIAgent/agentActivity.go) appends to a nil result.
func TestAnAgentRunWithNoToolAnswersAnEmptyList(t *testing.T) {
	items := []aiAgentBusiness.AgentActivityItem{{RunID: uuid.NewString(), Status: "succeeded"}}
	wantEmptyListAt(t, onTheWire(t, helpers.Envolope{"data": items}), "data.0.tools_used")
}
