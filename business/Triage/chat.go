package business

// The chat door in every edition (forms06, TR-8): a member who may add tasks
// to a project sends a message to its triage, beside making it a task
// straight on the board. The task is made as any task they make is; it waits
// in triage as asked FromChat, its requester the message's author, so the
// author is told how triage decided it (tellRequester). The item keeps the
// message it came from, and the queue links back to it only for a reader who
// may read that message now (sentFrom).

import (
	"context"
	"errors"
	"strings"

	taskAdapter "github.com/akashc777/OneCamp/adapter/Task"
	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	slaBusiness "github.com/akashc777/OneCamp/business/SLA"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	triageModel "github.com/akashc777/OneCamp/models/postgres/Triage"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// The kinds of message a request is sent from: a post in a channel, or a
// direct or group message, as triage_items.message_kind takes them
// (migration 646).
const (
	MessagePost = "post"
	MessageChat = "chat"
)

// MessageRef is the message a request was sent from: its kind and its id,
// as the task's create names it (the one type).
type MessageRef = taskAdapter.MessageRef

// SentFrom is the message a waiting request was sent from, as the queue shows
// it to a reader who may read it: its kind and id, the channel of a post, and
// the address of a direct or group message as the reader opens it.
type SentFrom struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	ChannelID string `json:"channel_id,omitempty"`
	Path      string `json:"path,omitempty"`
}

// ErrMessageUnseen is a message the sender may not read, one that is gone, or
// a reference that names none: nothing is made, and the answer is the same
// for all three, so it never says whether a message exists.
var ErrMessageUnseen = errors.New("triage: that message can't be sent to triage")

// entityKind is the business/EntityLink kind whose reader decides a message
// of kind k: the one rule for who may read it.
func entityKind(k string) string {
	switch k {
	case MessagePost:
		return "message"
	case MessageChat:
		return "chat"
	}
	return ""
}

// Seams for tests: the message rule, and the SLA states a reader reads.
var (
	readEntities = entityLinkBusiness.ReadMany
	slaStatesOf  = slaBusiness.StatesOf
)

func subjectOf(who *userModels.UserInfo) accessBusiness.Subject {
	return accessBusiness.Subject{UserUID: who.UserDgraphInfo.Uid, UserUUID: who.UserDgraphInfo.Uuid}
}

// AskerOf is who asked, for a message who sends to a project's triage: the
// message's author as the server reads it, never as the client says, and
// only from a message who may read now. A project with triage off is
// ErrTriageOff; a message who may not read, a deleted one, or a reference
// that names none is ErrMessageUnseen. Whether who may add tasks to the
// project is the caller's check, as for any task they make (NeedCreateTask).
// Store calls: the triage policy, then one read of the message for who.
func AskerOf(ctx context.Context, who *userModels.UserInfo, projectID uuid.UUID, ref MessageRef) (Requester, error) {
	kind, id := entityKind(ref.Kind), strings.ToLower(strings.TrimSpace(ref.ID))
	if who == nil || kind == "" || uuid.Validate(id) != nil {
		return Requester{}, ErrMessageUnseen
	}
	if !triageOn(ctx, projectID.String()) {
		return Requester{}, ErrTriageOff
	}
	got, err := readEntities(ctx, subjectOf(who), []entityLinkBusiness.Ref{{Kind: kind, ID: id}})
	if err != nil {
		return Requester{}, err
	}
	if len(got) != 1 || got[0].Access != entityLinkBusiness.AccessOK {
		return Requester{}, ErrMessageUnseen
	}
	r := Requester{Message: MessageRef{Kind: ref.Kind, ID: id}}
	if by, err := uuid.Parse(dataText(got[0].Data, "by_uuid")); err == nil {
		r.UserUUID = &by
	}
	r.Name = dataText(got[0].Data, "by_name")
	return r, nil
}

func dataText(d map[string]any, key string) string {
	s, _ := d[key].(string)
	return s
}

// sentFrom is the message each of items was sent from, by task id, for the
// reader who may read it now: one read of every message the queue names,
// each kind read once (business/EntityLink ReadMany). A message they may not
// read, or one that is gone, is left out, so the queue names nothing of it.
// A read that fails names none (logged): the queue still lists its work.
func sentFrom(ctx context.Context, who *userModels.UserInfo, items []triageModel.Item) map[uuid.UUID]*SentFrom {
	var refs []entityLinkBusiness.Ref
	var tasks []uuid.UUID
	var kinds []string
	for _, it := range items {
		if k := entityKind(it.MessageKind); k != "" && it.MessageID != "" {
			refs = append(refs, entityLinkBusiness.Ref{Kind: k, ID: it.MessageID})
			tasks, kinds = append(tasks, it.TaskUUID), append(kinds, it.MessageKind)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	got, err := readEntities(ctx, subjectOf(who), refs)
	if err != nil || len(got) != len(refs) {
		helpers.LogErrorWithContext(ctx, "business/Triage: the messages the queue was sent from couldn't be read, so it names none: %v", err)
		return nil
	}
	out := make(map[uuid.UUID]*SentFrom, len(refs))
	for i, e := range got {
		if e.Access != entityLinkBusiness.AccessOK {
			continue
		}
		out[tasks[i]] = &SentFrom{Kind: kinds[i], ID: refs[i].ID, ChannelID: dataText(e.Data, "channel_id"), Path: dataText(e.Data, "path")}
	}
	return out
}

// timersOf is where each waiting task's SLA timer stands for the request's
// reader, by task id, as the lists lay it (business/SLA StatesOf): none
// unless they read the project's SLA state (its members, while its SLAs are
// on). A read that fails shows none (logged).
func timersOf(ctx context.Context, projectID uuid.UUID, items []triageModel.Item) map[string]*dgraphStruct.TaskSLA {
	ids := make([]uuid.UUID, len(items))
	for i, it := range items {
		ids[i] = it.TaskUUID
	}
	states, err := slaStatesOf(ctx, projectID, ids)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Triage: the queue's SLA timers couldn't be read, so it shows none: %v", err)
		return nil
	}
	return states
}
