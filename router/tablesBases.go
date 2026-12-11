package router

import (
	baseController "github.com/akashc777/OneCamp/controllers/Base"
	tableController "github.com/akashc777/OneCamp/controllers/DataTable"
)

// mountBases mounts bases (airtable-17, tables A5 and B15) behind the member
// group: /bases on the programme's member root, and a table's move and its
// record templates on router.go's /tables. business/Base decides who may do
// each of a base's.
func mountBases(rt tablesRouters) {
	rt.Member.Get("/bases", baseController.ListBases)
	rt.Member.Post("/bases", baseController.CreateBase)
	rt.Member.Post("/bases/generate", baseController.GenerateBase)
	rt.Member.Get("/bases/{id}", baseController.GetBase)
	rt.Member.Post("/bases/{id}/update", baseController.UpdateBase)
	rt.Member.Post("/bases/{id}/delete", baseController.DeleteBase)
	rt.Member.Post("/bases/{id}/duplicate", baseController.DuplicateBase)
	rt.Member.Get("/bases/{id}/snapshots", baseController.ListSnapshots)
	rt.Member.Post("/bases/{id}/snapshots", baseController.TakeSnapshot)
	rt.Member.Post("/bases/{id}/snapshots/{snapshot_id}/restore", baseController.RestoreSnapshot)
	rt.Tables.Post("/{id}/move", baseController.MoveTable)
	// Record templates (B15): business/DataTable rowTemplates.go decides who.
	rt.Tables.Get("/{id}/row-templates", tableController.ListRowTemplates)
	rt.Tables.Post("/{id}/row-templates", tableController.CreateRowTemplate)
	rt.Tables.Post("/{id}/row-templates/{tid}/update", tableController.UpdateRowTemplate)
	rt.Tables.Post("/{id}/row-templates/{tid}/delete", tableController.DeleteRowTemplate)
	rt.Tables.Post("/{id}/row-templates/{tid}/use", tableController.UseRowTemplate)
}
