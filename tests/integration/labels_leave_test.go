//go:build integration
// +build integration

package integration_test

// Content leaving the workspace goes through one check (business/Label
// MayLeave): a token's read of a doc asks the item's label and the
// workspace's export rule for members. A copy (a duplicate, a published
// page's) carries the label of the doc it was copied from, and only who may
// lower that doc's label lowers the copy's; a template, which carries no
// label, is made of a labelled doc only by who may lower its label.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestContentLeaves' -v

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	docAdapter "github.com/akashc777/OneCamp/adapter/Doc"
	_ "github.com/akashc777/OneCamp/business/AI"
	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	mcpBusiness "github.com/akashc777/OneCamp/business/MCPServer"
	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	docController "github.com/akashc777/OneCamp/controllers/Doc"
	docHomeController "github.com/akashc777/OneCamp/controllers/DocHome"
	labelController "github.com/akashc777/OneCamp/controllers/Label"
	"github.com/akashc777/OneCamp/helpers"
	labelModel "github.com/akashc777/OneCamp/models/postgres/Label"
	"github.com/akashc777/OneCamp/router"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// membersMayNotExport is the workspace with its export rule for members off.
type membersMayNotExport struct{ policyBusiness.Store }

func (s membersMayNotExport) Bool(ctx context.Context, p policyBusiness.BoolPolicy) bool {
	if p.Key == policyBusiness.DocsExportMembers.Key {
		return false
	}
	return s.Store.Bool(ctx, p)
}

// labelRefusal says err is a label's refusal naming label.
// eventsSeen keeps the resource events emitted while a test runs.
type eventsSeen struct {
	mu     sync.Mutex
	events []resourceEventBusiness.Event
}

func (e *eventsSeen) Emit(_ context.Context, ev resourceEventBusiness.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, ev)
}

func labelRefusal(t *testing.T, what string, err error, label string) {
	t.Helper()
	var r *helpers.Refusal
	if !errors.As(err, &r) || r.Code != labelBusiness.CodeForbids || !strings.Contains(r.Msg, "labelled "+label+":") {
		t.Fatalf("%s: %v, want the label %s's refusal", what, err, label)
	}
}

