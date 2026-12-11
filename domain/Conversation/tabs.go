package domain

// A conversation's tabs, as the graph holds them (chat B16, read and decided
// by business/ConversationTab): a channel's ch_tabs and a group's dm_tabs are
// ConversationTab nodes, each with its item (tab_node, the edge to a Doc,
// Board or Project; tab_target, a table's uuid; tab_url, a link), its own
// name, its rank and who added it. Nothing here reads an item's title or
// decides who may see what: the business package decides every tab's item for
// its reader before any of it is answered.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/models/dgexec"
	"github.com/google/uuid"
)

// The kinds of item a tab holds. Never renamed once shipped: the web app
// names them alike (lib/conversation/tabs.ts).
const (
	TabDoc     = "doc"
	TabBoard   = "board"
	TabTable   = "table"
	TabProject = "project"
	TabLink    = "link"
)

// MaxTabs is the most live tabs a conversation holds (business/ConversationTab
// refuses an add past it, and Change keeps two adds at once from passing it),
// so the tabs read names it as its first: it sees every live tab, and at the
// cap it sees MaxTabs of them, which is all an add needs to be refused.
const MaxTabs = 20

// ErrNoItem is a tab added for an item the graph doesn't hold as that kind.
var ErrNoItem = errors.New("conversation: no such item of that kind")

// tabNode is the item a tab's tab_node reaches, by its uuid predicate: one of
// the three is set, the one of the node's own type.
type tabNode struct {
	Doc     string `json:"doc_uuid,omitempty"`
	Board   string `json:"board_uuid,omitempty"`
	Project string `json:"project_uuid,omitempty"`
}

// Tab is one live tab as the graph holds it.
type Tab struct {
	UID     string     `json:"uid"`
	UUID    string     `json:"tab_uuid"`
	Kind    string     `json:"tab_kind"`
	Node    *tabNode   `json:"tab_node,omitempty"`
	Target  string     `json:"tab_target,omitempty"`
	URL     string     `json:"tab_url,omitempty"`
	Label   string     `json:"tab_label,omitempty"`
	Rank    int        `json:"tab_rank"`
	AddedAt *time.Time `json:"tab_added_at,omitempty"`
	AddedBy *struct {
		UID  string `json:"uid"`
		UUID string `json:"user_uuid"`
	} `json:"tab_added_by,omitempty"`
}

// Item is the uuid of the item the tab holds ("" for a link): its node's for
// a doc, board or project, its tab_target for a table. Pure.
func (t Tab) Item() string {
	switch t.Kind {
	case TabTable:
		return t.Target
	case TabLink:
		return ""
	}
	if t.Node == nil {
		return ""
	}
	switch t.Kind {
	case TabDoc:
		return t.Node.Doc
	case TabBoard:
		return t.Node.Board
	case TabProject:
		return t.Node.Project
	}
	return ""
}

// AdderUUID is who added the tab, "" when unknown. Pure.
func (t Tab) AdderUUID() string {
	if t.AddedBy == nil {
		return ""
	}
	return t.AddedBy.UUID
}

// convRoot is the id predicate, the type and the tabs edge of a conversation
// of kind ("channel" or "group"), ok false for a kind that holds no tabs.
// Pure.
func convRoot(kind string) (idPred, typ, edge string, ok bool) {
	switch kind {
	case "channel":
		return "ch_uuid", "Channel", "ch_tabs", true
	case "group":
		return "dm_grouping_id", "Dm", "dm_tabs", true
	}
	return "", "", "", false
}

// tabFields is what a tab read answers: never an item's title.
const tabFields = `uid
			tab_uuid
			tab_kind
			tab_node { doc_uuid board_uuid project_uuid }
			tab_target
			tab_url
			tab_label
			tab_rank
			tab_added_at
			tab_added_by { uid user_uuid }`

