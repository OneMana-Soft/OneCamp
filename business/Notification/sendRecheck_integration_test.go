//go:build integration

package notification

// An email waits in the queue (quiet hours, retries, a busy worker), and the
// conversation goes on meanwhile. At the send the worker asks again what the
// live path asked at the event: the message is still there, the person is
// still in the place, their setting there still lets it through, and they
// haven't read it in the app since. An email that no longer holds is not
// sent, and its row says why (suppressed: no longer told).
//
// Run: go test -tags=integration ./business/Notification/ -run TestAnEmailStillHoldsWhenItIsSent -v

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	notifylevel "github.com/akashc777/OneCamp/business/NotifyLevel"
	chatDomain "github.com/akashc777/OneCamp/domain/Chat"
	projectDomain "github.com/akashc777/OneCamp/domain/Project"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	emailQueueModels "github.com/akashc777/OneCamp/models/postgres/NotificationEmailQueue"
	prefModels "github.com/akashc777/OneCamp/models/postgres/UserNotificationPreference"
	"github.com/akashc777/OneCamp/models/taskread"
	emailService "github.com/akashc777/OneCamp/services/Email"
)

func TestAnEmailStillHoldsWhenItIsSent(t *testing.T) {
	h := NewRecheck(t)
	ctx, dg := h.Ctx, h.DG
	type person = Person
	exec, newPerson, queued, send, rowSays, notTold := h.Exec, h.Person, h.Queued, h.Send, h.RowSays, h.NotTold
	// conversation starts a DM (two people) or a group (more, in the graph)
	// between people, each with the default setting, and with each but those
	// in unopened having opened it a minute ago; then from writes text there,
	// emailed to the rest.
	type written struct {
		grp string
		ch  string // a channel's node in the graph
		msg uuid.UUID
	}
	conversation := func(t *testing.T, from person, to []person, unopened map[uuid.UUID]bool, text string, mentioned bool) written {
		t.Helper()
		w := written{grp: helpers.GetGroupingId(from.ID.String(), to[0].ID.String()), msg: uuid.New()}
		everyone := append([]person{from}, to...)
		if len(to) > 1 {
			w.grp = "Grp-" + uuid.NewString()
			var in []map[string]any
			for _, p := range everyone {
				in = append(in, map[string]any{"uid": p.UID})
			}
			dg.Mutate(t, map[string]any{"uid": "_:g", "dm_grouping_id": w.grp, "dm_participants": in})
		}
		var ids []string
		for _, p := range everyone {
			exec(t, `INSERT INTO users_chat_notification (user_id, grp_id, notification_type) VALUES ($1, $2, 'all')`, p.ID, w.grp)
			if !unopened[p.ID] {
				exec(t, `INSERT INTO last_seen_chat (user_id, grp_id, user_last_seen) VALUES ($1, $2, NOW() - interval '1 minute')`, p.ID, w.grp)
			}
			if p.ID != from.ID {
				ids = append(ids, p.ID.String())
			}
		}
		exec(t, `INSERT INTO chats (id, created_by, grp_id) VALUES ($1, $2, $3)`, w.msg, from.ID, w.grp)
		DispatchChatDM(from.ID.String(), "Ada", "", w.grp, w.msg.String(), text, ids, mentioned)
		queued(t, to)
		return w
	}
	// channelPost starts a channel with from and to in it (members in the
	// graph too, so leave can take one out the app's way), each with the
	// default setting and having read it a minute ago; then from writes text
	// there, mentioning to, who are emailed it.
	channelPost := func(t *testing.T, from person, to []person, text string) written {
		t.Helper()
		w := written{grp: uuid.NewString(), msg: uuid.New()}
		// Channel names are unique: each test's its own.
		exec(t, `INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, $2, false)`, w.grp, "launch-"+w.grp)
		everyone := append([]person{from}, to...)
		var members []map[string]any
		for _, p := range everyone {
			members = append(members, map[string]any{"uid": p.UID})
		}
		w.ch = dg.Mutate(t, map[string]any{"uid": "_:c", "dgraph.type": "Channel", "ch_uuid": w.grp, "ch_members": members})["c"]
		var ids []string
		for _, p := range everyone {
			exec(t, `INSERT INTO users_channel_notification (user_id, channel_id, notification_type) VALUES ($1, $2, 'all')`, p.ID, w.grp)
			exec(t, `INSERT INTO last_seen_channel (user_id, channel_id, user_last_seen) VALUES ($1, $2, NOW() - interval '1 minute')`, p.ID, w.grp)
			if p.ID != from.ID {
				ids = append(ids, p.ID.String())
			}
		}
		exec(t, `INSERT INTO posts (id, post_channel, created_by) VALUES ($1, $2, $3)`, w.msg, w.grp, from.ID)
		DispatchChannelMention(from.ID.String(), "Ada", "", w.grp, "launch", w.msg.String(), text, ids)
		queued(t, to)
		return w
	}
	// leave takes p out of w's channel the app's way (business/Channel
	// DeleteChannelMemberEdge): their level row goes in the removal's own
	// step (V-1438), which is what the re-check reads as their membership.
	leave := func(t *testing.T, w written, p person) {
		t.Helper()
		h.Leave(t, w.grp, w.ch, p)
	}
	// reply answers w's message (a channel's post when inChannel) with text
	// from from, emailed to to, and answers the reply's id.
	reply := func(t *testing.T, w written, inChannel bool, from person, to []person, text string) uuid.UUID {
		t.Helper()
		c := uuid.New()
		exec(t, `INSERT INTO comments (id, created_by, created_at) VALUES ($1, $2, NOW())`, c, from.ID)
		var ids []string
		for _, p := range to {
			ids = append(ids, p.ID.String())
		}
		if inChannel {
			DispatchPostComment(from.ID.String(), "Ada", "", w.grp, w.msg.String(), text, c.String(), ids)
		} else {
			DispatchChatComment(from.ID.String(), "Ada", "", w.grp, w.msg.String(), text, c.String(), ids)
		}
		queued(t, to)
		return c
	}

	t.Run("a message that still holds is sent, opened or not", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		conversation(t, ada, []person{bo}, map[uuid.UUID]bool{bo.ID: true}, "the launch plan is ready", false)
		got := send(t)
		if len(got[bo.Email]) != 1 || !strings.Contains(got[bo.Email][0].Text, "the launch plan is ready") {
			t.Fatalf("Bo, who never opened the DM, was sent %v, want one email quoting the message", got[bo.Email])
		}
		if status, _ := rowSays(t, bo); status != "sent" {
			t.Errorf("Bo's row is %s, want sent", status)
		}
	})

	t.Run("a message deleted before the send is not quoted", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := conversation(t, ada, []person{bo}, nil, "the old salary sheet", false)
		exec(t, `UPDATE chats SET deleted_at = NOW() WHERE id = $1`, w.msg)
		notTold(t, send(t), bo, "the old salary sheet")
	})

	t.Run("someone who left the group before the send is sent nothing", func(t *testing.T) {
		ada, bo, cy := newPerson(t, "Ada"), newPerson(t, "Bo"), newPerson(t, "Cy")
		w := conversation(t, ada, []person{bo, cy}, nil, "the offsite budget", false)
		// Bo leaves as the graph has it (Leave's own step). The setting Bo
		// had there is kept: a setting can outlive a place (the start-up
		// repair takes it later), and who is in a group is the graph's.
		if err := chatDomain.LeaveGroup(ctx, w.grp, bo.UID); err != nil {
			t.Fatal(err)
		}
		got := send(t)
		notTold(t, got, bo, "nothing quotes this")
		if len(got[cy.Email]) != 1 {
			t.Errorf("Cy, still in the group, was sent %d emails, want 1", len(got[cy.Email]))
		}
	})

	t.Run("a DM read in the app before the send sends no email", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := conversation(t, ada, []person{bo}, nil, "are you around", false)
		exec(t, `UPDATE last_seen_chat SET user_last_seen = NOW() WHERE user_id = $1 AND grp_id = $2`, bo.ID, w.grp)
		notTold(t, send(t), bo, "are you around")
	})

	t.Run("a setting changed to Nothing before the send sends nothing, a mention included", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := conversation(t, ada, []person{bo}, nil, "@Bo the numbers", true)
		exec(t, `UPDATE users_chat_notification SET notification_type = 'block' WHERE user_id = $1 AND grp_id = $2`, bo.ID, w.grp)
		notTold(t, send(t), bo, "@Bo the numbers")
	})

	t.Run("a channel mention is asked again: who left, read it or set Nothing is sent nothing", func(t *testing.T) {
		ada, bo, cy, di, ed := newPerson(t, "Ada"), newPerson(t, "Bo"), newPerson(t, "Cy"), newPerson(t, "Di"), newPerson(t, "Ed")
		w := channelPost(t, ada, []person{bo, cy, di, ed}, "@all the launch moves to Friday")
		leave(t, w, cy)
		exec(t, `UPDATE last_seen_channel SET user_last_seen = NOW() WHERE user_id = $1 AND channel_id = $2`, di.ID, w.grp)
		exec(t, `UPDATE users_channel_notification SET notification_type = 'block' WHERE user_id = $1 AND channel_id = $2`, ed.ID, w.grp)
		got := send(t)
		if len(got[bo.Email]) != 1 || !strings.Contains(got[bo.Email][0].Text, "the launch moves to Friday") {
			t.Errorf("Bo, still in the channel and not caught up, was sent %v, want one email quoting the post", got[bo.Email])
		}
		for _, p := range []person{cy, di, ed} {
			if len(got[p.Email]) != 0 {
				t.Errorf("%s was sent %d emails, want none", p.Email, len(got[p.Email]))
			}
			if status, why := rowSays(t, p); status != "suppressed" || !strings.Contains(why, "no longer told") {
				t.Errorf("%s's row is %s (%q), want suppressed, no longer told", p.Email, status, why)
			}
		}
	})

	t.Run("a channel post deleted before the send is not quoted", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := channelPost(t, ada, []person{bo}, "the draft price list")
		exec(t, `UPDATE posts SET deleted_at = NOW() WHERE id = $1`, w.msg)
		notTold(t, send(t), bo, "the draft price list")
	})

	t.Run("a channel deleted before the send is not quoted", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := channelPost(t, ada, []person{bo}, "the reorg seating plan")
		exec(t, `UPDATE channels SET deleted_at = NOW() WHERE id = $1`, w.grp) // the channel's delete (SoftDeleteChannelInfo)
		notTold(t, send(t), bo, "the reorg seating plan")
	})

	t.Run("a check-in is asked again: who left the channel before the send is sent nothing", func(t *testing.T) {
		ada, bo, cy := newPerson(t, "Ada"), newPerson(t, "Bo"), newPerson(t, "Cy")
		w := channelPost(t, ada, []person{bo, cy}, "check-ins start on Monday")
		send(t) // the post's own emails
		DispatchCheckIn(uuid.NewString(), w.msg.String(), w.grp, "launch", "What did you ship this week?", []string{bo.ID.String(), cy.ID.String()})
		queued(t, []person{bo, cy})
		leave(t, w, cy)
		got := send(t)
		if len(got[bo.Email]) != 1 || !strings.Contains(got[bo.Email][0].Text, "What did you ship this week?") {
			t.Errorf("Bo, still in the channel, was sent %v, want the check-in's question", got[bo.Email])
		}
		notTold(t, got, cy, "nothing quotes this")
	})

	// A call names only its channel: it rings those there who hear
	// everything (business/Notify's call rule), and is asked that again.
	t.Run("a call in a channel is asked again: who left it or hears less than everything there is sent nothing", func(t *testing.T) {
		ada, bo, cy, di := newPerson(t, "Ada"), newPerson(t, "Bo"), newPerson(t, "Cy"), newPerson(t, "Di")
		w := channelPost(t, ada, []person{bo, cy, di}, "the stand-up moves to a call")
		send(t) // the post's own emails
		DispatchChannelCall(ada.ID.String(), "Ada", "", w.grp, "launch", []string{bo.ID.String(), cy.ID.String(), di.ID.String()})
		queued(t, []person{bo, cy, di})
		exec(t, `DELETE FROM users_channel_notification WHERE user_id = $1 AND channel_id = $2`, cy.ID, w.grp) // Cy leaves
		exec(t, `UPDATE users_channel_notification SET notification_type = 'mention' WHERE user_id = $1 AND channel_id = $2`, di.ID, w.grp)
		got := send(t)
		if len(got[bo.Email]) != 1 || !strings.Contains(got[bo.Email][0].Subject, "Ada started a call in #launch") {
			t.Errorf("Bo, still in the channel, was sent %v, want the call", got[bo.Email])
		}
		notTold(t, got, cy, "nothing quotes this")
		notTold(t, got, di, "nothing quotes this")
	})

	t.Run("a call in a channel deleted before the send is sent to nobody", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := channelPost(t, ada, []person{bo}, "the retro moves to a call")
		send(t)
		DispatchChannelCall(ada.ID.String(), "Ada", "", w.grp, "retro", []string{bo.ID.String()})
		queued(t, []person{bo})
		exec(t, `UPDATE channels SET deleted_at = NOW() WHERE id = $1`, w.grp) // the channel's delete (SoftDeleteChannelInfo)
		notTold(t, send(t), bo, "started a call in #retro")
	})

	t.Run("a reply in a channel's thread is asked again: who left or read the thread is sent nothing", func(t *testing.T) {
		ada, bo, cy, di := newPerson(t, "Ada"), newPerson(t, "Bo"), newPerson(t, "Cy"), newPerson(t, "Di")
		w := channelPost(t, ada, []person{bo, cy, di}, "the launch checklist")
		send(t) // the post's own emails
		reply(t, w, true, ada, []person{bo, cy, di}, "the checklist has a new step")
		leave(t, w, cy)
		// Di opens the thread in the app: its read marker (business/ThreadIndex: the thread's id is its post's).
		exec(t, `INSERT INTO threads (id, resource_kind, resource_uuid, anchor_kind, anchor_meta, created_by) VALUES ($1, 'channel', $2, 'message', '{}', $3)`, w.msg, w.grp, ada.ID)
		exec(t, `INSERT INTO thread_participants (thread_id, user_uuid, role, last_read_at) VALUES ($1, $2, 'reader', NOW())`, w.msg, di.ID)
		got := send(t)
		if len(got[bo.Email]) != 1 || !strings.Contains(got[bo.Email][0].Text, "the checklist has a new step") {
			t.Errorf("Bo, still in the channel and not caught up, was sent %v, want one email quoting the reply", got[bo.Email])
		}
		for _, p := range []person{cy, di} {
			if len(got[p.Email]) != 0 {
				t.Errorf("%s was sent %d emails, want none", p.Email, len(got[p.Email]))
			}
			if status, why := rowSays(t, p); status != "suppressed" || !strings.Contains(why, "no longer told") {
				t.Errorf("%s's row is %s (%q), want suppressed, no longer told", p.Email, status, why)
			}
		}
	})

	t.Run("a reply deleted before the send is not quoted", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := conversation(t, ada, []person{bo}, nil, "the venue shortlist", false)
		send(t)
		c := reply(t, w, false, ada, []person{bo}, "the second venue fell through")
		exec(t, `UPDATE comments SET deleted_at = NOW() WHERE id = $1`, c)
		notTold(t, send(t), bo, "the second venue fell through")
	})

	t.Run("a reply under a post deleted before the send is not quoted", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := channelPost(t, ada, []person{bo}, "the old roadmap")
		send(t)
		reply(t, w, true, ada, []person{bo}, "the roadmap's third item")
		exec(t, `UPDATE posts SET deleted_at = NOW() WHERE id = $1`, w.msg)
		notTold(t, send(t), bo, "the roadmap's third item")
	})

	// taskWork starts a project with from and to in it (from its admin), each
	// with the default setting, and a task there; then from comments text on
	// the task, emailed to to.
	type work struct {
		project, task   string // in the graph
		taskID, comment uuid.UUID
	}
	taskWork := func(t *testing.T, from person, to []person, text string) work {
		t.Helper()
		projectID, w := uuid.New(), work{taskID: uuid.New(), comment: uuid.New()}
		exec(t, `INSERT INTO projects (id, project_name, created_by) VALUES ($1, $2, $3)`, projectID, "Launch-"+projectID.String(), from.ID)
		exec(t, `INSERT INTO tasks (id, project_id, created_by) VALUES ($1, $2, $3)`, w.taskID, projectID, from.ID)
		var members []map[string]any
		var ids []string
		for _, p := range append([]person{from}, to...) {
			members = append(members, map[string]any{"uid": p.UID})
			exec(t, `INSERT INTO users_project_notification (user_id, project_id, notification_type) VALUES ($1, $2, 'all')`, p.ID, projectID)
			if p.ID != from.ID {
				ids = append(ids, p.ID.String())
			}
		}
		live := "0001-01-01T00:00:00Z"
		uids := dg.Mutate(t, map[string]any{"uid": "_:p", "dgraph.type": "Project", "project_uuid": projectID.String(), "project_name": "Launch", "project_deleted_at": live,
			"project_members": members, "project_admins": []map[string]any{{"uid": from.UID}},
			"project_tasks": []map[string]any{{"uid": "_:t", "dgraph.type": "Task", "task_uuid": w.taskID.String(), "task_name": "Ship the FAQ",
				"task_status": "todo", "task_deleted_at": live, "task_project": map[string]any{"uid": "_:p"}, "task_created_by": map[string]any{"uid": from.UID}}}})
		w.project, w.task = uids["p"], uids["t"]
		exec(t, `INSERT INTO comments (id, created_by, created_at) VALUES ($1, $2, NOW())`, w.comment, from.ID)
		DispatchTaskComment(from.ID.String(), "Ada", "", w.taskID.String(), "Ship the FAQ", text, w.comment.String(), ids)
		queued(t, to)
		return w
	}

	t.Run("a task's email is asked again: who was taken off its project or set Nothing is sent nothing", func(t *testing.T) {
		ada, bo, cy, di := newPerson(t, "Ada"), newPerson(t, "Bo"), newPerson(t, "Cy"), newPerson(t, "Di")
		w := taskWork(t, ada, []person{bo, cy, di}, "the FAQ needs a pricing answer")
		if err := projectDomain.RemoveMemberFromProject(ctx, w.project, cy.UID); err != nil {
			t.Fatal(err)
		}
		exec(t, `UPDATE users_project_notification SET notification_type = 'block' WHERE user_id = $1`, di.ID)
		got := send(t)
		if len(got[bo.Email]) != 1 || !strings.Contains(got[bo.Email][0].Text, "the FAQ needs a pricing answer") {
			t.Errorf("Bo, still in the project, was sent %v, want one email quoting the comment", got[bo.Email])
		}
		notTold(t, got, cy, "nothing quotes this")
		notTold(t, got, di, "nothing quotes this")
	})

	t.Run("a task deleted before the send is not quoted", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := taskWork(t, ada, []person{bo}, "the FAQ's last section")
		dg.Mutate(t, map[string]any{"uid": w.task, "task_deleted_at": time.Now().UTC().Format(time.RFC3339)})
		notTold(t, send(t), bo, "the FAQ's last section")
	})

	t.Run("a task comment deleted before the send is not quoted", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := taskWork(t, ada, []person{bo}, "the FAQ's draft link")
		exec(t, `UPDATE comments SET deleted_at = NOW() WHERE id = $1`, w.comment)
		notTold(t, send(t), bo, "the FAQ's draft link")
	})

	t.Run("an assignment set to Nothing before the send sends nothing", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		w := taskWork(t, ada, []person{bo}, "the FAQ is taking shape")
		send(t) // the comment's own email
		DispatchTaskAssignment(ada.ID.String(), "Ada", "", w.taskID.String(), "Ship the FAQ", "Launch", bo.ID.String())
		queued(t, []person{bo})
		exec(t, `UPDATE users_project_notification SET notification_type = 'block' WHERE user_id = $1`, bo.ID)
		notTold(t, send(t), bo, "nothing quotes this")
	})

	// decides counts, from here on, the task read decisions (taskread's
	// Decide) made, each made as the installed rule makes it.
	decides := func(t *testing.T) *atomic.Int32 {
		t.Helper()
		was, rule := taskread.Decide, taskread.Decider()
		t.Cleanup(func() { taskread.Decide = was })
		var n atomic.Int32
		taskread.Decide = func(ctx context.Context, reader string) (map[string]bool, error) {
			n.Add(1)
			return rule(ctx, reader)
		}
		return &n
	}

	t.Run("tasks restricted before the send: a member they leave out is sent nothing, their assignees and a granted person are", func(t *testing.T) {
		ada, bo, cy, di, ed := newPerson(t, "Ada"), newPerson(t, "Bo"), newPerson(t, "Cy"), newPerson(t, "Di"), newPerson(t, "Ed")
		faq, docs := taskWork(t, ada, []person{bo, cy, di}, "the FAQ's pricing answer"), taskWork(t, ada, []person{ed}, "the docs' pricing page")
		// Cy is in the docs' project too, and is told of its comment.
		dg.Mutate(t, map[string]any{"uid": docs.project, "project_members": []map[string]any{{"uid": cy.UID}}})
		exec(t, `INSERT INTO users_project_notification (user_id, project_id, notification_type) SELECT $1, project_id, 'all' FROM tasks WHERE id = $2`, cy.ID, docs.taskID)
		DispatchTaskComment(ada.ID.String(), "Ada", "", docs.taskID.String(), "Ship the FAQ", "the docs' pricing page", docs.comment.String(), []string{cy.ID.String()})
		queued(t, nil)
		dg.Mutate(t, map[string]any{"uid": faq.task, "task_assignee": map[string]any{"uid": bo.UID}})
		dg.Mutate(t, map[string]any{"uid": docs.task, "task_assignee": map[string]any{"uid": ed.UID}})
		for _, w := range []work{faq, docs} {
			exec(t, `INSERT INTO task_restrictions (task_id, project_id, restricted_by) SELECT id, project_id, $2 FROM tasks WHERE id = $1`, w.taskID, ada.ID)
		}
		exec(t, `INSERT INTO task_restriction_grants (task_id, user_id, granted_by) VALUES ($1, $2, $3)`, faq.taskID, di.ID, ada.ID)
		n := decides(t)
		got := send(t)
		for p, text := range map[person]string{bo: "the FAQ's pricing answer", di: "the FAQ's pricing answer", ed: "the docs' pricing page"} {
			if len(got[p.Email]) != 1 || !strings.Contains(got[p.Email][0].Text, text) {
				t.Errorf("%s, who still reads the task, was sent %v, want one email quoting %q", p.Email, got[p.Email], text)
			}
		}
		if len(got[cy.Email]) != 0 {
			t.Errorf("Cy, whom both tasks leave out, was sent %d emails, want none", len(got[cy.Email]))
		}
		if status, why := rowSays(t, cy); status != "suppressed" || !strings.Contains(why, "no longer told") {
			t.Errorf("Cy's row is %s (%q), want suppressed, no longer told", status, why)
		}
		// Asked once for the one person left out, across both tasks.
		if got := n.Load(); got != 1 {
			t.Errorf("the batch decided %d times, want once (Cy, for both tasks)", got)
		}
	})

	// urgent tells to, as business/Task's Urgent digest does, that by made
	// each of ws's tasks Urgent: one email naming them all.
	urgent := func(t *testing.T, by, to person, ws ...work) {
		t.Helper()
		var ids, names []string
		for _, w := range ws {
			ids, names = append(ids, w.taskID.String()), append(names, "Ship the FAQ")
		}
		Tell(ctx, Notice{
			Kind: "task.urgent_digest", ResourceKind: "task", ResourceUUID: ids[0],
			Actor: &dgraphStruct.DgraphUser{Uuid: by.ID.String(), UserName: "Ada"}, DedupKey: "task.urgent_digest|" + uuid.NewString(),
			Title: "Ada marked " + strconv.Itoa(len(ws)) + " tasks Urgent", Body: strings.Join(names, ", ") + " before the launch review",
			Path: "/app/inbox", Email: EventTaskUrgent,
			About: &About{Kind: AboutTask, Item: ids[0], Items: ids, Heard: notifylevel.Named},
		}, []NoticeRecipient{{UserUUID: to.ID.String(), Reason: "assignee"}})
		queued(t, []person{to})
	}

	// twoTasks is two tasks of from's, each in its own project with to in it,
	// their comments' own emails sent.
	twoTasks := func(t *testing.T, from, to person) (work, work) {
		t.Helper()
		faq := taskWork(t, from, []person{to}, "the FAQ's owner")
		send(t)
		docs := taskWork(t, from, []person{to}, "the docs' owner")
		send(t)
		return faq, docs
	}

	t.Run("an Urgent digest whose every task still holds is sent", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		faq, docs := twoTasks(t, ada, bo)
		urgent(t, ada, bo, faq, docs)
		n := decides(t)
		if got := send(t); len(got[bo.Email]) != 1 || !strings.Contains(got[bo.Email][0].Text, "before the launch review") {
			t.Errorf("Bo, who still reads both tasks, was sent %v, want the digest", got[bo.Email])
		}
		if got := n.Load(); got != 0 {
			t.Errorf("a batch with no restricted task decided %d times, want none", got)
		}
	})

	t.Run("an Urgent digest with one task restricted from its reader before the send sends nothing", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		faq, docs := twoTasks(t, ada, bo)
		urgent(t, ada, bo, faq, docs)
		exec(t, `INSERT INTO task_restrictions (task_id, project_id, restricted_by) SELECT id, project_id, $2 FROM tasks WHERE id = $1`, docs.taskID, ada.ID)
		notTold(t, send(t), bo, "before the launch review")
	})

	t.Run("an Urgent digest with one task deleted before the send sends nothing", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		faq, docs := twoTasks(t, ada, bo)
		urgent(t, ada, bo, faq, docs)
		dg.Mutate(t, map[string]any{"uid": docs.task, "task_deleted_at": time.Now().UTC().Format(time.RFC3339)})
		notTold(t, send(t), bo, "before the launch review")
	})

	// projectUpdate starts a project with from (its admin) and to in it, each
	// with the default setting; then from posts an update there saying text,
	// emailed to to.
	type posted struct {
		project           string // in the graph
		projectID, update uuid.UUID
	}
	projectUpdate := func(t *testing.T, from person, to []person, text string) posted {
		t.Helper()
		u := posted{projectID: uuid.New(), update: uuid.New()}
		exec(t, `INSERT INTO projects (id, project_name, created_by) VALUES ($1, $2, $3)`, u.projectID, "Launch-"+u.projectID.String(), from.ID)
		var members []map[string]any
		var ids []string
		for _, p := range append([]person{from}, to...) {
			members = append(members, map[string]any{"uid": p.UID})
			exec(t, `INSERT INTO users_project_notification (user_id, project_id, notification_type) VALUES ($1, $2, 'all')`, p.ID, u.projectID)
			ids = append(ids, p.ID.String())
		}
		u.project = dg.Mutate(t, map[string]any{"uid": "_:p", "dgraph.type": "Project", "project_uuid": u.projectID.String(), "project_name": "Launch",
			"project_deleted_at": "0001-01-01T00:00:00Z", "project_members": members, "project_admins": []map[string]any{{"uid": from.UID}}})["p"]
		exec(t, `INSERT INTO project_updates (id, project_uuid, author_uuid, health, body) VALUES ($1, $2, $3, 'on_track', $4)`, u.update, u.projectID, from.ID, text)
		DispatchProjectUpdate(from.ID.String(), "Ada", u.projectID.String(), "Launch", "On track", text, u.update.String(), ids)
		queued(t, to)
		return u
	}

	t.Run("a project's update is asked again: who was taken off it or set Mentions is sent nothing", func(t *testing.T) {
		ada, bo, cy, di := newPerson(t, "Ada"), newPerson(t, "Bo"), newPerson(t, "Cy"), newPerson(t, "Di")
		u := projectUpdate(t, ada, []person{bo, cy, di}, "the launch slips a week")
		if err := projectDomain.RemoveMemberFromProject(ctx, u.project, cy.UID); err != nil {
			t.Fatal(err)
		}
		exec(t, `UPDATE users_project_notification SET notification_type = 'mention' WHERE user_id = $1`, di.ID)
		got := send(t)
		if len(got[bo.Email]) != 1 || !strings.Contains(got[bo.Email][0].Text, "the launch slips a week") {
			t.Errorf("Bo, still in the project, was sent %v, want one email quoting the update", got[bo.Email])
		}
		notTold(t, got, cy, "nothing quotes this")
		notTold(t, got, di, "nothing quotes this")
	})

	t.Run("a project update deleted before the send is not quoted", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		u := projectUpdate(t, ada, []person{bo}, "the launch date moved")
		exec(t, `UPDATE project_updates SET deleted_at = NOW() WHERE id = $1`, u.update)
		notTold(t, send(t), bo, "the launch date moved")
	})

	t.Run("a project deleted before the send is not quoted", func(t *testing.T) {
		ada, bo := newPerson(t, "Ada"), newPerson(t, "Bo")
		u := projectUpdate(t, ada, []person{bo}, "the launch is cancelled")
		// Archived as the app does (business/Project ArchiveProjectByProjectUUID):
		// Postgres first, then the graph.
		exec(t, `UPDATE projects SET deleted_at = NOW(), updated_at = NOW() WHERE id = $1`, u.projectID)
		dg.Mutate(t, map[string]any{"uid": u.project, "project_deleted_at": time.Now().UTC().Format(time.RFC3339)})
		notTold(t, send(t), bo, "the launch is cancelled")
	})
}

