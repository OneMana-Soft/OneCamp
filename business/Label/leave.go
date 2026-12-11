package business

// Content leaving the workspace: MayLeave is the one decision for every way
// an item's content goes where the workspace's rules no longer reach it (an
// export, a read through an API token, a share outside it, the guests a
// meeting lets in, a template), and
// Allows, beside it, reads one rule of an item's label. A copy stays in the
// workspace and carries the label of the item it was copied from (Inherit).
// A new way to leave is one entry in leaves; helpers/labelLeavesGuard_test.go
// holds every doc reader a token reaches to MayLeave and every copy to
// Inherit.
//
// Permissions:
//   - A label refuses each way to leave its rules name (leaves), whoever asks,
//     in its own words (CodeForbids), as a row in the log.
//   - A kind with a workspace rule for members (a doc's docs.export.members)
//     holds an export and a token's read to it: an admin acting themselves
//     always may; nobody acting through an API token or an agent acts as an
//     admin (WhoOf), so an admin's token is held as a member's.
//   - Anyone who may read an item may copy it. The copy carries its label and
//     remembers the item it came from, so its maker can't lower it: only the
//     owner of that item, or an admin acting themselves, may (Put); once that
//     item is gone, only an admin. A copy of a copy answers to the first item,
//     and a label that came with a copy stays bound to that item until it is
//     taken off.
//   - A template carries no label, so making one of a labelled item is a copy
//     and a lowering in one: only who may lower the item's label (mayLower,
//     Put's rule) makes one, as a row in the log.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/Label"
	"github.com/google/uuid"
)

// How is a way content leaves the workspace.
type How string

const (
	// Export is a file made of the item, by the server or told by the browser.
	Export How = "export"
	// TokenRead is the item's words read through an API token (the public
	// API, MCP, an agent run a token asked for): an export made through the API.
	TokenRead How = "token-read"
	// Template is a template made of the item's body: every member reads it
	// and makes items of it, and no label goes on it.
	Template How = "template"
	// ExternalShare is the item's content handed outside the workspace: an
	// agent's brain run outside it.
	ExternalShare How = "external-share"
	// GuestView is the item seen by the guests a meeting lets in, on its
	// stage: as a guest link's holder sees the item it links to.
	GuestView How = "guest-view"
)

// leaves is the rules each way to leave is refused by.
var leaves = map[How][]string{
	Export:        {RuleNoExport},
	TokenRead:     {RuleNoExport},
	ExternalShare: {RuleNoGuestLinks, RuleNoExport},
	GuestView:     {RuleNoGuestLinks},
	Template:      {RuleNoGuestLinks, RuleNoExport},
}

// membersRuled are the ways a kind's workspace rule for members holds on.
var membersRuled = map[How]bool{Export: true, TokenRead: true}

// WhoOf is a person as MayLeave and Inherit name them, acting in ctx: an
// admin only as themselves, never through an agent or an API token
// (helpers.ActsThroughToken).
func WhoOf(ctx context.Context, userUID, userUUID string, admin bool, agentUUID string) Who {
	id, _ := uuid.Parse(userUUID)
	return Who{UserUID: userUID, UserUUID: userUUID, UserID: id, AgentUUID: agentUUID,
		Admin: admin && agentUUID == "" && !helpers.ActsThroughToken(ctx)}
}

// MayLeave decides whether item's content may leave the workspace how, for
// who: nil when it may; a refusal (helpers.Refusal, 403) when its label or
// its kind's workspace rule for members refuses it, the label's a row in the
// log. A label that can't be read refuses, as a failed read. A template is
// made by who may lower the item's label, and refused to everyone else.
// It is MayLeaveEach for one item.
func MayLeave(ctx context.Context, who Who, kind, item string, how How) error {
	each, err := MayLeaveEach(ctx, who, kind, []string{item}, how)
	if err != nil {
		return err
	}
	return each[item]
}

