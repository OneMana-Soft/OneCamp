package entityLinkDomain

// The one link writer (AddLink, RemoveLink and every batch) and the event
// links' one reader (EventLinks). A task or a project links docs and boards;
// an event (store audit D3) links docs, boards and tasks on its CalEvent
// node, which the calendar's projection keeps for the rest
// (business/Calendar graphNodes.go: the work graph's Kept edges, never
// rewritten by a re-projection). An event's links carry when they were put
// on (the added_at facet), so they read in that order.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/models/dgexec"
)

// Link is one link a source carries: a doc, a board or (an event's) a task,
// by uuid, put on at At (an event's; zero for a task's or a project's).
type Link struct {
	Source string
	Kind   string
	ID     string
	At     time.Time
}

// eventRefKinds are the kinds an event links, in the order its links read
// when put on at the same time.
var eventRefKinds = []string{RefDoc, RefBoard, RefTask}

// linkRequest is the one upsert that puts links on their sources of
// sourceType (remove: takes them off). Each source is found once by its uuid
// (a task or a project only while live; an event's node is made, as a
// CalEvent, when it has none) and each link's ref by its uuid (live, but an
// event's: the calendar decides what may be put on it); a link's mutation
// fires only when its ref is there (and a task's or project's source). The
// blocks "had" and "found" answer, from before the write, what the sources
// carried and which refs are there. Pure.
func linkRequest(sourceType string, links []Link, remove bool) (string, []dgexec.Mutation, error) {
	srcPred, ok := sourceUUIDPredicate(sourceType)
	if !ok {
		return "", nil, fmt.Errorf("invalid source type %q", sourceType)
	}
	event := sourceType == SourceEvent
	var qb strings.Builder
	var muts []dgexec.Mutation
	srcVar, refs := map[string]string{}, map[string][]string{}
	var srcs []string
	for i, l := range links {
		refPred, ok := refUUIDPredicate(l.Kind)
		if !ok || (l.Kind == RefTask && !event) {
			return "", nil, fmt.Errorf("invalid reference type %q", l.Kind)
		}
		src := strings.ToLower(l.Source)
		s, seen := srcVar[src]
		if !seen {
			s = fmt.Sprintf("s%d", len(srcVar))
			srcVar[src] = s
			srcs = append(srcs, src)
			fmt.Fprintf(&qb, "\t%s as var(func: eq(%s, %q))", s, srcPred, src)
			if !event {
				fmt.Fprintf(&qb, " @filter(%s)", notDeleted(sourceDeletedPredicate(sourceType)))
			}
			qb.WriteString("\n")
		}
		r := fmt.Sprintf("r%d", i)
		fmt.Fprintf(&qb, "\t%s as var(func: eq(%s, %q))", r, refPred, strings.ToLower(l.ID))
		if !event {
			fmt.Fprintf(&qb, " @filter(%s)", notDeleted(refDeletedPredicate(l.Kind)))
		}
		qb.WriteString("\n")
		refs[l.Kind] = append(refs[l.Kind], l.ID)
		edge := fmt.Sprintf("uid(%s) <%s> uid(%s)", s, edgePredicate(l.Kind), r)
		m := dgexec.Mutation{Cond: fmt.Sprintf("@if(gt(len(%s), 0) AND gt(len(%s), 0))", s, r)}
		switch {
		case remove:
			m.DelNQuads = edge + " .\n"
		case event:
			m.Cond = fmt.Sprintf("@if(gt(len(%s), 0))", r)
			at := ""
			if !l.At.IsZero() {
				at = " (added_at=" + l.At.UTC().Format(time.RFC3339Nano) + ")"
			}
			m.SetNQuads = fmt.Sprintf("uid(%s) <cal_event_uuid> %q .\nuid(%s) <dgraph.type> \"CalEvent\" .\n%s%s .\n", s, src, s, edge, at)
		default:
			m.SetNQuads = edge + " .\n"
		}
		muts = append(muts, m)
	}
	if ids := dgraphquery.UUIDList(srcs); ids != "" {
		fmt.Fprintf(&qb, "\thad(func: eq(%s, [%s])) { src: %s %s }\n", srcPred, ids, srcPred, linkFields(""))
	}
	for _, k := range eventRefKinds {
		if ids := dgraphquery.UUIDList(refs[k]); ids != "" {
			pred, _ := refUUIDPredicate(k)
			fmt.Fprintf(&qb, "\tfound_%s(func: eq(%s, [%s])) { u: %s }\n", k, pred, ids, pred)
		}
	}
	return "query {\n" + qb.String() + "}", muts, nil
}

