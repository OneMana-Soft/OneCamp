// Package business (ConversationTab) is a conversation's tabs (chat B16, the
// scorecard's slack-new-canvases row): a doc, a whiteboard, a table, a
// project's list or board, or a link, pinned beside a channel's or a group
// DM's messages and shown live there, by the item's own view.
//
// WHO MAY DO WHAT.
//   - See the tabs: anyone who can read the conversation (Resolve). A tab's
//     item is decided for each reader by its kind's own rule, all of them in
//     one EntityLink.ReadMany: a reader who can't open the item gets a locked
//     tab, its kind and ids and nothing else, never the item's title or the
//     tab's own name (a rename could say as much). A link has no item, so
//     every reader sees it.
//   - Add a tab, or reorder them: whoever may pin a message there
//     (pinBusiness.MayPin: they post in it and it isn't archived), and only
//     an item they can open themselves.
//   - Rename or remove a tab: the person who added it, or the conversation's
//     admins (a channel's managers; a group DM has no managers, so each of
//     its people). Never in an archived channel.
//   - Change the item itself: the item's own rule, in its own view.
//
// A conversation holds up to Max tabs. Adding and removing leave a line in
// the conversation ("Maya added a doc as a tab."), never naming the item.
// The tabs are graph nodes (domain/Conversation tabs.go): an edge from the
// conversation to each, and from each to its item.
package business

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	conversationBusiness "github.com/akashc777/OneCamp/business/Conversation"
	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	pinBusiness "github.com/akashc777/OneCamp/business/Pin"
	sendBusiness "github.com/akashc777/OneCamp/business/Send"
	domain "github.com/akashc777/OneCamp/domain/Conversation"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// Max is the most tabs a conversation holds; the tabs read is bounded by it.
const Max = domain.MaxTabs

// The longest a tab's own name and a link may be.
const (
	MaxLabel = 80
	MaxURL   = 2048
)

// Tab is one tab as one reader sees it. Title, Label and URL are empty on a
// locked tab; Item is the item's uuid, which the web app opens it by
// (and asks for access by).
type Tab struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	Item      string     `json:"item_id,omitempty"`
	Title     string     `json:"title,omitempty"`
	Label     string     `json:"label,omitempty"`
	URL       string     `json:"url,omitempty"`
	Locked    bool       `json:"locked,omitempty"`
	Gone      bool       `json:"gone,omitempty"`
	AddedBy   string     `json:"added_by,omitempty"`
	AddedAt   *time.Time `json:"added_at,omitempty"`
	CanChange bool       `json:"can_change"`
}

// Tabs is a conversation's tabs in order, and whether the reader may add
// (and reorder) them.
type Tabs struct {
	Tabs   []Tab `json:"tabs"`
	CanAdd bool  `json:"can_add"`
	Max    int   `json:"max"`
}

// Seams for tests: TestAWriteDecidesAccessOnce stands in for the access rule,
// the graph and the lines with them.
var (
	resolve   = conversationBusiness.Resolve
	readHeld  = domain.Tabs
	change    = domain.Change
	writeLine = conversationBusiness.WriteLine
)

// tabbedKind are the kinds of conversation that hold tabs.
var tabbedKind = map[string]bool{conversationBusiness.KindChannel: true, conversationBusiness.KindGroup: true}

func refuse(status int, msg string) error {
	return &sendBusiness.Rejection{Status: status, Msg: msg}
}

// itemKinds are the kinds of item a tab holds, as the item readers name
// them, and how a line says each.
var itemKinds = map[string]string{
	domain.TabDoc:     "a doc",
	domain.TabBoard:   "a whiteboard",
	domain.TabTable:   "a table",
	domain.TabProject: "a project",
	domain.TabLink:    "a link",
}

func tabbed(ref conversationBusiness.Ref) bool {
	return tabbedKind[ref.Kind] && strings.TrimSpace(ref.ID) != ""
}