// MayLeaveEach is MayLeave for each of items, their labels read in one read
// and the label's refusals one row in the log: by item, the refusal of each
// that may not leave (one that may is not in it), or an error when their
// labels couldn't be read. A template is made of one item.
func MayLeaveEach(ctx context.Context, who Who, kind string, items []string, how How) (map[string]error, error) {
	rules, ok := leaves[how]
	if !ok {
		return nil, fmt.Errorf("label: no way to leave called %q", how)
	}
	if how == Template && len(items) > 1 {
		return nil, errors.New("label: a template is made of one item")
	}
	out := map[string]error{}
	k, ok := kindOf(kind)
	if !ok {
		return out, nil
	}
	if k.Members != nil && membersRuled[how] && !who.acting() && !policyBusiness.Policies.Bool(ctx, *k.Members) {
		for _, item := range items {
			out[item] = &helpers.Refusal{Code: policyBusiness.CodeTurnedOff, Msg: policyBusiness.TurnedOffWords}
		}
		return out, nil
	}
	ids := make([]uuid.UUID, 0, len(items))
	asked := map[uuid.UUID][]string{}
	for _, item := range items {
		if id, err := uuid.Parse(item); err == nil {
			if len(asked[id]) == 0 {
				ids = append(ids, id)
			}
			asked[id] = append(asked[id], item)
		}
	}
	labelled, err := model.OfItems(ctx, kind, ids)
	if err != nil {
		return nil, fmt.Errorf("label: the %s's label couldn't be read: %w", kind, err)
	}
	var refused []held
	for _, id := range ids {
		if l := labelled[id]; l != nil {
			if rule := firstRule(l.Rules, rules); rule != "" {
				refused = append(refused, held{id: id, label: l, rule: rule})
			}
		}
	}
	answers := refusals(ctx, who, k, refused, how)
	for id, err := range answers {
		for _, item := range asked[id] {
			out[item] = err
		}
	}
	return out, nil
}

// Leaving is how the words a read in ctx hands back leave the workspace: the
// read's own ways (read), through an API token (TokenRead,
// helpers.ActsThroughToken) and to a remote brain (ExternalShare,
// helpers.RemoteBrain), each once. None for the app's own reads.
func Leaving(ctx context.Context, read ...How) []How {
	hows := append([]How(nil), read...)
	add := func(how How) {
		for _, h := range hows {
			if h == how {
				return
			}
		}
		hows = append(hows, how)
	}
	if helpers.ActsThroughToken(ctx) {
		add(TokenRead)
	}
	if _, ok := helpers.RemoteBrain(ctx); ok {
		add(ExternalShare)
	}
	return hows
}

// KeptEach is MayLeaveEach for each way a read in ctx leaves (Leaving), by
// item: the first refusal of each item one of them refuses (an item that may
// leave every way is not in it). Labels that can't be read keep every item.
func KeptEach(ctx context.Context, who Who, kind string, items []string) map[string]error {
	out := map[string]error{}
	for _, how := range Leaving(ctx) {
		each, err := MayLeaveEach(ctx, who, kind, items, how)
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/Label: the %ss' labels for a read leaving %s: %+v", kind, how, err)
		}
		for _, item := range items {
			switch {
			case out[item] != nil:
			case err != nil:
				out[item] = err
			case each[item] != nil:
				out[item] = each[item]
			}
		}
	}
	return out
}

// Kept is KeptEach for one item: nil when its words may leave every way a
// read in ctx leaves.
func Kept(ctx context.Context, who Who, kind, item string) error {
	return KeptEach(ctx, who, kind, []string{item})[item]
}

// refusals is how's answer for each item its label refuses, by item: a
// template (of one item) is made by who may lower its label, as a row in the
// log; every other refusal is the label's (refuseEach).
func refusals(ctx context.Context, who Who, k Kind, refused []held, how How) map[uuid.UUID]error {
	if how == Template && len(refused) == 1 {
		h := refused[0]
		if ok, err := mayLowerItem(ctx, who, k.Name, h.id); err != nil || ok {
			return map[uuid.UUID]error{h.id: templated(ctx, who, k, h.id, h.label, err)}
		}
	}
	return refuseEach(ctx, k, refused)
}

