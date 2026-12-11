package router

import conversationController "github.com/akashc777/OneCamp/controllers/Conversation"

// mountTabs is conversation tabs' routes (chat B16): a channel's or group
// DM's tabs, adding one, renaming, reordering and removing them. {kind} is
// channel or group, {id} the id the app names it by, {tab} a tab's uuid.
func mountTabs(rt chatRouters) {
	rt.Member.Get("/conversations/{kind}/{id}/tabs", conversationController.GetTabs)
	rt.Member.Post("/conversations/{kind}/{id}/tabs", conversationController.AddTab)
	rt.Member.Post("/conversations/{kind}/{id}/tabs/order", conversationController.OrderTabs)
	rt.Member.Patch("/conversations/{kind}/{id}/tabs/{tab}", conversationController.RenameTab)
	rt.Member.Delete("/conversations/{kind}/{id}/tabs/{tab}", conversationController.RemoveTab)
}
