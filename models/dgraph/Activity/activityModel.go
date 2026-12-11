package Activity

import (
	"context"
	"encoding/json"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/models/dgexec"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/models/taskread"
)

type RawReactionsActivity struct {
	dgraphStruct.DgraphReaction
	Chat    []*dgraphStruct.DgraphChat    `json:"chat,omitempty"`
	Post    []*dgraphStruct.DgraphPost    `json:"post,omitempty"`
	Comment []*dgraphStruct.DgraphComment `json:"comment,omitempty"`
}

type ReactionsActivity struct {
	dgraphStruct.DgraphReaction
	Chat    *dgraphStruct.DgraphChat    `json:"chat,omitempty"`
	Post    *dgraphStruct.DgraphPost    `json:"post,omitempty"`
	Comment *dgraphStruct.DgraphComment `json:"comment,omitempty"`
}

// mentionShown reports whether a mention, as the feed's queries read it, has
// something the reader may see: a post or a chat that passed the queries'
// filters (deleted, membership), or a comment whose own post, chat, task, doc
// or board did. The queries return a comment's text whatever became of its
// parent, so someone mentioned in a reply in a private channel, a group chat
// or a project they aren't in found the reply's text in their feed. A doc's
// or a board's is held back later (business/Activity keepReadable). Pure.
func mentionShown(m *dgraphStruct.DgraphMentions) bool {
	if m == nil {
		return false
	}
	if m.Post != nil || m.Chat != nil {
		return true
	}
	c := m.Comment
	return c != nil && (c.Post != nil || c.Chat != nil || seen(c.Task) || c.Doc != nil || c.Board != nil)
}

// seen is whether a comment's task is one the reader may see: there, and not
// the stub models/taskread leaves of a restricted task they may not. A
// comment on a task they can't see is no activity of theirs. Pure.
func seen(t *dgraphStruct.DgraphTask) bool {
	return t != nil && !t.Hidden
}

func GetComments(ctx context.Context, query string, variables map[string]string) (dgraphComment []*dgraphStruct.DgraphComment, actualLen int, err error) {
	txn := dgraphInit.DgraphClient.NewReadOnlyTxn()
	defer func() { _ = txn.Discard(ctx) }()

	resp, err := txn.QueryWithVars(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetMentions failed to get user mention err: %+v",
			err)
		return
	}

	type Comments struct {
		CommentInfo []*dgraphStruct.DgraphComment `json:"comments"`
	}

	type RawComments struct {
		CommentInfo []Comments `json:"commentInfo"`
	}

	var commentInfo RawComments

	err = json.Unmarshal(resp.Json, &commentInfo)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetMentions failed to unmarshal response json err: %+v",
			err)
		return
	}

	if len(commentInfo.CommentInfo) == 0 {
		return
	}
	// Restricted tasks the reader may not see become stubs (models/taskread).
	if err = taskread.KeepIn(ctx, &commentInfo); err != nil {
		return nil, 0, err
	}

	// Filter out orphaned comments where all parent content is nil (deleted/filtered)
	for _, c := range commentInfo.CommentInfo[0].CommentInfo {
		if c.Post == nil && c.Chat == nil && !seen(c.Task) && c.Doc == nil {
			continue
		}
		dgraphComment = append(dgraphComment, c)
	}
	actualLen = len(dgraphComment)
	return
}

func GetMentions(ctx context.Context, query string, variables map[string]string) (dgraphMention []*dgraphStruct.DgraphMentions, actualLen int, err error) {
	txn := dgraphInit.DgraphClient.NewReadOnlyTxn()
	defer func() { _ = txn.Discard(ctx) }()

	resp, err := txn.QueryWithVars(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetMentions failed to get user mention err: %+v",
			err)
		return
	}

	type MentionsRawInfo struct {
		Mentions []*dgraphStruct.DgraphMentions `json:"mentions"`
	}

	type Mentions struct {
		MentionInfo []MentionsRawInfo `json:"mentionInfo"`
	}

	var mentionInfo Mentions

	err = json.Unmarshal(resp.Json, &mentionInfo)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetMentions failed to unmarshal response json err: %+v",
			err)
		return
	}

	if len(mentionInfo.MentionInfo) == 0 {
		return
	}
	if err = taskread.KeepIn(ctx, &mentionInfo); err != nil {
		return nil, 0, err
	}

	// Filter out orphaned mentions where all parent content is nil (deleted/filtered/self-mention)
	for _, m := range mentionInfo.MentionInfo[0].Mentions {
		if !mentionShown(m) {
			continue
		}
		dgraphMention = append(dgraphMention, m)
	}
	actualLen = len(dgraphMention)

	return
}

