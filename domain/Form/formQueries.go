// Package domain holds the forms' submission claim text; models/postgres/Form
// runs it.
package domain

// KeepSubmission links claimed submission $1 to the task $2 it made or the
// row $3 it added, with its answers $4 as they were filed.
const KeepSubmission = `UPDATE form_submissions SET task_uuid = $2, row_id = $3, answers = $4 WHERE id = $1`

// UnclaimSubmission takes back claimed submission $1, which made no task or
// row: its place under the form's hourly cap is free again.
const UnclaimSubmission = `DELETE FROM form_submissions WHERE id = $1 AND task_uuid IS NULL AND row_id IS NULL`
