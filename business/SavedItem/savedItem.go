// Package business (SavedItem) is Save for later: a member keeps a message, a
// task or a doc to come back to, and can ask to be reminded of it. When the
// time comes the item bubbles up: it moves to the top of their Later list, an
// open app shows it, and a push reaches a closed one.
//
// Reminders ride the durable scheduler (business/Scheduler), so they survive
// restarts and fire once across replicas. A job carries the reminder time it
// was queued for; when a member changes or clears the reminder, the old job
// finds a different time on the item and does nothing, so jobs never need to
// be found and cancelled.
package business

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	schedulerBusiness "github.com/akashc777/OneCamp/business/Scheduler"
	savedItemDomain "github.com/akashc777/OneCamp/domain/SavedItem"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	followModel "github.com/akashc777/OneCamp/models/postgres/Follow"
	model "github.com/akashc777/OneCamp/models/postgres/SavedItem"
	jobModel "github.com/akashc777/OneCamp/models/postgres/ScheduledJob"
	"github.com/akashc777/OneCamp/models/taskread"
	"github.com/google/uuid"
)

// ItemTypes are the things that can be saved.
var ItemTypes = map[string]bool{
	"post":    true, // a channel message
	"comment": true, // a reply in a thread
	"chat":    true, // a direct message
	"task":    true,
	"doc":     true,
	"project": true,
	"board":   true,
	// A reminder: a /remind that fired (SaveFired) waits in Later, due the
	// moment it fired, for whoever missed its toast and push; one the
	// assistant set (set_reminder) has nothing saved behind it and is due
	// when it should come back.
	"reminder": true,
	// An Inbox snooze (linear-45 #1): a notice's own entry, its id the key
	// the feed sends with it, its time when the notice comes back. The Inbox
	// and its badge leave the notice out until then (domain/ReadState); its
	// due job tells them and ends it; Remove ends it at once (always soft).
	savedItemDomain.InboxType: true,
}

const (
	maxOpenItems = 1000
	maxTitle     = 300
	maxContext   = 200
	listLimit    = 200
	// A reminder may not be further away than this.
	maxAhead = 366 * 24 * time.Hour
	// A reminder a little in the past (a slow click on "in 1 minute") still
	// counts; anything older is a mistake.
	pastSlack = 2 * time.Minute
)

// A link must be a path inside the app. It is followed by the member's own
// browser, so an outside URL here would be an open redirect.
var linkRe = regexp.MustCompile(`^/app/[A-Za-z0-9/_\-]+(\?[A-Za-z0-9_\-=&%.]*)?$`)

// Errors a member can act on.
var (
	ErrInvalid  = errors.New("invalid saved item")
	ErrTooMany  = errors.New("too many saved items")
	ErrNotFound = model.ErrNotFound
)

// SaveInput is what the app sends to save something.
type SaveInput struct {
	ItemType string     `json:"item_type"`
	ItemID   string     `json:"item_id"`
	Link     string     `json:"link"`
	Title    string     `json:"title"`
	Context  string     `json:"context"`
	RemindAt *time.Time `json:"remind_at"`
	// Keys are an Inbox snooze's notices (linear-45 P2): every key the feed
	// folded into the row snoozed, one to helpers.MaxFeedItemKeys, as Dismiss
	// takes them. The row is snoozed whole, as one entry. A snooze of one
	// notice may name it by ItemID instead (P1); never both.
	Keys []string `json:"keys"`
}

func init() {
	schedulerBusiness.RegisterJobHandler(jobModel.JobTypeSavedItem, runReminder)
}

// Validate checks and tidies an input. now is passed in for tests.
func (in *SaveInput) Validate(now time.Time) error {
	in.ItemType = strings.TrimSpace(in.ItemType)
	in.ItemID = strings.TrimSpace(in.ItemID)
	in.Link = strings.TrimSpace(in.Link)
	if in.ItemType == savedItemDomain.InboxType {
		if err := in.snoozeKeys(); err != nil {
			return err
		}
	} else if in.Keys != nil {
		return ErrInvalid // only a snooze names several things
	}
	if !ItemTypes[in.ItemType] || in.ItemID == "" || len(in.ItemID) > 128 {
		return ErrInvalid
	}
	if len(in.Link) > 512 || !linkRe.MatchString(in.Link) {
		return ErrInvalid
	}
	in.Title = clip(oneLine(in.Title), maxTitle)
	in.Context = clip(oneLine(in.Context), maxContext)
	return ValidateRemindAt(in.RemindAt, now)
}

