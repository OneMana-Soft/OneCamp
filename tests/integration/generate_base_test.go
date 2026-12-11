//go:build integration
// +build integration

package integration_test

// A base from a sentence (airtable-17, tables B15), on a stand-in model at
// OLLAMA_HOST: the tables the model drafts are made in a new base that is the
// asker's and private, each table private too, linked both ways, with the
// rows it wrote; nobody else opens any of it. Nobody signed in is refused
// before the model is asked; an answer that isn't linked tables, after its
// one retry, makes nothing; with the AI off, nothing is asked or made.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	baseBusiness "github.com/akashc777/OneCamp/business/Base"
	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/akashc777/OneCamp/tests/integration"
)

// draftingModel answers every chat with its answer, and counts the chats.
type draftingModel struct {
	mu     sync.Mutex
	answer string
	chats  int
}

func (m *draftingModel) say(answer string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answer, m.chats = answer, 0
}

func (m *draftingModel) asked() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.chats
}

func (m *draftingModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/chat":
		m.mu.Lock()
		m.chats++
		answer := m.answer
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"role": "assistant", "content": answer}, "done": true})
	case "/api/show":
		_ = json.NewEncoder(w).Encode(map[string]any{"capabilities": []string{"completion"}})
	default:
		http.NotFound(w, r)
	}
}

const draftedCRM = `{"name": "Sales", "icon": "💼", "description": "Deals and the companies they're with.",
 "tables": [
  {"name": "Deals", "fields": [
     {"name": "Deal", "type": "text"},
     {"name": "Stage", "type": "select", "options": ["Lead", "Won"]},
     {"name": "Value", "type": "number"},
     {"name": "Company", "type": "link", "to": "Companies"}],
   "rows": [
     {"Deal": "Pilot", "Stage": "Lead", "Value": 5000, "Company": ["Northwind"]},
     {"Deal": "Renewal", "Stage": "Won", "Value": 8000, "Company": ["lakeside"]}]},
  {"name": "Companies", "fields": [
     {"name": "Company", "type": "text"},
     {"name": "Site", "type": "url"}],
   "rows": [
     {"Company": "Northwind", "Site": "https://northwind.example.com"},
     {"Company": "Lakeside"}]},
  {"name": "Contacts", "fields": [
     {"name": "Name", "type": "text"},
     {"name": "Works at", "type": "link", "to": "Companies"}],
   "rows": [{"Name": "Tom", "Works at": ["Lakeside"]}]}
 ]}`

