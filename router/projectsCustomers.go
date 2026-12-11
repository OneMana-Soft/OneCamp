package router

import (
	customerController "github.com/akashc777/OneCamp/controllers/Customer"
)

// mountCustomers is linear-25's routes (business/Customer): the workspace's
// customers (a table's rows) and their requests on tasks, for members; a
// task's requests beside /task. Every decision is the business layer's.
func mountCustomers(rt projectsRouters) {
	rt.Member.Get("/customers", customerController.List)
	rt.Member.Post("/customers", customerController.Add)
	rt.Member.Post("/customers/requests", customerController.AddRequest)
	rt.Member.Post("/customers/demand", customerController.Demand)
	rt.Task.Get("/{task_uuid}/requests", customerController.TaskRequests)
	rt.Task.Post("/{task_uuid}/requests/delete", customerController.RemoveRequest)
}
