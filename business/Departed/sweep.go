package business

import (
	"context"
	"strconv"
	"strings"
	"time"

	followBusiness "github.com/akashc777/OneCamp/business/Follow"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	sweepBusiness "github.com/akashc777/OneCamp/business/Sweep"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	userModel "github.com/akashc777/OneCamp/models/postgres/User"
)

// The Inbox notice an admin gets about someone who left with work under their
// name: its kind, and the kind of thing it is about.
const (
	NoticeEvent = "member.left_work"
	NoticeKind  = "departed_member"
)

// SweepName is the sweep that tells admins.
const SweepName = "guest.link.departed"

func init() {
	sweepBusiness.Jobs.Register(sweepBusiness.Job{Name: SweepName, Every: 15 * time.Minute, Run: TellAdmins})
	followBusiness.RegisterNoticeKind(NoticeKind, noticeNames)
}

// Seams for tests: the admins, telling them, and whether a reader is one.
var (
	adminUsers = func(ctx context.Context) ([]*userModel.User, error) {
		users, _, err := userDomain.GetAllAdminUsers(ctx, userDomain.LiveAdmins, 0, 200)
		return users, err
	}
	tell        = notificationBusiness.Tell
	activeAdmin = userDomain.IsActiveAdminUUID
)

// TellAdmins tells each admin, once in their Inbox, about each person who
// left with docs or links still under their name. Each telling has its own
// key (Tell writes a notice once per key and person), so a pass that finds the
// same person again tells nobody twice. People of the demo's own are left out
// (List), and so are admins of it.
func TellAdmins(ctx context.Context) error {
	people, err := List(ctx)
	if err != nil || len(people) == 0 {
		return err
	}
	users, err := adminUsers(ctx)
	if err != nil {
		return err
	}
	recipients := notificationBusiness.InboxAdmins(users)
	if len(recipients) == 0 {
		return nil
	}
	for _, p := range people {
		tell(ctx, notificationBusiness.Notice{
			Kind:          NoticeEvent,
			ResourceKind:  NoticeKind,
			ResourceUUID:  p.UserUUID,
			ResourceTitle: p.Name,
			// "work" is the summary in words, so the Inbox says it without
			// a formatter of its own on its first load.
			Data:     map[string]string{"docs": strconv.Itoa(p.Docs), "boards": strconv.Itoa(p.Boards), "links": strconv.Itoa(p.Links), "work": Work(p.Docs, p.Boards, p.Links)},
			DedupKey: "departed:" + strings.ToLower(p.UserUUID),
			Title:    p.Name + " left with " + Work(p.Docs, p.Boards, p.Links) + " under their name",
			Body:     "Hand them on in Settings, under Docs.",
			Path:     "/app/admin?tab=docs",
		}, recipients)
	}
	return nil
}

// noticeNames is how an admin's Inbox names a notice about someone who left:
// by their name, and openable only by someone who is an admin now.
func noticeNames(ctx context.Context, readerUUID string, ids []string) (map[string]bool, map[string]string, error) {
	readable, titles := map[string]bool{}, map[string]string{}
	if !activeAdmin(ctx, readerUUID) {
		return readable, titles, nil
	}
	named, err := names(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range ids {
		readable[id] = true
		if n := named[strings.ToLower(id)]; n != "" {
			titles[id] = n
		} else {
			titles[id] = "Someone who left"
		}
	}
	return readable, titles, nil
}
