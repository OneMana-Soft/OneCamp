package domain

// Who a doc's body @mentions, kept on the doc's one Mention node in the graph
// (mention_doc_uuid, mention_doc), the store every other mention is in (store
// audit D1). business/Doc docMentions.go keeps it on each save of the body;
// the move (business/Doc mentionMove.go) copies what resource_mentions and
// resource_mention_syncs kept before, and nothing else reads them.
//
// A doc-body mention reaches the Inbox as its notice (the doc.mentioned
// event, business/Follow), so the Inbox's graph reads of mentions
// (domain/Activity, which ask for has(mention_chat|post|comment)) never list
// the doc's node too.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/models/dgexec"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// BodyMentions is what keeping a doc body's mentions found.
type BodyMentions struct {
	// Added is the people the body newly mentions: on the node now and not
	// before (on the node, or, for a doc with no node yet, in the rows
	// Postgres kept: OldMentions). Only people in the graph are kept, so only
	// they are told.
	Added []string
	// First says the doc's mentions were never kept: no Mention node, and no
	// rows Postgres kept for it.
	First bool
	// Since is when docs' mentions began to be kept (migration 344), for a
	// First keeping; zero when that isn't known.
	Since time.Time
}

// OldMentionsRead reads what Postgres kept of one doc's mentions before the
// graph did (OldMentionsOf); KeepBodyMentions calls it only for a doc with no
// Mention node.
type OldMentionsRead func(ctx context.Context, docUUID string) (OldMentions, error)

// mentionNodeRead reads, in one request, a doc's Mention node with whom it
// names, the doc, and the people a body mentions (usersOf).
const mentionNodeRead = `query BodyMentions($doc: string) {
	m(func: eq(mention_doc_uuid, $doc), first: 1) { uid mention_users { uid user_uuid } }
	d(func: eq(doc_uuid, $doc), first: 1) { uid }
	%s
}`

type mentionNodeGot struct {
	M []struct {
		Uid   string `json:"uid"`
		Users []struct {
			Uid  string `json:"uid"`
			UUID string `json:"user_uuid"`
		} `json:"mention_users"`
	} `json:"m"`
	D []struct {
		Uid string `json:"uid"`
	} `json:"d"`
	U []struct {
		Uid  string `json:"uid"`
		UUID string `json:"user_uuid"`
	} `json:"u"`
}

// usersOf is the block that reads the people ids name, by uuid; "" for none.
// ids are canonical uuids (canonicalUUIDs), so the list is safe to inline.
func usersOf(block string, ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	list, _ := json.Marshal(ids)
	return block + `(func: eq(user_uuid, ` + string(list) + `)) { uid user_uuid }`
}

// canonicalUUIDs is people as canonical uuids, each once, in order; ids that
// aren't uuids are left out. Pure.
func canonicalUUIDs(people []string) []string {
	out := make([]string, 0, len(people))
	seen := map[string]bool{}
	for _, s := range people {
		u, err := uuid.Parse(s)
		if err != nil || seen[u.String()] {
			continue
		}
		seen[u.String()] = true
		out = append(out, u.String())
	}
	return out
}