// mayChange is whether a decision on a conversation lets me rename or remove
// a tab added by adder: theirs, or the conversation's admin's (a channel's
// manager; each person of a group DM, which has no managers), never in an
// archived conversation. Pure.
func mayChange(ref conversationBusiness.Ref, d accessBusiness.Decision, adder, me string) bool {
	if d.Archived || d.Level < conversationBusiness.LevelPost {
		return false
	}
	switch {
	case adder != "" && strings.EqualFold(adder, me):
		return true
	case d.Level >= conversationBusiness.LevelModerate:
		return true
	case ref.Kind == conversationBusiness.KindGroup:
		return true
	}
	return false
}

// cantAdd says why d doesn't let its holder add tabs in ref. Pure.
func cantAdd(ref conversationBusiness.Ref, d accessBusiness.Decision) error {
	switch {
	case d.Archived:
		return archived()
	case ref.Kind == conversationBusiness.KindChannel && d.Level == conversationBusiness.LevelReply:
		return refuse(http.StatusForbidden, "Only channel managers can add tabs in this channel.")
	case ref.Kind == conversationBusiness.KindChannel:
		return refuse(http.StatusForbidden, "Join the channel to add tabs to it.")
	}
	return refuse(http.StatusForbidden, "You can't add tabs in this conversation.")
}

// List is ref's tabs as who sees them. conversationBusiness.ErrNotFound when
// ref isn't there or who can't read it.
func List(ctx context.Context, who *userModels.UserInfo, ref conversationBusiness.Ref) (Tabs, error) {
	if !tabbed(ref) {
		return Tabs{}, conversationBusiness.ErrNotFound
	}
	d, err := resolve(ctx, who, ref)
	if err != nil {
		return Tabs{}, err
	}
	return listAs(ctx, who, ref, d)
}

// listAs is ref's tabs as who sees them, by d, the access decision already
// made on ref for who: a write answers the tabs by the decision it was made
// on, not by a second one.
func listAs(ctx context.Context, who *userModels.UserInfo, ref conversationBusiness.Ref, d accessBusiness.Decision) (Tabs, error) {
	out := Tabs{Tabs: []Tab{}, CanAdd: pinBusiness.MayPin(d), Max: Max}
	held, err := readHeld(ctx, ref.Kind, ref.ID)
	if errors.Is(err, domain.ErrNoConversation) {
		// A group whose graph node isn't written yet holds no tabs.
		return out, nil
	}
	if err != nil {
		return Tabs{}, err
	}
	out.Tabs, err = seen(ctx, who, ref, d, held.Tabs)
	return out, err
}

// seen is tabs as who sees them, every item decided in one read.
func seen(ctx context.Context, who *userModels.UserInfo, ref conversationBusiness.Ref, d accessBusiness.Decision, tabs []domain.Tab) ([]Tab, error) {
	var refs []entityLinkBusiness.Ref
	for _, t := range tabs {
		if t.Kind != domain.TabLink && t.Item() != "" {
			refs = append(refs, entityLinkBusiness.Ref{Kind: t.Kind, ID: strings.ToLower(t.Item())})
		}
	}
	decided := map[entityLinkBusiness.Ref]entityLinkBusiness.Entity{}
	if len(refs) > 0 {
		got, err := entityLinkBusiness.ReadMany(ctx, accessBusiness.SubjectOf(who), refs)
		if err != nil {
			return nil, err
		}
		for _, e := range got {
			decided[entityLinkBusiness.Ref{Kind: e.Kind, ID: e.ID}] = e
		}
	}
	me := who.UserDgraphInfo.Uuid
	out := make([]Tab, 0, len(tabs))
	for _, t := range tabs {
		out = append(out, shown(t, decided[entityLinkBusiness.Ref{Kind: t.Kind, ID: strings.ToLower(t.Item())}], mayChange(ref, d, t.AdderUUID(), me)))
	}
	return out, nil
}

