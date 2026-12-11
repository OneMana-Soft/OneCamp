package tableDomain

// Record templates (airtable-17, tables B15, migration 647): a table's named
// row templates, run by models/postgres/DataTable rowTemplates.go. Every
// statement names the table the route names (a template id from the client is
// never trusted on its own: another table's answers as none) and the
// templates not deleted.

// rowTemplateCols are a template's columns, as every read and write returns
// them.
const rowTemplateCols = `id, table_id, name, cells, position, created_by, created_at, updated_at`

// rowTemplateLive is template $1 of table $2, not deleted.
const rowTemplateLive = `WHERE id = $1 AND table_id = $2 AND deleted_at IS NULL`

// RowTemplatesSQL is table $1's live templates in their order, at most $2
// (the cap a table keeps), on idx_data_table_row_templates_live_name.
const RowTemplatesSQL = `SELECT ` + rowTemplateCols + ` FROM data_table_row_templates
WHERE table_id = $1 AND deleted_at IS NULL ORDER BY position, created_at, id LIMIT $2`

// RowTemplateSQL is one live template of a table.
const RowTemplateSQL = `SELECT ` + rowTemplateCols + ` FROM data_table_row_templates ` + rowTemplateLive

// RowTemplateMakeSQL makes a template ($1 id, $2 table, $3 name, $4 cells,
// $5 position or NULL for after the others, $6 by) in one statement that
// counts the table's live templates inside it, no further than $7, and makes
// none when there are $7 already or the name is taken among them (the live
// name index; ON CONFLICT DO NOTHING). It always answers one row: the template
// made, or NULLs and the count, so a refusal can say which it met. Two makes
// at the same moment may both pass the cap by one: it bounds abuse, it is not
// an invariant.
const RowTemplateMakeSQL = `
WITH live AS (
	SELECT count(*) AS n FROM (SELECT 1 FROM data_table_row_templates WHERE table_id = $2 AND deleted_at IS NULL LIMIT $7) l
), made AS (
	INSERT INTO data_table_row_templates (id, table_id, name, cells, position, created_by)
	SELECT $1::uuid, $2::uuid, $3::text, $4::jsonb, COALESCE($5::float8, live.n::float8), $6::uuid FROM live WHERE live.n < $7
	ON CONFLICT DO NOTHING
	RETURNING ` + rowTemplateCols + `
)
SELECT m.id, m.table_id, m.name, m.cells, m.position, m.created_by, m.created_at, m.updated_at, live.n
FROM live LEFT JOIN made m ON true`

// RowTemplateChangeSQL changes what it is given of a live template ($3 name,
// $4 cells, $5 position; NULL keeps each); a name another live template of
// the table has fails on the live name index.
const RowTemplateChangeSQL = `UPDATE data_table_row_templates
SET name = COALESCE($3::text, name), cells = COALESCE($4::jsonb, cells), position = COALESCE($5::float8, position), updated_at = NOW() ` +
	rowTemplateLive + ` RETURNING ` + rowTemplateCols

// RowTemplateDeleteSQL deletes, softly, a live template ($3 by whom).
const RowTemplateDeleteSQL = `UPDATE data_table_row_templates SET deleted_at = NOW(), deleted_by = $3 ` +
	rowTemplateLive + ` RETURNING ` + rowTemplateCols
