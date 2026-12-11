package domain

// DocEvents picks one doc's rows in the admin audit log's "docs" record, $1
// the doc's uuid ('docs' is models/postgres/AdminAudit CategoryDocs, written
// out here since domain never imports models). Migration 470's index on
// (metadata ->> 'resource_uuid', seq DESC) answers it newest first.
// models/postgres/AdminAudit ListDocEvents runs it.
const DocEvents = `category = 'docs' AND (metadata ->> 'resource_uuid') = $1`