// shown is one tab as a reader sees it, its item decided e for them: a link
// whole, an item they may open with its title (or the tab's own name), and
// otherwise locked or gone, with neither. Pure.
func shown(t domain.Tab, e entityLinkBusiness.Entity, canChange bool) Tab {
	out := Tab{ID: t.UUID, Kind: t.Kind, Item: strings.ToLower(t.Item()), AddedBy: t.AdderUUID(), AddedAt: t.AddedAt, CanChange: canChange}
	switch {
	case t.Kind == domain.TabLink:
		out.URL, out.Label, out.Title = t.URL, t.Label, firstOf(t.Label, hostOf(t.URL))
	case e.Access == entityLinkBusiness.AccessOK:
		out.Label, out.Title = t.Label, firstOf(t.Label, e.Title)
	case e.Access == entityLinkBusiness.AccessGone:
		out.Gone = true
	default:
		out.Locked = true
	}
	return out
}

func firstOf(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return strings.TrimPrefix(u.Host, "www.")
}

// AddInput is a tab to add: an item by its kind and uuid, or a link and its
// name.
type AddInput struct {
	Kind  string `json:"kind"`
	Item  string `json:"item_id"`
	URL   string `json:"url"`
	Label string `json:"label"`
}

// checkAdd is in as a tab to add, cleaned, or the refusal in words. Pure.
func checkAdd(in AddInput) (domain.NewTab, error) {
	kind := strings.TrimSpace(in.Kind)
	if _, ok := itemKinds[kind]; !ok {
		return domain.NewTab{}, refuse(http.StatusBadRequest, "A tab holds a doc, a whiteboard, a table, a project or a link.")
	}
	label, err := checkLabel(in.Label)
	if err != nil {
		return domain.NewTab{}, err
	}
	if kind == domain.TabLink {
		link := strings.TrimSpace(in.URL)
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(link) > MaxURL {
			return domain.NewTab{}, refuse(http.StatusBadRequest, "That isn't a web link. Use one that starts with https://.")
		}
		return domain.NewTab{Kind: kind, URL: link, Label: label}, nil
	}
	item, err := uuid.Parse(strings.TrimSpace(in.Item))
	if err != nil {
		return domain.NewTab{}, refuse(http.StatusBadRequest, "Choose something to show in the tab.")
	}
	return domain.NewTab{Kind: kind, Item: item.String(), Label: label}, nil
}

// checkLabel is a tab's own name, trimmed, or the refusal. Pure.
func checkLabel(raw string) (string, error) {
	label := strings.Join(strings.Fields(raw), " ")
	if utf8.RuneCountInString(label) > MaxLabel {
		return "", refuse(http.StatusBadRequest, "A tab's name is at most 80 characters.")
	}
	return label, nil
}

// decideAdd is the write adding nt as by, to what the conversation holds:
// nothing when the item already has a tab, and the refusal when it holds
// Max. Pure.
func decideAdd(held domain.Held, nt domain.NewTab, by string, at time.Time) (domain.Write, error) {
	for _, t := range held.Tabs {
		if t.Kind == nt.Kind && ((nt.Kind == domain.TabLink && t.URL == nt.URL) || (nt.Kind != domain.TabLink && strings.EqualFold(t.Item(), nt.Item))) {
			return domain.Write{}, nil
		}
	}
	if len(held.Tabs) >= Max {
		return domain.Write{}, refuse(http.StatusConflict, "This conversation has 20 tabs, the most it holds. Remove one first.")
	}
	return domain.Write{Add: &nt, By: by, At: at}, nil
}

