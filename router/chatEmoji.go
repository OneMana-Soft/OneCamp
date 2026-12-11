package router

import (
	emojiController "github.com/akashc777/OneCamp/controllers/Emoji"
	userController "github.com/akashc777/OneCamp/controllers/User"
)

// mountEmoji is chat B25b's routes: a workspace's own emoji. Any member lists
// them and opens their pictures; adding is any member's, or only admins' when
// the admins said so (chat.custom_emoji_admins_only); deleting is whoever
// added one, or an admin (business/Emoji).
func mountEmoji(rt chatRouters) {
	rt.Member.Get("/emoji", emojiController.List)
	rt.Member.Post("/emoji", emojiController.Add)
	rt.Member.Delete("/emoji/{id}", emojiController.Delete)
	rt.Member.Get("/emoji/{name}/picture", userController.ServeEmoji)
}
