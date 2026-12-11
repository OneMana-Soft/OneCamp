package business

import (
	"context"
	"errors"
	"strings"
	"testing"

	hooksBusiness "github.com/akashc777/OneCamp/business/Hooks"
	webhookModel "github.com/akashc777/OneCamp/models/postgres/Webhook"
	logModel "github.com/akashc777/OneCamp/models/postgres/WebhookLog"
	"github.com/google/uuid"
)

// Every reader of a webhook's log is answered with what looks like a
// credential hidden in its request, its answer and its error, and what we
// hold for each webhook (its signing secret, its address's credentials) too
// (test strings only); one read of the page's webhooks and one Masker for
// each, none when there is nothing to hide, and no log when they can't be
// read.
func TestEveryReaderOfAWebhookLogSeesItsCredentialsHidden(t *testing.T) {
	savedHeld, savedMasker := secretsHeld, newMasker
	t.Cleanup(func() { secretsHeld, newMasker = savedHeld, savedMasker })
	a, b := uuid.New(), uuid.New()
	var reads [][]uuid.UUID
	secretsHeld = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]webhookModel.Held, error) {
		reads = append(reads, ids)
		return map[uuid.UUID]webhookModel.Held{
			a: {Secret: "whsec_TESTSIGNsecretA1", URL: "https://x.test/api/h?code=TESTCODEqq7"},
			b: {Secret: "whsec_TESTSIGNsecretB2"},
		}, nil
	}
	built := 0
	newMasker = func(known ...string) *hooksBusiness.Masker { built++; return hooksBusiness.NewMasker(known...) }
	s := func(v string) *string { return &v }
	logs := []*logModel.WebhookLog{
		{WebhookId: a, RequestBody: s(`{"event":"task.created","data":{"title":"Plan"}}`),
			ResponseBody: s(`{"echo":"whsec_TESTSIGNsecretA1","url":"https://x.test/h?token=TESTSECRETzz9"}`),
			ErrorMessage: s(`Couldn't reach it: Post "https://x.test/h?sig=whsec_TESTSIGNsecretA1": dial tcp: refused`)},
		{WebhookId: b, ResponseBody: s("got bearer TESTSECRETzz9, and whsec_TESTSIGNsecretB2")},
		{WebhookId: a, ResponseBody: s("whsec_TESTSIGNsecretB2 is not this webhook's")},
		{WebhookId: a, ResponseBody: s(`{"echo":"you called /api/h with TESTCODEqq7"}`)},
	}
	if err := maskLogs(context.Background(), logs); err != nil {
		t.Fatal(err)
	}
	if len(reads) != 1 || len(reads[0]) != 2 || built != 2 {
		t.Fatalf("read the secrets %d times (%v), built %d maskers for 2 webhooks", len(reads), reads, built)
	}
	if strings.Contains(*logs[3].ResponseBody, "TESTCODEqq7") {
		t.Fatalf("its address's ?code= shows: %q", *logs[3].ResponseBody)
	}
	for i, l := range logs[:2] {
		for _, f := range []*string{l.RequestBody, l.ResponseBody, l.ErrorMessage} {
			if f != nil && (strings.Contains(*f, "TESTSIGNsecret") || strings.Contains(*f, "TESTSECRETzz9")) {
				t.Fatalf("log %d shows %q", i, *f)
			}
		}
	}
	if *logs[0].RequestBody != `{"event":"task.created","data":{"title":"Plan"}}` {
		t.Fatalf("an ordinary request changed: %q", *logs[0].RequestBody)
	}
	// Another webhook's secret is not this one's to hide: each log is read
	// with its own webhook's.
	if *logs[2].ResponseBody != "whsec_TESTSIGNsecretB2 is not this webhook's" {
		t.Fatalf("hid another webhook's secret: %q", *logs[2].ResponseBody)
	}

	reads = nil
	if err := maskLogs(context.Background(), []*logModel.WebhookLog{{WebhookId: a}}); err != nil || len(reads) != 0 {
		t.Fatalf("a page with nothing to hide read the secrets %d times (%v)", len(reads), err)
	}
	secretsHeld = func(context.Context, []uuid.UUID) (map[uuid.UUID]webhookModel.Held, error) {
		return nil, errors.New("down")
	}
	if err := maskLogs(context.Background(), []*logModel.WebhookLog{{WebhookId: a, ResponseBody: s("x")}}); err == nil {
		t.Fatal("answered a log whose webhook's secret couldn't be read")
	}
}

// A page of a webhook's logs builds its known secrets once, not once for each
// of its texts (a build compiles a pattern of every encoding).
func TestAPageOfOneWebhooksLogsBuildsItsMaskerOnce(t *testing.T) {
	savedHeld, savedMasker := secretsHeld, newMasker
	t.Cleanup(func() { secretsHeld, newMasker = savedHeld, savedMasker })
	a := uuid.New()
	secretsHeld = func(context.Context, []uuid.UUID) (map[uuid.UUID]webhookModel.Held, error) {
		return map[uuid.UUID]webhookModel.Held{a: {Secret: "whsec_TESTSIGNsecretA1"}}, nil
	}
	built := 0
	newMasker = func(known ...string) *hooksBusiness.Masker { built++; return hooksBusiness.NewMasker(known...) }
	var logs []*logModel.WebhookLog
	for i := 0; i < 20; i++ {
		req, ans, e := `{"n":1}`, "echo whsec_TESTSIGNsecretA1", "It answered 500."
		logs = append(logs, &logModel.WebhookLog{WebhookId: a, RequestBody: &req, ResponseBody: &ans, ErrorMessage: &e})
	}
	if err := maskLogs(context.Background(), logs); err != nil {
		t.Fatal(err)
	}
	if built != 1 || strings.Contains(*logs[19].ResponseBody, "TESTSIGN") {
		t.Fatalf("built %d maskers for 20 logs of one webhook; the last answer reads %q", built, *logs[19].ResponseBody)
	}
}