func GetReactions(ctx context.Context, query string, variables map[string]string) (dgraphReaction []*ReactionsActivity, actualLen int, err error) {
	txn := dgraphInit.DgraphClient.NewReadOnlyTxn()
	defer func() { _ = txn.Discard(ctx) }()

	resp, err := txn.QueryWithVars(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetReactions failed to get user reaction err: %+v",
			err)
		return
	}

	type ReactionsRawInfo struct {
		Reactions []*RawReactionsActivity `json:"reactions"`
	}
	type Reactions struct {
		ReactionInfo []ReactionsRawInfo `json:"reactionInfo"`
	}

	var reactionInfo Reactions

	err = json.Unmarshal(resp.Json, &reactionInfo)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetReactions failed to unmarshal response json err: %+v",
			err)
		return
	}

	if len(reactionInfo.ReactionInfo) == 0 {
		return
	}
	if err = taskread.KeepIn(ctx, &reactionInfo); err != nil {
		return nil, 0, err
	}

	for _, rea := range reactionInfo.ReactionInfo[0].Reactions {

		filteredRea := &ReactionsActivity{
			DgraphReaction: dgraphStruct.DgraphReaction{
				AddedAt:   rea.AddedAt,
				EmojiUuid: rea.EmojiUuid,
				AddedBy:   rea.AddedBy,
			},
		}

		if rea.Post != nil {
			filteredRea.Post = rea.Post[0]
		}

		if rea.Chat != nil {
			filteredRea.Chat = rea.Chat[0]
		}

		if rea.Comment != nil {
			filteredRea.Comment = rea.Comment[0]
		}

		// Skip reactions where the parent content was deleted.
		// For comment reactions, the comment itself may exist while its parent
		// (post/chat/task/doc) was deleted, so we must check the comment's parent fields.
		if filteredRea.Post == nil && filteredRea.Chat == nil && filteredRea.Comment == nil {
			continue
		}
		if filteredRea.Comment != nil &&
			filteredRea.Comment.Post == nil &&
			filteredRea.Comment.Chat == nil &&
			!seen(filteredRea.Comment.Task) &&
			filteredRea.Comment.Doc == nil {
			continue
		}

		dgraphReaction = append(dgraphReaction, filteredRea)
	}

	actualLen = len(dgraphReaction)

	return
}

func GetUnifiedActivity(ctx context.Context, query string, variables map[string]string) (
	mentions []*dgraphStruct.DgraphMentions,
	comments []*dgraphStruct.DgraphComment,
	reactions []*ReactionsActivity,
	err error,
) {
	txn := dgraphInit.DgraphClient.NewReadOnlyTxn()
	defer func() { _ = txn.Discard(ctx) }()

	resp, err := txn.QueryWithVars(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetReactions failed to get user reaction err: %+v",
			err)
		return
	}

	type UnifiedResponse struct {
		MentionInfo []struct {
			Mentions []*dgraphStruct.DgraphMentions `json:"mentions"`
		} `json:"mentionInfo"`
		CommentInfo []struct {
			Comments []*dgraphStruct.DgraphComment `json:"comments"`
		} `json:"commentInfo"`
		ReactionInfo []struct {
			Reactions []*RawReactionsActivity `json:"reactions"`
		} `json:"reactionInfo"`
	}

	var unifiedResp UnifiedResponse
	err = json.Unmarshal(resp.Json, &unifiedResp)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/GetUnifiedActivity Failed to unmarshal response err: %+v", err)
		return
	}
	// Restricted tasks the reader may not see become stubs (models/taskread).
	if err = taskread.KeepIn(ctx, &unifiedResp); err != nil {
		return nil, nil, nil, err
	}

	if len(unifiedResp.MentionInfo) > 0 {
		// Filter out orphaned mentions where all parent content is nil
		for _, m := range unifiedResp.MentionInfo[0].Mentions {
			if !mentionShown(m) {
				continue
			}
			mentions = append(mentions, m)
		}
	}
	if len(unifiedResp.CommentInfo) > 0 {
		// Filter out orphaned comments where all parent content is nil
		for _, c := range unifiedResp.CommentInfo[0].Comments {
			if c.Post == nil && c.Chat == nil && !seen(c.Task) && c.Doc == nil {
				continue
			}
			comments = append(comments, c)
		}
	}
	if len(unifiedResp.ReactionInfo) > 0 {
		// Convert RawReactions to CleanReactions (filtering empty parents)
		for _, rea := range unifiedResp.ReactionInfo[0].Reactions {

			filteredRea := &ReactionsActivity{
				DgraphReaction: dgraphStruct.DgraphReaction{
					AddedAt:   rea.AddedAt,
					EmojiUuid: rea.EmojiUuid,
					AddedBy:   rea.AddedBy,
				},
			}
			if rea.Post != nil {
				filteredRea.Post = rea.Post[0]
			}
			if rea.Chat != nil {
				filteredRea.Chat = rea.Chat[0]
			}
			if rea.Comment != nil {
				filteredRea.Comment = rea.Comment[0]
			}

			// Skip reactions where the parent content was deleted.
			// For comment reactions, the comment itself may exist while its parent
			// (post/chat/task/doc) was deleted, so we must check the comment's parent fields.
			if filteredRea.Post == nil && filteredRea.Chat == nil && filteredRea.Comment == nil {
				continue
			}
			if filteredRea.Comment != nil &&
				filteredRea.Comment.Post == nil &&
				filteredRea.Comment.Chat == nil &&
				!seen(filteredRea.Comment.Task) &&
				filteredRea.Comment.Doc == nil {
				continue
			}

			reactions = append(reactions, filteredRea)
		}
	}

	return

}

