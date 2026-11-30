// Package domain holds the item labels' query text; models/postgres/Label
// runs it.
package domain

// SourcesOf is the item the live label of each of items ($2, uuid[]) of kind
// $1 came with, for those whose label came with one: item_uuid, from_kind,
// from_uuid.
const SourcesOf = `SELECT item_uuid, from_kind, from_uuid FROM item_labels
	WHERE kind = $1 AND item_uuid = ANY($2) AND unset_at IS NULL AND from_uuid IS NOT NULL`

// UnsetItems takes the live label off each of items ($2, uuid[]) of kind $1,
// stamped $3 by $4.
const UnsetItems = `UPDATE item_labels SET unset_at = $3, unset_by = $4
	WHERE kind = $1 AND item_uuid = ANY($2) AND unset_at IS NULL`

// SetItems puts on each item ($3, uuid[]) of kind $1 its label ($4, uuid[])
// as the row $2 (uuid[]), set by $5 at $6, with the item its label came with
// ($7 kind and $8 uuid, text[]; empty for none). Every item's live label is
// taken off first (UnsetItems), as one change.
const SetItems = `INSERT INTO item_labels (id, kind, item_uuid, label_id, set_by, set_at, from_kind, from_uuid)
	SELECT p.id, $1::varchar, p.item, p.label, $5::uuid, $6::timestamptz, NULLIF(p.from_kind, ''), NULLIF(p.from_uuid, '')::uuid
	FROM unnest($2::uuid[], $3::uuid[], $4::uuid[], $7::text[], $8::text[]) AS p(id, item, label, from_kind, from_uuid)`
