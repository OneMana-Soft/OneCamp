package entityLinkBusiness

// A mail (Mail: the person's own Gmail, business/Connector) as a live
// entity. A mail is in one person's mailbox, so it is open to that person
// alone: its id names them, "<their user uuid>:<the conversation's id>", and
// nothing else is read. Anyone else who asks finds nothing (access "none"):
// a customer request quoted from a mail (business/Customer) keeps its quote
// for everyone who sees the task, and its way back to the mail for its
// owner only.

import (
	"context"
	"strings"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	connectorBusiness "github.com/akashc777/OneCamp/business/Connector"
)

// KindMail is a conversation in a person's own Mail.
const KindMail = "mail"

func init() { RegisterKind(KindMail, readMail) }

// MailRef is the id a mail is named by: its owner's user uuid and the
// conversation's id. Pure.
func MailRef(owner, thread string) string { return strings.ToLower(owner) + ":" + thread }

// readMail: a mail its owner asks for, by an id MailRef shapes; nothing for
// anyone else. Pure: Gmail is never asked.
func readMail(_ context.Context, who accessBusiness.Subject, ids []string) (map[string]Entity, error) {
	out := map[string]Entity{}
	for _, id := range ids {
		// The id names its owner: it must name the asker, as MailRef shapes it.
		_, thread, ok := strings.Cut(id, ":")
		if !ok || who.UserUUID == "" || !strings.EqualFold(id, MailRef(who.UserUUID, thread)) || !connectorBusiness.ValidThreadID(thread) {
			continue
		}
		out[id] = Entity{Access: AccessOK, Title: "Email", Data: map[string]any{"thread_id": thread}}
	}
	return out, nil
}