func GetTotalUnreadActivityCount(ctx context.Context, query string, variables map[string]string) (totalCount uint64, err error) {
	type counted []struct {
		Count uint64 `json:"count"`
	}
	countResp, err := dgexec.Read[struct {
		MentionInfo  counted `json:"mentionInfo"`
		CommentInfo  counted `json:"commentInfo"`
		ReactionInfo counted `json:"reactionInfo"`
	}](ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/GetTotalUnreadActivityCount failed to read the counts err: %+v", err)
		return 0, err
	}
	for _, c := range []counted{countResp.MentionInfo, countResp.CommentInfo, countResp.ReactionInfo} {
		if len(c) > 0 {
			totalCount += c[0].Count
		}
	}
	return totalCount, nil
}

type UnifiedActivityItem struct {
	ActivityType string                       `json:"activity_type"` // "MENTION", "COMMENT", "REACTION"
	Time         string                       `json:"time"`
	Priority     string                       `json:"priority,omitempty"` // "high" | "normal" | "low"
	Mention      *dgraphStruct.DgraphMentions `json:"mention,omitempty"`
	Comment      *dgraphStruct.DgraphComment  `json:"comment,omitempty"`
	Reaction     *ReactionsActivity           `json:"reaction,omitempty"`
	// ActorKind is who did it: "person", "agent" or "app", so a reader can
	// see what people did apart from what agents and automations did.
	ActorKind string `json:"actor_kind"`
	// Notice is a "NOTICE" item: one with no graph record of its own
	// (business/Follow), sent only to an app that asks for notices.
	Notice *NoticeItem `json:"notice,omitempty"`
	// Unread is whether the Inbox badge counts it (business/Activity
	// unreadInInbox), set as the feed is read: the Inbox draws its dot from
	// it, so the dots are the items the badge counted.
	Unread bool `json:"unread"`
	// Key is the server's one name for the item (business/Activity
	// itemKey), which the app posts to take it out of Priority or put it
	// back (POST /activity/dismiss); none on an item that is never Priority.
	Key string `json:"key,omitempty"`
	// Dismissed is that the person took it out of their Priority
	// themselves: it scored high, is under a week old, and reads normal;
	// putting it back makes it Priority again.
	Dismissed bool `json:"dismissed"`
	// PriorityWhy is why a notice about one of the person's open tasks is
	// Priority now (business/Activity raiseStanding): "due" (due by the end
	// of their today, or overdue), "blocks" (someone else's open task waits
	// on it) or "blocked" (an open task they can see holds it up). Live, not
	// an ask: it holds while the task stands so, never past it, and names no
	// other task.
	PriorityWhy string `json:"priority_why,omitempty"`
}

// NoticeItem is an inbox item from business/Follow's notices: what happened to
// which thing, who did it, and why the reader was told ("mention",
// "participant", "follower", "subject", "owner"). Title is empty, and CanOpen
// false, when the reader can't open the thing now: the inbox never carries the
// title of a page its reader can't open.
type NoticeItem struct {
	ID           string                   `json:"id"`
	Kind         string                   `json:"kind"`
	ResourceKind string                   `json:"resource_kind"`
	ResourceUUID string                   `json:"resource_uuid"`
	Title        string                   `json:"title,omitempty"`
	CanOpen      bool                     `json:"can_open"`
	Reason       string                   `json:"reason"`
	Actor        *dgraphStruct.DgraphUser `json:"actor,omitempty"`
	Agent        *dgraphStruct.DgraphUser `json:"agent,omitempty"`
	Data         map[string]string        `json:"data,omitempty"`
	CreatedAt    string                   `json:"created_at"`
	// Read is that its person has opened what it is about since it came
	// (resource_notices.read_at): the Inbox's rule counts it read, as an
	// item read in its conversation or thread. The item's Unread says it.
	Read bool `json:"-"`
}

type UnifiedActivityPagination struct {
	Activities []UnifiedActivityItem `json:"activities"`
	HasMore    bool                  `json:"has_more"`
}