// snoozeKeys checks a snooze's keys by the check Dismiss's get (helpers.
// ValidFeedItemKeys: one to helpers.MaxFeedItemKeys, each a key the feed
// makes), each also no longer than an item id, kept once each in the order
// sent; the first names the entry (ItemID). A snooze always has a time.
func (in *SaveInput) snoozeKeys() error {
	if in.Keys == nil && in.ItemID != "" {
		in.Keys = []string{in.ItemID} // P1's snooze of one notice
	} else if in.ItemID != "" {
		return ErrInvalid
	}
	if in.RemindAt == nil || !helpers.ValidFeedItemKeys(in.Keys) {
		return ErrInvalid
	}
	keys := make([]string, 0, len(in.Keys))
	for _, k := range in.Keys {
		if len(k) > 128 {
			return ErrInvalid
		}
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	in.Keys, in.ItemID = keys, keys[0]
	return nil
}

// ValidateRemindAt accepts no reminder, or one from about now to a year ahead.
func ValidateRemindAt(t *time.Time, now time.Time) error {
	if t == nil {
		return nil
	}
	if t.Before(now.Add(-pastSlack)) || t.After(now.Add(maxAhead)) {
		return ErrInvalid
	}
	return nil
}

// Save stores something for the member, or refreshes it if already saved. An
// Inbox snooze saves every notice of its row as one group, one entry.
func Save(ctx context.Context, userID uuid.UUID, in SaveInput) (*model.SavedItem, error) {
	now := time.Now()
	if err := in.Validate(now); err != nil {
		return nil, err
	}
	open, _, err := model.Counts(ctx, userID, now)
	if err != nil {
		return nil, err
	}
	if open >= maxOpenItems {
		return nil, ErrTooMany
	}
	if in.ItemType == savedItemDomain.InboxType {
		item, err := model.SaveGroup(ctx, userID, in.Keys, in.Link, in.Title, in.Context, in.RemindAt)
		if err != nil {
			return nil, err
		}
		schedule(ctx, item)
		return item, nil
	}
	item, err := model.Save(ctx, &model.SavedItem{
		UserID: userID, ItemType: in.ItemType, ItemID: in.ItemID,
		Link: in.Link, Title: in.Title, Context: in.Context, RemindAt: in.RemindAt,
	})
	if err != nil {
		return nil, err
	}
	schedule(ctx, item)
	return item, nil
}

// SaveFired keeps a /remind that fired in the member's Later list: due now,
// and already told of (the reminder sends its own toast and push), so it waits
// at the top of Later and nothing more is sent for it. A toast reaches an open
// tab and a push a phone; the desktop app, an install without Firebase and
// anyone offline when it fired had neither, and the reminder was lost.
// reminderID names the reminder, so one that repeats comes back to the top of
// Later each time it fires rather than piling up.
func SaveFired(ctx context.Context, userID uuid.UUID, reminderID, text string) (*model.SavedItem, error) {
	now := time.Now()
	in := SaveInput{ItemType: "reminder", ItemID: reminderID, Link: "/app/later", Title: text, RemindAt: &now}
	if err := in.Validate(now); err != nil {
		return nil, err
	}
	open, _, err := model.Counts(ctx, userID, now)
	if err != nil {
		return nil, err
	}
	if open >= maxOpenItems {
		return nil, ErrTooMany
	}
	item, err := model.Save(ctx, &model.SavedItem{
		UserID: userID, ItemType: in.ItemType, ItemID: in.ItemID,
		Link: in.Link, Title: in.Title, Context: in.Context, RemindAt: in.RemindAt,
	})
	if err != nil {
		return nil, err
	}
	if _, err := model.MarkReminded(ctx, item.ID, *item.RemindAt); err != nil {
		helpers.LogErrorWithContext(ctx, "business/SavedItem SaveFired mark reminded err: %+v", err)
	}
	return item, nil
}

// SetReminder replaces the reminder on one of the member's items.
func SetReminder(ctx context.Context, userID, id uuid.UUID, remindAt *time.Time) (*model.SavedItem, error) {
	if err := ValidateRemindAt(remindAt, time.Now()); err != nil {
		return nil, err
	}
	item, err := model.SetReminder(ctx, userID, id, remindAt)
	if err != nil {
		return nil, err
	}
	// A snooze without a time is over: it ends, as Remove ends it.
	if remindAt == nil && item.ItemType == savedItemDomain.InboxType {
		return model.SetDone(ctx, userID, id, true)
	}
	schedule(ctx, item)
	return item, nil
}

// SetDone finishes or reopens one of the member's items.
func SetDone(ctx context.Context, userID, id uuid.UUID, done bool) (*model.SavedItem, error) {
	return model.SetDone(ctx, userID, id, done)
}

// Delete removes one of the member's items; an Inbox snooze is ended, kept
// and done (model.Delete): every delete of a snooze is soft.
func Delete(ctx context.Context, userID, id uuid.UUID) error {
	return model.Delete(ctx, userID, id)
}

// ListResult is the Later list with its counts.
type ListResult struct {
	Items []*model.SavedItem `json:"items"`
	Open  int                `json:"open"`
	Due   int                `json:"due"`
}

// List returns the member's open or finished items and the open/due counts.
func List(ctx context.Context, userID uuid.UUID, done bool) (*ListResult, error) {
	now := time.Now()
	items, err := model.List(ctx, userID, done, now, listLimit)
	if err != nil {
		return nil, err
	}
	open, due, err := model.Counts(ctx, userID, now)
	if err != nil {
		return nil, err
	}
	// A task saved for later that's restricted from them now leaves the list,
	// and its counts (models/taskread): a list never names what its reader
	// can't open.
	tr, err := taskread.ForReader(ctx, userID.String())
	if err != nil {
		return nil, err
	}
	if !tr.Empty() {
		kept := items[:0]
		for _, it := range items {
			if it != nil && it.ItemType == savedTask && tr.Hides(it.ItemID) {
				continue
			}
			kept = append(kept, it)
		}
		items = kept
		hiddenOpen, hiddenDue, err := model.CountsAmong(ctx, userID, now, savedTask, tr.IDs())
		if err != nil {
			return nil, err
		}
		open, due = open-hiddenOpen, due-hiddenDue
	}
	return &ListResult{Items: items, Open: open, Due: due}, nil
}

// savedTask is a saved item that is a task.
const savedTask = "task"

type reminderPayload struct {
	ID       string    `json:"id"`
	RemindAt time.Time `json:"remind_at"`
	// Group is an Inbox snooze's group (model SavedItem.Group): the job
	// brings the whole group back, once, whichever of its entries it names.
	Group string `json:"group,omitempty"`
}

// schedule queues the reminder for an item, if it has one. A failure to queue
// is logged, not returned: the item is saved, and it still bubbles to the top
// of Later when due because the list orders by remind_at.
func schedule(ctx context.Context, item *model.SavedItem) {
	if item == nil || item.RemindAt == nil || item.DoneAt != nil {
		return
	}
	p := reminderPayload{ID: item.ID.String(), RemindAt: *item.RemindAt}
	if item.ItemType == savedItemDomain.InboxType {
		p.Group = item.Group().String()
	}
	payload, _ := json.Marshal(p)
	if _, err := schedulerBusiness.Enqueue(ctx, schedulerBusiness.EnqueueInput{
		JobType:     jobModel.JobTypeSavedItem,
		UserUUID:    item.UserID,
		PayloadJSON: string(payload),
		RunAt:       item.RemindAt.UTC(),
		MaxAttempts: 3,
	}); err != nil {
		helpers.LogErrorWithContext(ctx, "business/SavedItem schedule err: %+v", err)
	}
}

// DueNotice is what an open app receives when an item comes due.
type DueNotice struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Link  string `json:"link"`
	// ItemType and ItemID name what came due: for an Inbox snooze, the
	// notice's key, so the app marks that row unread and reads the Inbox again.
	ItemType string `json:"item_type"`
	ItemID   string `json:"item_id"`
	// Keys are every notice of a snoozed row that came back: one notice for
	// the whole row.
	Keys []string `json:"keys,omitempty"`
}

