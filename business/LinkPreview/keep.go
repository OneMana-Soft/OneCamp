package business

import (
	"context"

	messageDomain "github.com/akashc777/OneCamp/domain/Message"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/google/uuid"
)

// readText reads a message's stored text by kind and id. A seam: tests stand
// in for the graph.
var readText = messageDomain.GetText

// KeepOff is html, the HTML an edit is about to save as the message's text,
// with every card its sender (or a channel admin) took off kept off: each link
// to a page whose link was marked data-preview="off" in the message as it is
// stored now is marked again (CarryOff); a link to any other page gets no
// mark. Every edit of a message saves through it (business/Post UpdatePost
// and UpdatePostComment, business/Chat UpdateChat and UpdateChatComment,
// business/BotPost's edit of a bot's reply), whoever asked: the web app, a
// token, an agent, an import, a bridge, a reply's copy.
// A message that can't be read keeps html as the edit gave it.
func KeepOff(ctx context.Context, of messageDomain.TextOf, id uuid.UUID, html string) string {
	before, err := readText(ctx, of, id)
	if err != nil {
		helpers.LogWarnWithContext(ctx, "business/LinkPreview KeepOff couldn't read the %s's text before its edit: %v", of.Type, err)
		return html
	}
	return CarryOff(before, html)
}