// KeepBodyMentions makes the doc's Mention node name the people its body
// mentions now, and answers whom it adds and whether the doc had no node. One
// read and one write, in one transaction (dgexec.InTxn): two saves at once
// both write the node (mention_doc_uuid is @upsert, mention_updated_at is one
// value), so one is retried and sees the other's people, and a person is new
// to one save only. A doc whose body mentions nobody still gets its node, the
// record that its mentions have been kept.
//
// A doc with no node yet may be one whose mentions Postgres kept and the move
// (business/Doc mentionMove.go) hasn't copied: old reads that doc's rows,
// once, on this first keeping only, and the people in them are what it
// mentioned before, so only the rest are Added. Whichever of this and the
// move makes the node first, the other finds it (mention_doc_uuid is
// @upsert): no second node, nobody told twice. An error reading them writes
// nothing, so the next save tries again.
func KeepBodyMentions(ctx context.Context, docUUID string, people []string, old OldMentionsRead) (BodyMentions, error) {
	ids := canonicalUUIDs(people)
	q := fmt.Sprintf(mentionNodeRead, usersOf("u", ids))
	var out BodyMentions
	err := dgexec.InTxn(ctx, func(tx *dgexec.Txn) error {
		out = BodyMentions{}
		got, err := dgexec.ReadIn[mentionNodeGot](tx, q, map[string]string{"$doc": docUUID})
		if err != nil {
			return err
		}
		uidOf := map[string]string{}
		for _, u := range got.U {
			if _, ok := uidOf[u.UUID]; !ok && u.Uid != "" {
				uidOf[u.UUID] = u.Uid
			}
		}
		now := time.Now().UTC()
		if len(got.M) == 0 {
			var before OldMentions
			if old != nil {
				if before, err = old(ctx, docUUID); err != nil {
					return err
				}
			}
			had := map[string]bool{}
			for _, id := range canonicalUUIDs(before.Users) {
				had[id] = true
			}
			out.First, out.Since = !before.Kept, before.Since
			node := map[string]any{"uid": "_:m", "dgraph.type": "Mention", "mention_doc_uuid": docUUID,
				"mention_created_at": now, "mention_updated_at": now}
			if len(got.D) > 0 {
				node["mention_doc"] = map[string]string{"uid": got.D[0].Uid}
			}
			var users []map[string]string
			for _, id := range ids {
				if uid, ok := uidOf[id]; ok {
					users = append(users, map[string]string{"uid": uid})
					if !had[id] {
						out.Added = append(out.Added, id)
					}
				}
			}
			if len(users) > 0 {
				node["mention_users"] = users
			}
			_, err = tx.Mutate("", nil, dgexec.Mutation{Set: node})
			return err
		}
		m := got.M[0]
		keep := map[string]bool{}
		for _, id := range ids {
			keep[id] = true
		}
		had := map[string]bool{}
		var set, del strings.Builder
		for _, u := range m.Users {
			had[u.UUID] = true
			if !keep[u.UUID] {
				fmt.Fprintf(&del, "<%s> <mention_users> <%s> .\n", m.Uid, u.Uid)
			}
		}
		for _, id := range ids {
			if uid, ok := uidOf[id]; ok && !had[id] {
				fmt.Fprintf(&set, "<%s> <mention_users> <%s> .\n", m.Uid, uid)
				out.Added = append(out.Added, id)
			}
		}
		if set.Len() == 0 && del.Len() == 0 {
			return nil
		}
		fmt.Fprintf(&set, "<%s> <mention_updated_at> %q .\n", m.Uid, now.Format(time.RFC3339Nano))
		_, err = tx.Mutate("", nil, dgexec.Mutation{SetNQuads: set.String(), DelNQuads: del.String()})
		return err
	})
	if err != nil {
		return BodyMentions{}, err
	}
	return out, nil
}

// OldMentions is what Postgres kept of one doc's mentions before the graph
// did, read for the doc's first keeping in the graph.
type OldMentions struct {
	// Kept says Postgres kept the doc's mentions: a resource_mention_syncs
	// marker, or resource_mentions rows.
	Kept bool
	// Users is the people its body mentioned (resource_mentions).
	Users []string
	// Since is when docs' mentions began to be kept (migration 344,
	// resource_mention_tracking); zero when that isn't known.
	Since time.Time
}

// oldMentionsOf is one doc's old rows and when docs' mentions began to be
// kept, in one read by the doc's uuid (both tables' primary keys).
const oldMentionsOf = `
SELECT (SELECT since FROM resource_mention_tracking WHERE resource_kind = 'doc'),
       EXISTS (SELECT 1 FROM resource_mention_syncs WHERE resource_kind = 'doc' AND resource_uuid = $1),
       COALESCE((SELECT array_agg(user_uuid::text ORDER BY user_uuid) FROM resource_mentions
                  WHERE resource_kind = 'doc' AND resource_uuid = $1), '{}')`