func runReminder(ctx context.Context, job *jobModel.ScheduledJob) error {
	var p reminderPayload
	if err := json.Unmarshal([]byte(job.Payload), &p); err != nil {
		return nil // a bad payload will not get better on retry
	}
	if p.Group != "" {
		group, err := uuid.Parse(p.Group)
		if err != nil {
			return nil
		}
		back, err := comeBack(ctx, job.UserUuid, group, p.RemindAt)
		if err != nil || back {
			return err
		}
		// Nothing in that group: it moved, ended or came back already, or it
		// is gone (627 went down and up since this job was queued). The entry
		// itself, still open at this time, brings back the group it is in now.
	}
	id, err := uuid.Parse(p.ID)
	if err != nil {
		return nil
	}
	item, err := model.GetByID(ctx, id)
	if errors.Is(err, model.ErrNotFound) {
		return nil // removed since
	}
	if err != nil {
		return err
	}
	if item.UserID != job.UserUuid || item.DoneAt != nil || item.RemindAt == nil || !item.RemindAt.Equal(p.RemindAt) {
		return nil // finished, or its reminder was changed after this job was queued
	}
	// A snooze queued before groups (P1) is its own group.
	if item.ItemType == savedItemDomain.InboxType {
		_, err := comeBack(ctx, item.UserID, item.Group(), *item.RemindAt)
		return err
	}
	sent, err := model.MarkReminded(ctx, item.ID, *item.RemindAt)
	if err != nil {
		return err
	}
	if !sent {
		return nil // another worker already delivered it
	}

	title := item.Title
	if title == "" {
		title = "Something you saved for later"
	}
	// A task restricted from them since it was saved says nothing of itself.
	if item.ItemType == savedTask {
		tr, err := taskread.For(ctx, item.UserID.String())
		if err != nil {
			return err
		}
		if tr.Hides(item.ItemID) {
			title = "Something you saved for later"
		}
	}
	tell(ctx, item, title, *item.RemindAt)
	return nil
}

