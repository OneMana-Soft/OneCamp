package router

import (
	workflowController "github.com/akashc777/OneCamp/controllers/Workflow"
)

// mountTableRules is a table's rules (#83, rules83; business/Workflow
// tableRules.go), beside the table's routes behind the member group: the
// business layer decides who reads them and who keeps them.
func mountTableRules(rt tablesRouters) {
	rt.Tables.Get("/{id}/rules", workflowController.ListTableRules)
	rt.Tables.Post("/{id}/rules", workflowController.CreateTableRule)
	rt.Tables.Get("/{id}/rules/runs", workflowController.ListTableRuleRuns)
	rt.Tables.Post("/{id}/rules/{rule_id}", workflowController.UpdateTableRule)
	rt.Tables.Post("/{id}/rules/{rule_id}/active", workflowController.SetTableRuleActive)
	rt.Tables.Post("/{id}/rules/{rule_id}/delete", workflowController.DeleteTableRule)
}
