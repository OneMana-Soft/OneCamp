package router

import (
	rowLedgerController "github.com/akashc777/OneCamp/controllers/RowLedger"
)

// mountRowLedger mounts the row ledger's routes (tables A2) beside today's
// table routes, on router.go's /tables behind the member group: batches,
// steps over a view's rows (find, replace, trim, dedupe, split), moves, undo
// and redo, a row's history, what changed since the reader last looked
// (claude-sheets-02), a table's named versions (B1), and the trash (a deleted table back, or deleted
// for good). /tables/trash is a path of its own, which chi matches before
// /tables/{id}.
func mountRowLedger(rt tablesRouters) {
	rt.Tables.Post("/{id}/rows/batch", rowLedgerController.Batch)
	rt.Tables.Post("/{id}/rows/transform", rowLedgerController.Transform)
	rt.Tables.Post("/{id}/rows/move", rowLedgerController.MoveRows)
	rt.Tables.Post("/{id}/undo", rowLedgerController.Undo)
	rt.Tables.Post("/{id}/redo", rowLedgerController.Redo)
	rt.Tables.Get("/{id}/rows/{rowId}/history", rowLedgerController.RowHistory)
	rt.Tables.Post("/{id}/rows/{rowId}/restore", rowLedgerController.PutBackRow)
	rt.Tables.Post("/{id}/rows/restore-to", rowLedgerController.PutBackTable)
	rt.Tables.Get("/{id}/changes", rowLedgerController.ChangesUnseen)
	rt.Tables.Get("/{id}/changes/marks", rowLedgerController.ChangeMarks)
	rt.Tables.Post("/{id}/changes/seen", rowLedgerController.MarkChangesSeen)
	rt.Tables.Get("/{id}/versions", rowLedgerController.Versions)
	rt.Tables.Post("/{id}/versions", rowLedgerController.NameVersion)
	rt.Tables.Patch("/{id}/versions/{versionId}", rowLedgerController.RenameVersion)
	rt.Tables.Delete("/{id}/versions/{versionId}", rowLedgerController.DeleteVersion)
	rt.Tables.Get("/{id}/trash", rowLedgerController.Trash)
	rt.Tables.Post("/{id}/trash/restore", rowLedgerController.RestoreFromTrash)
	rt.Tables.Get("/trash", rowLedgerController.TablesTrash)
	rt.Tables.Post("/{id}/restore", rowLedgerController.RestoreTable)
	rt.Tables.Post("/{id}/purge", rowLedgerController.PurgeTable)
}