// mayLowerItem is whether who may lower the label on item id of kind (Put's
// rule, mayLower), reading their standing on it and the item its label came
// with.
func mayLowerItem(ctx context.Context, who Who, kind string, id uuid.UUID) (bool, error) {
	_, _, s, err := stand(ctx, who, kind, id.String())
	if errors.Is(err, ErrItemNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	from, err := model.SourceOf(ctx, kind, id)
	if err != nil {
		return false, fmt.Errorf("label: the %s's label couldn't be read: %w", kind, err)
	}
	return mayLower(ctx, who, from, s), nil
}

// templated is a template made of item id, labelled l, by who, who may lower
// its label: a row in the log, as a lowering is. err is mayLowerItem's.
func templated(ctx context.Context, who Who, k Kind, id uuid.UUID, l *Label, err error) error {
	if err != nil {
		return err
	}
	summary := fmt.Sprintf("Made a template, which carries no label, of a %s labelled “%s”", k.Noun, l.Name)
	meta := map[string]interface{}{"kind": k.Name, "item_id": id.String(), "label_id": l.ID.String(), "label": l.Name}
	return recordRow(ctx, who, k.Name+".label_templated", k.Category, summary, meta)
}

// Inherit puts on each copy (by the item it was copied from) the label its
// source carries, remembering where it came from: the item the source's own
// label came with, when it came with one, so a copy of a copy answers to the
// first item. Who is the copies' maker; one write and one row in the log.
// Sources with no label put none. Every copy asks it before its body is
// written, so a copy never stands without its label.
func Inherit(ctx context.Context, who Who, kind string, copies map[string]string) error {
	return InheritAcross(ctx, who, kind, kind, copies)
}

// InheritAcross is Inherit for copies of another kind than their sources: a
// doc written up from a board (business/AI WriteUpBoardDoc) carries the
// board's label, so a copy made of one kind never launders the label of
// another. fromKind is the sources', toKind the copies'; the row in the log
// is the copies' kind's.
func InheritAcross(ctx context.Context, who Who, fromKind, toKind string, copies map[string]string) error {
	k, ok := kindOf(toKind)
	fk, fok := kindOf(fromKind)
	if !ok || !fok || len(copies) == 0 {
		return nil
	}
	from := make([]string, 0, len(copies))
	for f := range copies {
		from = append(from, f)
	}
	sort.Strings(from)
	ids := make([]uuid.UUID, 0, len(from))
	for _, f := range from {
		if id, err := uuid.Parse(f); err == nil {
			ids = append(ids, id)
		}
	}
	labelled, err := model.OfItems(ctx, fromKind, ids)
	if err != nil {
		return fmt.Errorf("label: the %ss' labels couldn't be read: %w", fromKind, err)
	}
	if len(labelled) == 0 {
		return nil
	}
	came, err := model.SourcesOf(ctx, fromKind, ids)
	if err != nil {
		return fmt.Errorf("label: the %ss' labels couldn't be read: %w", fromKind, err)
	}
	var puts []model.Put
	var names, items []string
	for _, f := range from {
		fid, _ := uuid.Parse(f)
		to, err := uuid.Parse(copies[f])
		l := labelled[fid]
		if l == nil || err != nil {
			continue
		}
		src, ok := came[fid]
		if !ok {
			src = model.Source{Kind: fromKind, Item: fid}
		}
		puts = append(puts, model.Put{Item: to, Label: l.ID, From: &src})
		items = append(items, to.String())
		if !has(names, l.Name) {
			names = append(names, l.Name)
		}
	}
	if len(puts) == 0 {
		return nil
	}
	summary := fmt.Sprintf("Labelled %s copied from labelled %ss with their labels (%s)", itemCount(len(puts)), fk.Noun, strings.Join(names, ", "))
	if len(puts) == 1 {
		summary = fmt.Sprintf("Labelled a copied %s “%s”, as the %s it was copied from", k.Noun, names[0], fk.Noun)
	}
	meta := map[string]interface{}{"kind": toKind, "item_ids": items, "labels": names}
	if fromKind != toKind {
		meta["from_kind"] = fromKind
	}
	return recorded(ctx, who, k.Name+".label_inherited", k.Category, summary, meta, func(ctx context.Context) (bool, error) {
		return true, model.SetEach(ctx, toKind, puts, who.UserID, now())
	})
}

// firstRule is the first of rules keys has, "" for none.
func firstRule(keys, rules []string) string {
	for _, r := range rules {
		if has(keys, r) {
			return r
		}
	}
	return ""
}