// OldMentionsOf is what Postgres kept of the doc's mentions before the graph
// did: one read.
func OldMentionsOf(ctx context.Context, docUUID string) (OldMentions, error) {
	o, _, err := pgexec.QueryOne(ctx, oldMentionsOf, func(r pgexec.Row) (o OldMentions, err error) {
		var since *time.Time // nil when no tracking row
		var users []string
		if err = r.Scan(&since, &o.Kept, pgexec.Array(&users)); err != nil {
			return
		}
		o.Users = users
		if since != nil {
			o.Since = *since
		}
		o.Kept = o.Kept || len(users) > 0
		return
	}, docUUID)
	return o, err
}

// OldDocMentions is one doc's mentions as Postgres kept them before the graph
// did: the people its body mentioned (resource_mentions), or none for a doc
// whose mentions were kept and mention nobody (resource_mention_syncs).
type OldDocMentions struct {
	Doc   string
	Users []string
}

// oldDocMentionsAfter is a page of the docs Postgres kept mentions for, after
// $1 in uuid order, each with its people: one read per page.
const oldDocMentionsAfter = `
SELECT d.resource_uuid,
       COALESCE(array_agg(m.user_uuid::text ORDER BY m.user_uuid) FILTER (WHERE m.user_uuid IS NOT NULL), '{}')
  FROM (SELECT resource_uuid FROM resource_mention_syncs WHERE resource_kind = 'doc' AND resource_uuid > $1
        UNION
        SELECT resource_uuid FROM resource_mentions WHERE resource_kind = 'doc' AND resource_uuid > $1
        ORDER BY 1 LIMIT $2) d
  LEFT JOIN resource_mentions m ON m.resource_kind = 'doc' AND m.resource_uuid = d.resource_uuid
 GROUP BY d.resource_uuid
 ORDER BY d.resource_uuid`

// OldDocMentionsAfter is up to limit docs Postgres kept mentions for, after
// the doc after in uuid order ("" for the first page).
func OldDocMentionsAfter(ctx context.Context, after string, limit int) ([]OldDocMentions, error) {
	return pgexec.Query(ctx, oldDocMentionsAfter, func(r pgexec.Row) (o OldDocMentions, err error) {
		var users []string
		err = r.Scan(&o.Doc, pgexec.Array(&users))
		o.Users = users
		return
	}, after, limit)
}

// MoveDocMentions gives each doc in docs that has no Mention node one, naming
// the people Postgres kept for it (nobody, for the record that its mentions
// were kept): one upsert request for the page. A doc that has a node keeps it
// as it is (a save since the upgrade wrote it, or an earlier move), so a
// second run changes nothing. Answers how many nodes it made.
func MoveDocMentions(ctx context.Context, docs []OldDocMentions) (int, error) {
	if len(docs) == 0 {
		return 0, nil
	}
	var q strings.Builder
	q.WriteString("query {\n")
	muts := make([]dgexec.Mutation, 0, len(docs))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for i, d := range docs {
		doc, _ := json.Marshal(d.Doc)
		fmt.Fprintf(&q, "m%d as var(func: eq(mention_doc_uuid, %s))\nd%d as var(func: eq(doc_uuid, %s))\n", i, doc, i, doc)
		var set strings.Builder
		fmt.Fprintf(&set, "_:n%d <dgraph.type> \"Mention\" .\n_:n%d <mention_doc_uuid> %s .\n", i, i, doc)
		fmt.Fprintf(&set, "_:n%d <mention_created_at> %q .\n_:n%d <mention_updated_at> %q .\n", i, now, i, now)
		fmt.Fprintf(&set, "_:n%d <mention_doc> uid(d%d) .\n", i, i)
		if ids := canonicalUUIDs(d.Users); len(ids) > 0 {
			q.WriteString(usersOf(fmt.Sprintf("u%d as var", i), ids) + "\n")
			fmt.Fprintf(&set, "_:n%d <mention_users> uid(u%d) .\n", i, i)
		}
		muts = append(muts, dgexec.Mutation{SetNQuads: set.String(), Cond: fmt.Sprintf("@if(eq(len(m%d), 0))", i)})
	}
	q.WriteString("}")
	resp, err := dgexec.Mutate(ctx, q.String(), nil, muts...)
	if err != nil {
		return 0, err
	}
	made := 0
	for k := range resp.GetUids() {
		if strings.HasPrefix(k, "n") {
			made++
		}
	}
	return made, nil
}