// tabsQuery is the one read of a conversation's live tabs, in rank order
// (older first on a tie), at most MaxTabs of them, with the conversation's
// uid. Pure.
func tabsQuery(kind string) (string, bool) {
	idPred, typ, edge, ok := convRoot(kind)
	if !ok {
		return "", false
	}
	// The type filter follows the root's parentheses (DQL refuses one inside
	// them), and an edge's order comes before its filter, as DQL reads them.
	return `query tabs($id: string) {
		conv(func: eq(` + idPred + `, $id)) @filter(type(` + typ + `)) {
			uid
			tabs: ` + edge + ` (orderasc: tab_rank, orderasc: tab_added_at, first: ` + strconv.Itoa(MaxTabs) + `) @filter(type(ConversationTab) AND NOT has(tab_removed_at)) {
			` + tabFields + `
			}
		}
	}`, true
}

// itemQuery finds the node of a doc, board or project by its uuid, of its own
// type only. Pure.
func itemQuery(kind string) (string, bool) {
	var root, typ string
	switch kind {
	case TabDoc:
		root, typ = "eq(doc_uuid, $item)", "Doc"
	case TabBoard:
		root, typ = "eq(board_uuid, $item)", "Board"
	case TabProject:
		root, typ = "eq(project_uuid, $item)", "Project"
	default:
		return "", false
	}
	return `query item($item: string) { item(func: ` + root + `, first: 1) @filter(type(` + typ + `)) { uid } }`, true
}

type tabsRead struct {
	Conv []struct {
		UID  string `json:"uid"`
		Tabs []Tab  `json:"tabs"`
	} `json:"conv"`
}

// Held is a conversation's live tabs as one read found them.
type Held struct {
	ConvUID string
	// IDPred and ID are the conversation's own id predicate (ch_uuid or
	// dm_grouping_id) and the id the read found it by, which every write sets
	// again (writeOf).
	IDPred string
	ID     string
	// Edge is the conversation's tabs predicate (ch_tabs or dm_tabs).
	Edge string
	Tabs []Tab
}

func readHeld(read func(q string, vars map[string]string) (tabsRead, error), kind, id string) (Held, error) {
	q, ok := tabsQuery(kind)
	idPred, _, edge, _ := convRoot(kind)
	if !ok || strings.TrimSpace(id) == "" {
		return Held{}, ErrNoConversation
	}
	got, err := read(q, map[string]string{"$id": id})
	if err != nil {
		return Held{}, err
	}
	if len(got.Conv) == 0 || got.Conv[0].UID == "" {
		return Held{}, ErrNoConversation
	}
	return Held{ConvUID: got.Conv[0].UID, IDPred: idPred, ID: id, Edge: edge, Tabs: got.Conv[0].Tabs}, nil
}

// Tabs is the conversation's live tabs, in one read. ErrNoConversation when
// the graph doesn't hold it.
func Tabs(ctx context.Context, kind, id string) (Held, error) {
	return readHeld(func(q string, vars map[string]string) (tabsRead, error) {
		return dgexec.Read[tabsRead](ctx, q, vars)
	}, kind, id)
}

// NewTab is a tab to add: its kind, its item's uuid (a doc's, board's,
// project's or table's) or its link, and its name.
type NewTab struct {
	Kind  string
	Item  string
	URL   string
	Label string
}

// Write is what a change does to a conversation's tabs, decided from what it
// held: add one, name some, rank some, remove some (by uid, each one of
// Held's), all as By (a graph uid) at At.
type Write struct {
	Add    *NewTab
	Labels map[string]string
	Ranks  map[string]int
	Remove []string
	By     string
	At     time.Time
}

// empty is whether w changes nothing. Pure.
func (w Write) empty() bool {
	return w.Add == nil && len(w.Labels) == 0 && len(w.Ranks) == 0 && len(w.Remove) == 0
}