func TestAGeneratedBaseIsTheAskersPrivateBase(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	model := &draftingModel{}
	srv := httptest.NewServer(model)
	t.Cleanup(srv.Close)
	t.Setenv("OLLAMA_HOST", srv.URL)
	if _, err := env.PG.Exec(`UPDATE ai_settings SET enabled = true, rate_limit_per_min = 1000`); err != nil {
		t.Fatal(err)
	}
	if err := ai.InitAIService(); err != nil || !ai.GetService().IsEnabled() {
		t.Fatalf("the AI did not come up: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.PG.Exec(`UPDATE ai_settings SET enabled = false`)
		_ = ai.ReloadAIService(context.Background())
	})
	person := func(name string) tableBusiness.Actor {
		id := uuid.New()
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, name+"-"+id.String()[:8]+"@example.test", name+id.String()[:8], name); err != nil {
			t.Fatal(err)
		}
		return tableBusiness.Actor{UserID: id}
	}
	maya, sam := person("maya"), person("sam")
	basesOf := func(a tableBusiness.Actor) int {
		t.Helper()
		list, err := baseBusiness.List(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	before := basesOf(maya)

	// Nobody signed in is refused before the model is asked.
	model.say(draftedCRM)
	if _, err := baseBusiness.Generate(ctx, "A CRM", "", tableBusiness.Actor{}); err == nil {
		t.Fatal("nobody signed in generated a base")
	}
	if n := model.asked(); n != 0 {
		t.Fatalf("the model was asked %d times for nobody", n)
	}

	made, err := baseBusiness.Generate(ctx, "A CRM: deals, the companies they're with and the people there", "", maya)
	if err != nil {
		t.Fatal(err)
	}
	if made.Base.Visibility != "private" || !made.Base.Mine || made.Base.CreatedBy != maya.UserID || made.Base.Name != "Sales" {
		t.Fatalf("the base is %q, %s, mine %v, by %s", made.Base.Name, made.Base.Visibility, made.Base.Mine, made.Base.CreatedBy)
	}
	if len(made.Tables) < 2 || len(made.Tables) > 4 || made.Rows != 5 {
		t.Fatalf("the base holds %d tables and %d rows (notes %+v)", len(made.Tables), made.Rows, made.Notes)
	}
	home, err := baseBusiness.Get(ctx, made.Base.Id, maya)
	if err != nil {
		t.Fatal(err)
	}
	if len(home.TableList) != len(made.Tables) {
		t.Fatalf("Maya opens %d of the base's %d tables", len(home.TableList), len(made.Tables))
	}
	for _, tb := range home.TableList {
		if tb.Visibility != tableModel.VisibilityPrivate || tb.BaseID != made.Base.Id || tb.CreatedBy != maya.UserID {
			t.Fatalf("%s is %s, in base %s", tb.Name, tb.Visibility, tb.BaseID)
		}
	}

	// Linked both ways: Companies shows the deals and the contacts at it.
	companies := made.Tables["companies"]
	links := func(table uuid.UUID) int {
		t.Helper()
		fields, err := tableModel.ListFields(ctx, table)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, f := range fields {
			if f.Type == tableModel.FieldRelation {
				n++
			}
		}
		return n
	}
	if n := links(companies); n != 2 {
		t.Fatalf("Companies has %d links, not Deals' and Contacts'", n)
	}
	if links(made.Tables["deals"]) != 1 || links(made.Tables["contacts"]) != 1 {
		t.Fatal("Deals or Contacts lost its link")
	}
	b, err := tableBusiness.GetBundle(ctx, companies, maya)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(b)
	if !strings.Contains(string(raw), "Pilot") || !strings.Contains(string(raw), "Renewal") || !strings.Contains(string(raw), "Tom") {
		t.Fatalf("Companies' rows don't show the deals and contacts linked to them: %.600s", raw)
	}

	// Nobody else opens the base or its tables.
	if _, err := baseBusiness.Get(ctx, made.Base.Id, sam); !tableBusiness.IsBaseNotFound(err) {
		t.Fatalf("Sam opened Maya's generated base: %v", err)
	}
	for key, id := range made.Tables {
		if _, err := tableBusiness.GetBundle(ctx, id, sam); !tableBusiness.IsForbidden(err) {
			t.Fatalf("Sam opened %s: %v", key, err)
		}
	}

	// An answer that isn't linked tables is asked again once, and makes nothing.
	model.say(`{"name": "Just one", "tables": [{"name": "Deals", "fields": [{"name": "Deal", "type": "text"}]}]}`)
	if _, err := baseBusiness.Generate(ctx, "A list of deals", "", maya); err == nil {
		t.Fatal("one table made a base")
	}
	if n := model.asked(); n != 2 {
		t.Fatalf("the model was asked %d times, not twice", n)
	}
	if n := basesOf(maya); n != before+1 {
		t.Fatalf("Maya has %d bases, not the one generated more than %d", n, before)
	}

	// With the AI off, nothing is asked or made.
	if _, err := env.PG.Exec(`UPDATE ai_settings SET enabled = false`); err != nil {
		t.Fatal(err)
	}
	if err := ai.ReloadAIService(ctx); err != nil {
		t.Fatal(err)
	}
	model.say(draftedCRM)
	if _, err := baseBusiness.Generate(ctx, "A CRM", "", maya); err == nil || !strings.Contains(err.Error(), "AI is not enabled") {
		t.Fatalf("with the AI off: %v", err)
	}
	if n := model.asked(); n != 0 || basesOf(maya) != before+1 {
		t.Fatalf("with the AI off the model was asked %d times, and Maya has %d bases", n, basesOf(maya))
	}
}