// comeBack brings back the person's snoozed group whose time at has come. One
// statement (model EndGroup) ends every snooze in it, kept and done, and
// stamps when it came back, so the Inbox and its badge count its notices
// unread again, on every device (domain/SavedItem ReturnedMarks); then one
// notice and one push tell them, for the whole row. The statement is the
// claim: a group moved, ended or already brought back by another worker, or
// not the job's person's, answers nothing, and nothing is sent. Its notices
// read before the snooze are made unread again (one statement), so the badge
// counts them as the Inbox does and opening them reads them again. It answers
// whether the group came back.
func comeBack(ctx context.Context, user, group uuid.UUID, at time.Time) (bool, error) {
	entry, err := model.EndGroup(ctx, user, group, at)
	if err != nil || entry == nil {
		return false, err
	}
	if ids := noticeIDs(entry.Keys); len(ids) > 0 {
		if _, err := unreadReturned(ctx, user, ids); err != nil {
			helpers.LogErrorWithContext(ctx, "business/SavedItem comeBack could not make returned notices unread err: %+v", err)
		}
	}
	title := entry.Title
	if title == "" {
		title = "Something you saved for later"
	}
	tell(ctx, entry, title, at)
	return true, nil
}

// unreadReturned makes notices unread again (models/postgres/Follow), a seam
// for the tests.
var unreadReturned = followModel.UnreadReturned

// noticeKeyPrefix starts an Inbox notice's feed key ("NOTICE|id|<id>",
// business/Activity itemKey).
const noticeKeyPrefix = "NOTICE|id|"

// noticeIDs is the notices among a group's feed keys, by id. Pure.
func noticeIDs(keys []string) []uuid.UUID {
	var ids []uuid.UUID
	for _, k := range keys {
		if rest, ok := strings.CutPrefix(k, noticeKeyPrefix); ok {
			if id, err := uuid.Parse(rest); err == nil {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// tell sends an item that came due at `at` to its person's open apps, and a
// push to their devices.
func tell(ctx context.Context, item *model.SavedItem, title string, at time.Time) {
	mqttBusiness.PublishMessageToUser(item.UserID.String(), mqttStruct.MESSAGE_SAVED_ITEM_DUE, DueNotice{
		ID: item.ID.String(), Title: title, Link: item.Link, ItemType: item.ItemType, ItemID: item.ItemID, Keys: item.Keys,
	})
	push(ctx, item.UserID.String(), title, item.Link, "later:"+item.ID.String()+":"+at.UTC().Format(time.RFC3339))
}

// push wakes a closed or backgrounded app, and tells the desktop app, whose
// webview has no push (business/Notification Deliver); the notice goes out
// with push switched off too. noticeID names this reminder of this item. Best
// effort: a member who hears nothing still finds the item at the top of Later.
func push(ctx context.Context, userID, title, link, noticeID string) {
	data := map[string]string{
		firebaseInit.FIREBASE_PUSH_DATA_TYPE:    firebaseInit.FIREBASE_PUSH_DATA_TYPE_LATER,
		firebaseInit.FIREBASE_PUSH_DATA_TYPE_ID: link,
		firebaseInit.FIREBASE_PUSH_DATA_TITLE:   "Saved for later",
		firebaseInit.FIREBASE_PUSH_DATA_BODY:    title,
	}
	notificationBusiness.Deliver(ctx, []string{userID}, data, noticeID)
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}