// linkFields is the link edges a source's block reads, each target by its
// uuid, with facets (an event's added_at) when asked.
func linkFields(facets string) string {
	return fmt.Sprintf("linked_docs %[1]s { doc_uuid } linked_boards %[1]s { board_uuid } linked_tasks %[1]s { task_uuid }", facets)
}

// linkedNode is one source as linkFields reads it.
type linkedNode struct {
	Src       string       `json:"src"`
	EventUUID string       `json:"cal_event_uuid"`
	Docs      []linkTarget `json:"linked_docs"`
	Boards    []linkTarget `json:"linked_boards"`
	Tasks     []linkTarget `json:"linked_tasks"`
}

type linkTarget struct {
	Doc     string    `json:"doc_uuid"`
	Board   string    `json:"board_uuid"`
	Task    string    `json:"task_uuid"`
	DocAt   time.Time `json:"linked_docs|added_at"`
	BoardAt time.Time `json:"linked_boards|added_at"`
	TaskAt  time.Time `json:"linked_tasks|added_at"`
}

// links is n's links from source, in the order put on (then docs, boards,
// tasks). Pure.
func (n linkedNode) links(source string) []Link {
	var out []Link
	for _, t := range n.Docs {
		out = append(out, Link{Source: source, Kind: RefDoc, ID: t.Doc, At: t.DocAt})
	}
	for _, t := range n.Boards {
		out = append(out, Link{Source: source, Kind: RefBoard, ID: t.Board, At: t.BoardAt})
	}
	for _, t := range n.Tasks {
		out = append(out, Link{Source: source, Kind: RefTask, ID: t.Task, At: t.TaskAt})
	}
	slices.SortStableFunc(out, func(a, b Link) int { return a.At.Compare(b.At) })
	return out
}

// PutLinks puts links on their sources of sourceType (remove: takes them
// off) in one request, and answers the ones that changed: put on, whose ref
// is there and which weren't on already; taken off, which were on. An edge
// is never doubled (a link already on is kept as it is).
func PutLinks(ctx context.Context, sourceType string, links []Link, remove bool) ([]Link, error) {
	if len(links) == 0 {
		return nil, nil
	}
	q, muts, err := linkRequest(sourceType, links, remove)
	if err != nil {
		return nil, err
	}
	res, err := dgexec.Mutate(ctx, q, nil, muts...)
	if err != nil {
		return nil, fmt.Errorf("entity links: %s links: %w", sourceType, err)
	}
	var got struct {
		Had   []linkedNode         `json:"had"`
		Docs  []struct{ U string } `json:"found_doc"`
		Board []struct{ U string } `json:"found_board"`
		Tasks []struct{ U string } `json:"found_task"`
	}
	if raw := res.GetJson(); len(raw) > 0 {
		if err := json.Unmarshal(raw, &got); err != nil {
			return nil, fmt.Errorf("entity links: %s links' answer: %w", sourceType, err)
		}
	}
	on, found := map[Link]bool{}, map[Link]bool{}
	for _, n := range got.Had {
		for _, l := range n.links(n.Src) {
			on[Link{Source: l.Source, Kind: l.Kind, ID: l.ID}] = true
		}
	}
	for kind, list := range map[string][]struct{ U string }{RefDoc: got.Docs, RefBoard: got.Board, RefTask: got.Tasks} {
		for _, f := range list {
			found[Link{Kind: kind, ID: f.U}] = true
		}
	}
	var changed []Link
	for _, l := range links {
		key := Link{Source: strings.ToLower(l.Source), Kind: l.Kind, ID: strings.ToLower(l.ID)}
		was := on[key]
		if (remove && was) || (!remove && !was && found[Link{Kind: key.Kind, ID: key.ID}]) {
			changed = append(changed, l)
			on[key] = !remove
		}
	}
	return changed, nil
}

// EventLinks is each of events' links, by its uuid, in the order put on: one
// read for the list. Every link, whoever may open it: the calendar decides
// what each reader sees (business/Calendar opensRefs).
func EventLinks(ctx context.Context, events []string) (map[string][]Link, error) {
	ids := dgraphquery.UUIDList(events)
	if ids == "" {
		return map[string][]Link{}, nil
	}
	q := fmt.Sprintf("{ q(func: eq(cal_event_uuid, [%s])) { cal_event_uuid %s } }", ids, linkFields("@facets(added_at)"))
	got, err := dgexec.List[linkedNode](ctx, q, nil, "q")
	if err != nil {
		return nil, fmt.Errorf("entity links: events' links: %w", err)
	}
	out := make(map[string][]Link, len(got))
	for _, n := range got {
		out[n.EventUUID] = append(out[n.EventUUID], n.links(n.EventUUID)...)
	}
	return out, nil
}