// An email asks again of the person too. At the claim the worker reads, in
// the claim's own statements, whether they are still in the workspace and
// their email settings as they stand now: someone removed since, or who
// turned their email off (in their settings or by an email's unsubscribe
// link), or turned that kind off, is sent nothing, and the row closes as
// suppressed, saying why, rather than waiting on. A batched row's
// window-mate is asked the same, and so is a retry. A closed row logs one
// suppressed line saying why. An email they asked for by itself (a reminder
// by email) is sent whatever their email switches say, and settings that
// can't be read close only that person's email.
//
// Run: go test -tags=integration ./business/Notification/ -run TestAQueuedEmailAsksAgainOfThePersonWhenItIsSent -v
func TestAQueuedEmailAsksAgainOfThePersonWhenItIsSent(t *testing.T) {
	h := NewRecheck(t)
	// queueMeta puts text in p's queue as an email of kind, due at due, with
	// the row's metadata meta (nil: none).
	queueMeta := func(t *testing.T, p Person, kind EventType, text string, due time.Time, meta []byte) uuid.UUID {
		t.Helper()
		key := string(kind) + "|" + p.ID.String() + "|" + text
		if ok, err := emailQueueModels.AtomicEnqueue(emailQueueModels.EnqueueInput{UserID: p.ID, ToEmail: p.Email, EventType: string(kind),
			Subject: text, HTMLBody: "<p>" + text + "</p>", TextBody: text, DedupKey: key, NextRetryAt: &due, Metadata: meta}); err != nil || !ok {
			t.Fatalf("%s wasn't queued: %v %v", text, ok, err)
		}
		var id uuid.UUID
		if err := h.Env.PG.QueryRow(`SELECT id FROM notification_email_queue WHERE dedup_key = $1`, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// queue puts text in p's queue as an email of kind, due at due.
	queue := func(t *testing.T, p Person, kind EventType, text string, due time.Time) uuid.UUID {
		t.Helper()
		return queueMeta(t, p, kind, text, due, nil)
	}
	// says checks row id's status, and that its error says why; a row the
	// claim closed has one log row saying the same.
	says := func(t *testing.T, id uuid.UUID, status, why string) {
		t.Helper()
		var got string
		var msg *string
		if err := h.Env.PG.QueryRow(`SELECT status, error_message FROM notification_email_queue WHERE id = $1`, id).Scan(&got, &msg); err != nil {
			t.Fatal(err)
		}
		if got != status || (why != "" && (msg == nil || !strings.Contains(*msg, why))) {
			t.Errorf("row %s is %s (%v), want %s saying %q", id, got, msg, status, why)
		}
		if status != "suppressed" {
			return
		}
		var n int
		var logged *string
		if err := h.Env.PG.QueryRow(`SELECT count(*), max(error_message) FROM notification_email_log WHERE queue_id = $1 AND status = 'suppressed'`, id).Scan(&n, &logged); err != nil {
			t.Fatal(err)
		}
		if n != 1 || logged == nil || !strings.Contains(*logged, why) {
			t.Errorf("row %s has %d suppressed log rows (%v), want one saying %q", id, n, logged, why)
		}
	}
	// told checks p was sent one email, quoting want and not quoting not.
	told := func(t *testing.T, got map[string][]emailService.SendOptions, p Person, want, not string) {
		t.Helper()
		if len(got[p.Email]) != 1 || !strings.Contains(got[p.Email][0].Text, want) || (not != "" && strings.Contains(got[p.Email][0].Text, not)) {
			t.Errorf("%s was sent %+v, want one email quoting %q and not %q", p.Email, got[p.Email], want, not)
		}
	}
	now := time.Now().Add(-time.Second)

	t.Run("someone still in, every switch on, is sent; so is someone with no settings row, who has the defaults", func(t *testing.T) {
		ada := h.Person(t, "Ada")
		bo := Person{ID: uuid.New()}
		bo.Email = "bo-" + bo.ID.String()[:8] + "@example.com"
		h.Exec(t, `INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, $2, $3, 'Bo', NOW(), NOW())`,
			bo.ID, bo.Email, "bo-"+bo.ID.String()[:8])
		a, b := queue(t, ada, EventChannelMention, "the launch moved to Friday", now), queue(t, bo, EventChannelMention, "the deck is ready", now)
		got := h.SendAsDue(t)
		told(t, got, ada, "the launch moved to Friday", "")
		told(t, got, bo, "the deck is ready", "")
		says(t, a, "sent", "")
		says(t, b, "sent", "")
	})

	t.Run("someone removed from the workspace before the send is sent nothing", func(t *testing.T) {
		cy := h.Person(t, "Cy")
		id := queue(t, cy, EventChannelMention, "the budget is approved", now)
		h.Exec(t, `UPDATE users SET deleted_at = NOW(), updated_at = NOW() WHERE id = $1`, cy.ID)
		got := h.SendAsDue(t)
		if len(got[cy.Email]) != 0 {
			t.Errorf("Cy, removed, was sent %+v", got[cy.Email])
		}
		says(t, id, "suppressed", "no longer in the workspace")
	})

	t.Run("email turned off, in the settings or by the unsubscribe link, before the send sends nothing", func(t *testing.T) {
		di, ed := h.Person(t, "Di"), h.Person(t, "Ed")
		d, e := queue(t, di, EventTaskAssigned, "the copy review is yours", now), queue(t, ed, EventChatDM, "lunch at one?", now)
		h.Exec(t, `UPDATE users_notification_preferences SET email_enabled = false WHERE user_id = $1`, di.ID)
		if err := prefModels.SetEmailEnabledByToken("unsub-"+strings.TrimSuffix(ed.Email, "@example.com"), false); err != nil {
			t.Fatal(err)
		}
		got := h.SendAsDue(t)
		if len(got[di.Email])+len(got[ed.Email]) != 0 {
			t.Errorf("email off, Di was sent %+v and Ed %+v", got[di.Email], got[ed.Email])
		}
		says(t, d, "suppressed", "email is turned off")
		says(t, e, "suppressed", "email is turned off")
	})

	t.Run("a kind turned off before the send sends none of it, a window-mate included; the rest still goes", func(t *testing.T) {
		fay := h.Person(t, "Fay")
		mention := queue(t, fay, EventChannelMention, "the venue is booked", now)
		// Not due yet, but within the window: claimed with the mention.
		dm := queue(t, fay, EventChatDM, "call me after the venue", now.Add(time.Minute))
		gus := h.Person(t, "Gus")
		alone := queue(t, gus, EventChatDM, "the keys are at the desk", now)
		h.Exec(t, `UPDATE users_notification_preferences SET email_dms = false WHERE user_id = ANY($1::uuid[])`, pq.Array([]string{fay.ID.String(), gus.ID.String()}))
		got := h.SendAsDue(t)
		told(t, got, fay, "the venue is booked", "call me after the venue")
		if len(got[gus.Email]) != 0 {
			t.Errorf("DMs off, Gus was sent %+v", got[gus.Email])
		}
		says(t, mention, "sent", "")
		says(t, dm, "suppressed", "this kind of email is turned off")
		says(t, alone, "suppressed", "this kind of email is turned off")
	})

	// CR-490's P2: a failed send goes back to pending, and its next claim
	// asks of the person again.
	t.Run("a retry is asked again: someone removed after a failed send is sent nothing at the next try", func(t *testing.T) {
		ro := h.Person(t, "Ro")
		id := queue(t, ro, EventTaskAssigned, "the audit is yours", now)
		caught := sendEmail
		sendEmail = func(context.Context, emailService.SendOptions) (emailService.SendResult, error) {
			return emailService.SendResult{}, errors.New("provider answered 503")
		}
		processBatch(h.Ctx)
		sendEmail = caught
		var status string
		var attempts int
		if err := h.Env.PG.QueryRow(`SELECT status, attempts FROM notification_email_queue WHERE id = $1`, id).Scan(&status, &attempts); err != nil {
			t.Fatal(err)
		}
		if status != "pending" || attempts != 1 {
			t.Fatalf("after a failed send the row is %s with %d attempts, want pending with 1", status, attempts)
		}
		h.Exec(t, `UPDATE users SET deleted_at = NOW(), updated_at = NOW() WHERE id = $1`, ro.ID)
		h.Exec(t, `UPDATE notification_email_queue SET next_retry_at = NOW() - interval '1 second' WHERE id = $1`, id)
		got := h.SendAsDue(t)
		if len(got[ro.Email]) != 0 {
			t.Errorf("Ro, removed before the retry, was sent %+v", got[ro.Email])
		}
		says(t, id, "suppressed", "no longer in the workspace")
	})

	// CR-490's P1 and CR-489's probe: a reminder asked for by email is queued
	// though their email is off (Event.Requested); the claim sends it too.
	t.Run("a reminder they asked for by email is sent though their email is off", func(t *testing.T) {
		t.Setenv("EMAIL_ESSENTIAL_ONLY", "")
		t.Setenv("DEMO_MODE", "")
		maya := h.Person(t, "Maya")
		h.Exec(t, `UPDATE users_notification_preferences SET email_enabled = false WHERE user_id = $1`, maya.ID)
		if n := Dispatch(context.Background(), Event{Type: EventCalendarReminder, Title: "Design review in 1 hour", Body: "at 10:15",
			CTAURL: "https://example.com/app/calendar", DedupKeyParts: []string{"asked-" + uuid.NewString()},
			Recipients: []Recipient{{UserUUID: maya.ID}}, Requested: true, SkipOnlineCheck: true, Why: "You asked for this reminder by email."}); n != 1 {
			t.Fatalf("the reminder Maya asked for: %d queued, want 1", n)
		}
		got := h.SendAsDue(t)
		if status, why := h.RowSays(t, maya); len(got[maya.Email]) != 1 || !strings.Contains(got[maya.Email][0].Subject, "Design review") || status != "sent" {
			t.Errorf("the reminder Maya asked for by email (email off) was sent %+v, row %s %q; want it, sent", got[maya.Email], status, why)
		}
	})

	// A row queued before rows said "requested" is told by its metadata's
	// empty unsubscribe token: the enqueue gives every other email its row's
	// token, and the column is NOT NULL UNIQUE.
	t.Run("a reminder asked for by email before rows said so is sent though email is off; a row with a token is not", func(t *testing.T) {
		nia, oz := h.Person(t, "Nia"), h.Person(t, "Oz")
		old := queueMeta(t, nia, EventCalendarReminder, "the standup starts in 10 minutes", now, []byte(`{"unsubscribe_token": ""}`))
		tokened := queueMeta(t, oz, EventChannelMention, "the room changed", now, []byte(`{"unsubscribe_token": "unsub-oz"}`))
		h.Exec(t, `UPDATE users_notification_preferences SET email_enabled = false WHERE user_id = ANY($1::uuid[])`, pq.Array([]string{nia.ID.String(), oz.ID.String()}))
		got := h.SendAsDue(t)
		told(t, got, nia, "the standup starts in 10 minutes", "")
		if len(got[oz.Email]) != 0 {
			t.Errorf("email off, Oz was sent %+v", got[oz.Email])
		}
		says(t, old, "sent", "")
		says(t, tokened, "suppressed", "email is turned off")
	})

	// MAIN's ruling 18:1x 19 Nov and CR-489's probe: one person's settings
	// that can't be decoded fail only their own email, never the queue.
	t.Run("settings that can't be read close only that person's email; the rest of the claim is sent, and the next", func(t *testing.T) {
		hal, ivy := h.Person(t, "Hal"), h.Person(t, "Ivy")
		bad, good := queue(t, hal, EventTaskAssigned, "the vendor list is yours", now), queue(t, ivy, EventTaskAssigned, "the floor plan is yours", now)
		// Stored, but its row's JSON can't be decoded: time.Time reads no "infinity".
		h.Exec(t, `UPDATE users_notification_preferences SET notifications_paused_until = 'infinity' WHERE user_id = $1`, hal.ID)
		t.Cleanup(func() {
			h.Exec(t, `UPDATE users_notification_preferences SET notifications_paused_until = NULL WHERE user_id = $1`, hal.ID)
		})
		got := h.SendAsDue(t)
		if len(got[hal.Email]) != 0 {
			t.Errorf("Hal, settings unreadable, was sent %+v", got[hal.Email])
		}
		told(t, got, ivy, "the floor plan is yours", "")
		says(t, bad, "suppressed", "settings unreadable")
		says(t, good, "sent", "")
		// The queue moves on: Ivy's next email goes at the next claim.
		next := queue(t, ivy, EventTaskAssigned, "the seating chart is yours", now)
		got = h.SendAsDue(t)
		told(t, got, ivy, "the seating chart is yours", "")
		says(t, next, "sent", "")
	})
}