// Change reads the conversation's live tabs and, for an add of a doc, board
// or project, its item's node (of that type only), hands them to decide, and
// writes what it answers, in one transaction. Dgraph aborts a commit only when
// a concurrent one wrote the same key, and two new tabs under the [uid] tabs
// edge are different keys; so every write also sets the conversation's own id
// again on its node (writeOf), one key all changes to its tabs share. Of two
// changes at once the later commit is aborted, and InTxn runs it again on what
// the other wrote: what decide saw is still so when its write lands, so the
// cap, one tab per item and the order hold against a concurrent change.
// decide's error is returned as it is, with nothing written. It answers the
// new tab's uuid for an add.
func Change(ctx context.Context, kind, id string, add *NewTab, decide func(Held) (Write, error)) (string, error) {
	var made string
	err := dgexec.InTxn(ctx, func(tx *dgexec.Txn) error {
		made = ""
		held, err := readHeld(func(q string, vars map[string]string) (tabsRead, error) {
			return dgexec.ReadIn[tabsRead](tx, q, vars)
		}, kind, id)
		if err != nil {
			return err
		}
		nodeUID := ""
		if add != nil && add.Kind != TabTable && add.Kind != TabLink {
			q, ok := itemQuery(add.Kind)
			if !ok {
				return ErrNoItem
			}
			got, err := dgexec.ReadIn[struct {
				Item []struct {
					UID string `json:"uid"`
				} `json:"item"`
			}](tx, q, map[string]string{"$item": add.Item})
			if err != nil {
				return err
			}
			if len(got.Item) == 0 || got.Item[0].UID == "" {
				return ErrNoItem
			}
			nodeUID = got.Item[0].UID
		}
		w, err := decide(held)
		if err != nil {
			return err
		}
		if w.empty() {
			return nil
		}
		set, uuidMade := writeOf(held, w, nodeUID)
		made = uuidMade
		_, err = tx.Mutate("", nil, dgexec.Mutation{Set: set})
		return err
	})
	return made, err
}

// writeOf is w as one set mutation on the conversation's node: its own id
// set again (the key every change to its tabs writes, so two at once can't
// both land: Change), the new tab (a blank node) under its tabs edge, and the
// changes to tabs it holds, each by its uid; and the new tab's uuid. Pure but
// for the uuid it makes.
func writeOf(held Held, w Write, nodeUID string) ([]map[string]any, string) {
	conv := map[string]any{"uid": held.ConvUID, held.IDPred: held.ID}
	out := []map[string]any{conv}
	made := ""
	at := w.At.UTC().Format(time.RFC3339Nano)
	if w.Add != nil {
		made = uuid.NewString()
		tab := map[string]any{
			"uid":          "_:tab",
			"dgraph.type":  "ConversationTab",
			"tab_uuid":     made,
			"tab_kind":     w.Add.Kind,
			"tab_rank":     nextRank(held.Tabs),
			"tab_added_at": at,
			"tab_added_by": map[string]any{"uid": w.By},
		}
		switch {
		case nodeUID != "":
			tab["tab_node"] = map[string]any{"uid": nodeUID}
		case w.Add.Kind == TabTable:
			tab["tab_target"] = strings.ToLower(w.Add.Item)
		case w.Add.Kind == TabLink:
			tab["tab_url"] = w.Add.URL
		}
		if w.Add.Label != "" {
			tab["tab_label"] = w.Add.Label
		}
		conv[held.Edge] = []map[string]any{tab}
	}
	byUID := map[string]map[string]any{}
	node := func(uid string) map[string]any {
		if n, ok := byUID[uid]; ok {
			return n
		}
		n := map[string]any{"uid": uid}
		byUID[uid] = n
		out = append(out, n)
		return n
	}
	for uid, label := range w.Labels {
		node(uid)["tab_label"] = label
	}
	for uid, rank := range w.Ranks {
		node(uid)["tab_rank"] = rank
	}
	for _, uid := range w.Remove {
		n := node(uid)
		n["tab_removed_at"] = at
		n["tab_removed_by"] = map[string]any{"uid": w.By}
	}
	return out, made
}

// nextRank is the rank after every tab's: a new tab goes last. Pure.
func nextRank(tabs []Tab) int {
	top := 0
	for _, t := range tabs {
		top = max(top, t.Rank)
	}
	return top + 1
}