// Add pins in to ref as a tab, as who, and answers the tabs as they are now.
func Add(ctx context.Context, who *userModels.UserInfo, ref conversationBusiness.Ref, in AddInput) (Tabs, error) {
	if !tabbed(ref) {
		return Tabs{}, conversationBusiness.ErrNotFound
	}
	nt, err := checkAdd(in)
	if err != nil {
		return Tabs{}, err
	}
	d, err := resolve(ctx, who, ref)
	if err != nil {
		return Tabs{}, err
	}
	if !pinBusiness.MayPin(d) {
		return Tabs{}, cantAdd(ref, d)
	}
	if nt.Kind != domain.TabLink {
		// Only what they can open themselves: nobody pins what they can't see.
		got, err := entityLinkBusiness.ReadMany(ctx, accessBusiness.SubjectOf(who), []entityLinkBusiness.Ref{{Kind: nt.Kind, ID: nt.Item}})
		if err != nil {
			return Tabs{}, err
		}
		if len(got) != 1 || got[0].Access != entityLinkBusiness.AccessOK {
			return Tabs{}, refuse(http.StatusNotFound, "That isn't there, or you can't open it.")
		}
	}
	made, err := change(ctx, ref.Kind, ref.ID, &nt, func(held domain.Held) (domain.Write, error) {
		return decideAdd(held, nt, who.UserDgraphInfo.Uid, time.Now())
	})
	if errors.Is(err, domain.ErrNoItem) {
		return Tabs{}, refuse(http.StatusNotFound, "That isn't there, or you can't open it.")
	}
	if errors.Is(err, domain.ErrNoConversation) {
		return Tabs{}, refuse(http.StatusConflict, "Send a message here first, then add a tab.")
	}
	if err != nil {
		return Tabs{}, err
	}
	if made != "" {
		line(ctx, who, ref, conversationBusiness.LineTabAdded, made, nt.Kind, " added "+itemKinds[nt.Kind]+" as a tab.")
	}
	return listAs(ctx, who, ref, d)
}

// line writes a tab's line, a courtesy: the change stands without it.
func line(ctx context.Context, who *userModels.UserInfo, ref conversationBusiness.Ref, kind, tab, itemKind, words string) {
	l := conversationBusiness.Line{Kind: kind, Actor: who.UserDgraphInfo.Uuid, To: tab, Name: itemKind}
	if _, err := writeLine(context.WithoutCancel(ctx), ref, &who.UserDgraphInfo, l, who.UserDgraphInfo.DisplayName()+words); err != nil {
		helpers.LogErrorWithContext(ctx, "business/ConversationTab: the %s line in %s %s err: %+v", kind, ref.Kind, ref.ID, err)
	}
}

// findTab is the live tab id names in what the conversation holds: under
// this conversation (its parent), of type ConversationTab (the read keeps
// only those), or the refusal. Pure.
func findTab(held domain.Held, id string) (domain.Tab, error) {
	for _, t := range held.Tabs {
		if strings.EqualFold(t.UUID, strings.TrimSpace(id)) && t.UID != "" {
			return t, nil
		}
	}
	return domain.Tab{}, refuse(http.StatusNotFound, "That tab isn't in this conversation.")
}

// archived is the refusal of any change to an archived channel's tabs.
func archived() error {
	return refuse(http.StatusForbidden, "This channel is archived, so its tabs can't change.")
}

// owned is the tab id names, when d lets who rename or remove it: never in an
// archived channel, which is said as such (it is nobody's to change). Pure.
func owned(held domain.Held, ref conversationBusiness.Ref, d accessBusiness.Decision, id, me string) (domain.Tab, error) {
	t, err := findTab(held, id)
	if err != nil {
		return t, err
	}
	if d.Archived {
		return t, archived()
	}
	if !mayChange(ref, d, t.AdderUUID(), me) {
		return t, refuse(http.StatusForbidden, "Only the person who added this tab, or the conversation's admins, can change it.")
	}
	return t, nil
}

