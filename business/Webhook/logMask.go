package business

import (
	"context"

	hooksBusiness "github.com/akashc777/OneCamp/business/Hooks"
	domain "github.com/akashc777/OneCamp/domain/Webhook"
	logModel "github.com/akashc777/OneCamp/models/postgres/WebhookLog"
	"github.com/google/uuid"
)

// secretsHeld reads what we hold for webhooks (a seam for tests), and
// newMasker builds a webhook's Masker (a seam: a test counts them).
var (
	secretsHeld = domain.SecretsHeld
	newMasker   = hooksBusiness.NewMasker
)

// maskLogs hides what looks like a credential in each log's request, answer
// and error (a hooksBusiness Masker's MaskSecrets), and exactly what we hold
// for its webhook, live or removed (its signing secret, its address's
// credentials: HeldSecrets), for every reader of a log: after shownTo has cut
// it to what they may read. One read of the page's webhooks, none for a page
// with nothing to hide; one Masker for each webhook of the page; when they
// can't be read the log isn't answered (an echoed secret would show).
func maskLogs(ctx context.Context, logs []*logModel.WebhookLog) error {
	var ids []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for _, l := range logs {
		if l == nil || (l.RequestBody == nil && l.ResponseBody == nil && l.ErrorMessage == nil) || seen[l.WebhookId] {
			continue
		}
		seen[l.WebhookId] = true
		ids = append(ids, l.WebhookId)
	}
	if len(ids) == 0 {
		return nil
	}
	held, err := secretsHeld(ctx, ids)
	if err != nil {
		return err
	}
	maskers := make(map[uuid.UUID]*hooksBusiness.Masker, len(ids))
	for _, id := range ids {
		h := held[id]
		maskers[id] = newMasker(hooksBusiness.HeldSecrets(h.Secret, h.URL)...)
	}
	for _, l := range logs {
		if l == nil || maskers[l.WebhookId] == nil {
			continue
		}
		for _, field := range []**string{&l.RequestBody, &l.ResponseBody, &l.ErrorMessage} {
			if *field == nil {
				continue
			}
			shown, _ := maskers[l.WebhookId].MaskSecrets(**field)
			*field = &shown
		}
	}
	return nil
}