func TestContentLeavesThroughOneCheck(t *testing.T) {
	w := newDocsWorld(t, []string{"ada", "maya", "sam", "lee"}, "ada")
	ctx := context.Background()
	rec := w.callAt(labelController.DefineLabel, "ada", true, `{"name":"Confidential","colour":"red","rank":2,"rules":["no_guest_links","no_export"]}`)
	var defined struct {
		Data struct{ ID string } `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &defined); rec.Code != http.StatusCreated || err != nil || defined.Data.ID == "" {
		t.Fatalf("Ada defines Confidential: %d %s", rec.Code, rec.Body)
	}
	confidential := defined.Data.ID
	put := func(who, id, label string) {
		t.Helper()
		body := `{"label_id":null}`
		if label != "" {
			body = `{"label_id":"` + label + `"}`
		}
		if rec := w.callAt(labelController.PutItemLabel, who, false, body, "kind", "doc", "id", id); rec.Code != http.StatusOK {
			t.Fatalf("%s labels %s: %d %s", who, id, rec.Code, rec.Body)
		}
	}
	share := func(doc string) {
		t.Helper()
		body := `{"doc_uuid":"` + doc + `","add_editors":["` + w.people["sam"].String() + `"],"add_viewers":["` + w.people["lee"].String() + `"]}`
		if rec := w.call(docController.UpdateDocSharing, "maya", body, ""); rec.Code != http.StatusOK {
			t.Fatalf("Maya shares %s: %d %s", doc, rec.Code, rec.Body)
		}
	}
	write := func(doc, html string) {
		t.Helper()
		if err := docBusiness.UpdateDoc(ctx, &docAdapter.InputUpdateDoc{DocId: doc, Body: &html}); err != nil {
			t.Fatalf("writing %s: %v", doc, err)
		}
	}
	plan := w.doc(t, "maya", "Acquisition plan", false)
	write(plan, `<p data-block-id="b-1">Terms of the offer.</p>`)
	share(plan)
	put("maya", plan, confidential)

	readDoc := func(ctx context.Context, who, doc string) (string, error) {
		exec, ok := ai.GetExecutor("read_doc")
		if !ok {
			t.Fatal("read_doc isn't registered")
		}
		out, _, err := exec(ctx, ai.ProposedAction{ToolName: "read_doc", Params: map[string]string{"doc_uuid": doc}}, w.people[who].String())
		return out, err
	}
	viaToken := context.WithValue(ctx, helpers.ApiTokenIDContextKey, uuid.NewString())

	t.Run("a token's read of a labelled doc is the label's refusal; the app's own read is not", func(t *testing.T) {
		out, err := readDoc(viaToken, "lee", plan)
		labelRefusal(t, "a token reads the labelled doc for MCP ("+out+")", err, "Confidential")
		if out, err := readDoc(ctx, "lee", plan); err != nil || !strings.Contains(out, "Acquisition plan") {
			t.Fatalf("the in-app assistant reads it for Lee: %q %v", out, err)
		}
	})

	t.Run("a token's read of a doc it may read is the API's read, recorded as an export through the API", func(t *testing.T) {
		roadmap := w.doc(t, "maya", "Roadmap", false)
		write(roadmap, `<p data-block-id="b-1">Ship the importer.</p>`)
		share(roadmap)
		seen := &eventsSeen{}
		was := resourceEventBusiness.Bus
		resourceEventBusiness.Bus = seen
		t.Cleanup(func() { resourceEventBusiness.Bus = was })
		out, err := readDoc(viaToken, "lee", roadmap)
		resourceEventBusiness.Bus = was
		if err != nil || !strings.Contains(out, "Ship the importer.") {
			t.Fatalf("Lee's token reads the roadmap: %q %v", out, err)
		}
		exported := false
		for _, ev := range seen.events {
			exported = exported || (ev.Kind == resourceEventBusiness.DocExported && ev.ResourceUUID == roadmap && ev.Data["via"] == "api")
		}
		if !exported {
			t.Errorf("Lee's token read the roadmap with no export through the API recorded: %+v", seen.events)
		}
	})

	t.Run("an MCP client's read of a labelled doc is answered in the label's words, and logs no failure", func(t *testing.T) {
		settingsBusiness.ForgetSettingsForTest()
		t.Cleanup(settingsBusiness.ForgetSettingsForTest)
		if err := mcpBusiness.SetAdmission(ctx, true, "*"); err != nil {
			t.Fatalf("turn MCP on: %v", err)
		}
		if err := mcpBusiness.RegisterBridgedTools(); err != nil && !strings.Contains(err.Error(), "already registered") {
			t.Fatalf("register the MCP tools: %v", err)
		}
		tok, err := apiTokenBusiness.CreateToken(ctx, "Lee's script", []string{apiTokenBusiness.ScopeDocsRead}, 30, w.people["lee"], nil, false)
		if err != nil {
			t.Fatalf("make Lee's token: %v", err)
		}
		logged := &errorLines{}
		was := helpers.Logger
		helpers.Logger = slog.New(logged)
		t.Cleanup(func() { helpers.Logger = was })

		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "read_doc", "arguments": map[string]any{"doc_uuid": plan}}})
		req := httptest.NewRequest(http.MethodPost, "/v1/mcp", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+tok.Plaintext)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.Routes().ServeHTTP(rec, req)
		helpers.Logger = was
		var out struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				Structured struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				} `json:"structuredContent"`
			} `json:"result"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("Lee's MCP client reads the plan: %d %s", rec.Code, rec.Body)
		}
		text := ""
		for _, c := range out.Result.Content {
			text += c.Text
		}
		if !out.Result.IsError || !strings.Contains(text, "labelled Confidential:") || out.Result.Structured.Error.Code != labelBusiness.CodeForbids {
			t.Errorf("Lee's MCP client reads the labelled plan: %s, want an error in the label's words with code %s", rec.Body, labelBusiness.CodeForbids)
		}
		for _, line := range logged.take() {
			if strings.Contains(line, "governed tool") {
				t.Errorf("the label's answer to an MCP client was logged as a failure: %s", line)
			}
		}
	})

	t.Run("a token's read of a doc follows the workspace's export rule for members", func(t *testing.T) {
		notes := w.doc(t, "maya", "Team notes", false)
		share(notes)
		saved := policyBusiness.Policies
		t.Cleanup(func() { policyBusiness.Policies = saved })
		policyBusiness.Policies = membersMayNotExport{saved}
		out, err := readDoc(viaToken, "lee", notes)
		var r *helpers.Refusal
		if !errors.As(err, &r) {
			t.Fatalf("a token reads a doc while members may not export: %q %v, want a refusal", out, err)
		}
		if out, err := readDoc(ctx, "lee", notes); err != nil || !strings.Contains(out, "Team notes") {
			t.Fatalf("the in-app assistant reads it for Lee: %q %v", out, err)
		}
	})

	duplicate := func(who, doc string, children bool) (*httptest.ResponseRecorder, string) {
		body := `{"doc_uuid":"` + doc + `","with_children":false}`
		if children {
			body = strings.Replace(body, "false", "true", 1)
		}
		rec := w.call(docController.DuplicateDoc, who, body, "")
		var out struct {
			Data struct {
				UUID string `json:"doc_uuid"`
			} `json:"data"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out.Data.UUID
	}

	// carries is the label on doc, "" for none.
	carries := func(doc string) string {
		t.Helper()
		l, err := labelModel.OfItem(ctx, "doc", uuid.MustParse(doc))
		if err != nil {
			t.Fatalf("the label on %s: %v", doc, err)
		}
		if l == nil {
			return ""
		}
		return l.Name
	}
	takeOff := func(who string, admin bool, doc string) *httptest.ResponseRecorder {
		return w.callAt(labelController.PutItemLabel, who, admin, `{"label_id":null}`, "kind", "doc", "id", doc)
	}
	ownerLowers := func(t *testing.T, what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		var out struct{ Code string }
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if rec.Code != http.StatusForbidden || out.Code != labelBusiness.CodeOwnerLowers {
			t.Fatalf("%s: HTTP %d %s, want 403 %s", what, rec.Code, rec.Body, labelBusiness.CodeOwnerLowers)
		}
	}
	shareBy := func(owner, doc string, viewers ...string) {
		t.Helper()
		ids := make([]string, len(viewers))
		for i, v := range viewers {
			ids[i] = `"` + w.people[v].String() + `"`
		}
		body := `{"doc_uuid":"` + doc + `","add_viewers":[` + strings.Join(ids, ",") + `]}`
		if rec := w.call(docController.UpdateDocSharing, owner, body, ""); rec.Code != http.StatusOK {
			t.Fatalf("%s shares %s: %d %s", owner, doc, rec.Code, rec.Body)
		}
	}

	t.Run("a reader copies a labelled doc, and the copy carries the label of the doc it was copied from", func(t *testing.T) {
		rec, copied := duplicate("lee", plan, false)
		if rec.Code != http.StatusOK || copied == "" {
			t.Fatalf("Lee, a reader, copies the plan: %d %s", rec.Code, rec.Body)
		}
		if got := carries(copied); got != "Confidential" {
			t.Fatalf("Lee's copy carries %q, want Confidential", got)
		}
		out, err := readDoc(viaToken, "lee", copied)
		labelRefusal(t, "a token reads Lee's copy ("+out+")", err, "Confidential")
		labelRefusal(t, "a guest link on Lee's copy", labelBusiness.Allows(ctx, "doc", copied, labelBusiness.RuleNoGuestLinks), "Confidential")
		ownerLowers(t, "Lee takes the label off his own copy", takeOff("lee", false, copied))
		shareBy("lee", copied, "maya")
		if rec := takeOff("maya", false, copied); rec.Code != http.StatusOK {
			t.Fatalf("Maya, who owns the plan, takes the label off Lee's copy: %d %s", rec.Code, rec.Body)
		}
		if got := carries(copied); got != "" {
			t.Fatalf("Lee's copy carries %q after Maya took it off", got)
		}
	})

	t.Run("a copy of a copy carries the label of the doc the first was copied from, and answers to it", func(t *testing.T) {
		rec, first := duplicate("lee", plan, false)
		if rec.Code != http.StatusOK || first == "" {
			t.Fatalf("Lee copies the plan: %d %s", rec.Code, rec.Body)
		}
		rec, second := duplicate("lee", first, false)
		if rec.Code != http.StatusOK || second == "" {
			t.Fatalf("Lee copies his copy: %d %s", rec.Code, rec.Body)
		}
		if got := carries(second); got != "Confidential" {
			t.Fatalf("the copy of Lee's copy carries %q, want Confidential", got)
		}
		src, err := labelModel.SourceOf(ctx, "doc", uuid.MustParse(second))
		if err != nil || src == nil || src.Kind != "doc" || src.Item.String() != plan {
			t.Fatalf("the copy of Lee's copy came from %+v (%v), want the plan %s", src, err, plan)
		}
		ownerLowers(t, "Lee takes the label off the copy of his copy", takeOff("lee", false, second))
		shareBy("lee", second, "maya")
		if rec := takeOff("maya", false, second); rec.Code != http.StatusOK || carries(second) != "" {
			t.Fatalf("Maya, who owns the plan, takes the label off the copy of Lee's copy: %d %s", rec.Code, rec.Body)
		}
	})

	t.Run("a copy whose label is raised still answers to the doc it was copied from", func(t *testing.T) {
		rec := w.callAt(labelController.DefineLabel, "ada", true, `{"name":"Secret","rank":3,"rules":["no_guest_links","no_export"]}`)
		var secret struct {
			Data struct{ ID string } `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &secret); rec.Code != http.StatusCreated || err != nil || secret.Data.ID == "" {
			t.Fatalf("Ada defines Secret: %d %s", rec.Code, rec.Body)
		}
		rec, copied := duplicate("lee", plan, false)
		if rec.Code != http.StatusOK || copied == "" {
			t.Fatalf("Lee copies the plan: %d %s", rec.Code, rec.Body)
		}
		put("lee", copied, secret.Data.ID)
		if got := carries(copied); got != "Secret" {
			t.Fatalf("Lee's copy carries %q after he raised it, want Secret", got)
		}
		back := w.callAt(labelController.PutItemLabel, "lee", false, `{"label_id":"`+confidential+`"}`, "kind", "doc", "id", copied)
		ownerLowers(t, "Lee lowers his raised copy back to Confidential", back)
		ownerLowers(t, "Lee takes the label off his raised copy", takeOff("lee", false, copied))
		shareBy("lee", copied, "maya")
		if rec := takeOff("maya", false, copied); rec.Code != http.StatusOK || carries(copied) != "" {
			t.Fatalf("Maya, who owns the plan, takes the label off Lee's raised copy: %d %s", rec.Code, rec.Body)
		}
	})

	t.Run("once the doc a copy came from is gone, only an admin lowers the copy's label", func(t *testing.T) {
		memo := w.doc(t, "maya", "Hiring memo", false)
		share(memo)
		put("maya", memo, confidential)
		rec, copied := duplicate("lee", memo, false)
		if rec.Code != http.StatusOK || copied == "" {
			t.Fatalf("Lee copies the memo: %d %s", rec.Code, rec.Body)
		}
		shareBy("lee", copied, "maya", "ada")
		if rec := w.call(docController.DeleteDocTree, "maya", `{"doc_uuid":"`+memo+`"}`, ""); rec.Code != http.StatusOK {
			t.Fatalf("Maya deletes the memo: %d %s", rec.Code, rec.Body)
		}
		ownerLowers(t, "Maya takes the label off the copy of her deleted memo", takeOff("maya", false, copied))
		ownerLowers(t, "Lee takes the label off his copy", takeOff("lee", false, copied))
		if rec := takeOff("ada", true, copied); rec.Code != http.StatusOK || carries(copied) != "" {
			t.Fatalf("Ada, an admin, takes the label off the copy: %d %s", rec.Code, rec.Body)
		}
	})

	t.Run("a copy with its subpages carries every page's label", func(t *testing.T) {
		folder := w.doc(t, "maya", "Plans", false)
		share(folder)
		rec := w.call(docController.CreateDocInTree, "maya", `{"doc_title":"Salaries","parent_uuid":"`+folder+`"}`, "")
		var made struct {
			Data struct {
				UUID string `json:"doc_uuid"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &made); rec.Code != http.StatusOK || err != nil || made.Data.UUID == "" {
			t.Fatalf("Maya makes a subpage: %d %s", rec.Code, rec.Body)
		}
		put("maya", made.Data.UUID, confidential)
		labelled := func() int {
			items, err := labelModel.Items(ctx, uuid.MustParse(confidential))
			if err != nil {
				t.Fatal(err)
			}
			return len(items["doc"])
		}
		before := labelled()
		if rec, copied := duplicate("lee", folder, true); rec.Code != http.StatusOK || copied == "" || carries(copied) != "" {
			t.Fatalf("Lee copies the folder with its subpage: %d %s", rec.Code, rec.Body)
		}
		if after := labelled(); after != before+1 {
			t.Fatalf("docs labelled Confidential after the copy: %d, want %d (the subpage's copy)", after, before+1)
		}
	})

	t.Run("a template, which carries no label, is made of a labelled doc only by who may lower its label", func(t *testing.T) {
		rec := w.call(docHomeController.SaveAsTemplate, "sam", `{"doc_uuid":"`+plan+`","name":"Plan template"}`, "")
		refused(t, "Sam, an editor, saves the labelled plan as a template", rec, "Confidential")
		rec = w.call(docHomeController.SaveAsTemplate, "maya", `{"doc_uuid":"`+plan+`","name":"Plan template"}`, "")
		var made struct {
			Data struct{ Id string } `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &made); rec.Code != http.StatusCreated || err != nil || made.Data.Id == "" {
			t.Fatalf("Maya, the plan's owner, saves it as a template: %d %s", rec.Code, rec.Body)
		}
		if got := carries(made.Data.Id); got != "" {
			t.Fatalf("Maya's template carries %q, want no label", got)
		}
		if got := carries(plan); got != "Confidential" {
			t.Fatalf("the plan carries %q after Maya's template, want Confidential", got)
		}
		var rows int
		if err := w.env.PG.QueryRow(`SELECT COUNT(*) FROM admin_audit_log WHERE action = 'doc.label_templated' AND metadata->>'item_id' = $1`, plan).Scan(&rows); err != nil || rows != 1 {
			t.Fatalf("rows for Maya's template of the labelled plan: %d, %v, want 1", rows, err)
		}
	})

	t.Run("a copy stays in the workspace: members copy while the export rule for members is off", func(t *testing.T) {
		minutes := w.doc(t, "maya", "Board minutes", false)
		write(minutes, `<p data-block-id="b-1">Decisions.</p>`)
		share(minutes)
		saved := policyBusiness.Policies
		t.Cleanup(func() { policyBusiness.Policies = saved })
		policyBusiness.Policies = membersMayNotExport{saved}
		if rec, copied := duplicate("sam", minutes, false); rec.Code != http.StatusOK || copied == "" {
			t.Fatalf("Sam copies the minutes while members may not export: %d %s", rec.Code, rec.Body)
		}
		if rec := w.call(docHomeController.SaveAsTemplate, "sam", `{"doc_uuid":"`+minutes+`","name":"Minutes template"}`, ""); rec.Code != http.StatusCreated {
			t.Fatalf("Sam saves the minutes as a template while members may not export: %d %s", rec.Code, rec.Body)
		}
	})
}