// Rename names tab id in ref (label "" goes back to the item's own title).
func Rename(ctx context.Context, who *userModels.UserInfo, ref conversationBusiness.Ref, id, label string) (Tabs, error) {
	if !tabbed(ref) {
		return Tabs{}, conversationBusiness.ErrNotFound
	}
	label, err := checkLabel(label)
	if err != nil {
		return Tabs{}, err
	}
	d, err := resolve(ctx, who, ref)
	if err != nil {
		return Tabs{}, err
	}
	_, err = change(ctx, ref.Kind, ref.ID, nil, func(held domain.Held) (domain.Write, error) {
		t, err := owned(held, ref, d, id, who.UserDgraphInfo.Uuid)
		if err != nil || t.Label == label {
			return domain.Write{}, err
		}
		return domain.Write{Labels: map[string]string{t.UID: label}, By: who.UserDgraphInfo.Uid, At: time.Now()}, nil
	})
	if err != nil {
		return Tabs{}, missing(err)
	}
	return listAs(ctx, who, ref, d)
}

// Remove takes tab id out of ref.
func Remove(ctx context.Context, who *userModels.UserInfo, ref conversationBusiness.Ref, id string) (Tabs, error) {
	if !tabbed(ref) {
		return Tabs{}, conversationBusiness.ErrNotFound
	}
	d, err := resolve(ctx, who, ref)
	if err != nil {
		return Tabs{}, err
	}
	var gone domain.Tab
	_, err = change(ctx, ref.Kind, ref.ID, nil, func(held domain.Held) (domain.Write, error) {
		t, err := owned(held, ref, d, id, who.UserDgraphInfo.Uuid)
		if err != nil {
			return domain.Write{}, err
		}
		gone = t
		return domain.Write{Remove: []string{t.UID}, By: who.UserDgraphInfo.Uid, At: time.Now()}, nil
	})
	if err != nil {
		return Tabs{}, missing(err)
	}
	line(ctx, who, ref, conversationBusiness.LineTabRemoved, gone.UUID, gone.Kind, " removed "+itemKinds[gone.Kind]+" from the tabs.")
	return listAs(ctx, who, ref, d)
}

// decideOrder ranks the tabs as ids say: those named first, in that order,
// then the rest as they were. An id the conversation doesn't hold is
// refused. Pure.
func decideOrder(held domain.Held, ids []string, by string, at time.Time) (domain.Write, error) {
	ranks := map[string]int{}
	placed := map[string]bool{}
	next := 1
	for _, id := range ids {
		t, err := findTab(held, id)
		if err != nil {
			return domain.Write{}, err
		}
		if placed[t.UID] {
			continue
		}
		placed[t.UID] = true
		ranks[t.UID] = next
		next++
	}
	for _, t := range held.Tabs {
		if !placed[t.UID] {
			ranks[t.UID] = next
			next++
		}
	}
	for _, t := range held.Tabs {
		if ranks[t.UID] == t.Rank {
			delete(ranks, t.UID)
		}
	}
	return domain.Write{Ranks: ranks, By: by, At: at}, nil
}

// Reorder puts ref's tabs in the order ids say, as who.
func Reorder(ctx context.Context, who *userModels.UserInfo, ref conversationBusiness.Ref, ids []string) (Tabs, error) {
	if !tabbed(ref) {
		return Tabs{}, conversationBusiness.ErrNotFound
	}
	if len(ids) > Max {
		return Tabs{}, refuse(http.StatusBadRequest, "A conversation holds at most 20 tabs.")
	}
	d, err := resolve(ctx, who, ref)
	if err != nil {
		return Tabs{}, err
	}
	if !pinBusiness.MayPin(d) {
		return Tabs{}, cantAdd(ref, d)
	}
	_, err = change(ctx, ref.Kind, ref.ID, nil, func(held domain.Held) (domain.Write, error) {
		return decideOrder(held, ids, who.UserDgraphInfo.Uid, time.Now())
	})
	if err != nil {
		return Tabs{}, missing(err)
	}
	return listAs(ctx, who, ref, d)
}

// missing is a change's error, a conversation the graph has no node for (so
// no tabs) as the tab not being there.
func missing(err error) error {
	if errors.Is(err, domain.ErrNoConversation) {
		return refuse(http.StatusNotFound, "That tab isn't in this conversation.")
	}
	return err
}
