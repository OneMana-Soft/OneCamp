package business

import (
	"context"
	"errors"
	"strings"
	"time"

	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	configModels "github.com/akashc777/OneCamp/models/postgres/Config"
	guestModel "github.com/akashc777/OneCamp/models/postgres/Guest"
	authService "github.com/akashc777/OneCamp/services/Auth"
	emailService "github.com/akashc777/OneCamp/services/Email"
	"github.com/google/uuid"
)

// A guest invited to one board (claude-boards-08 + miro-33): a named guest
// grant, never a user. Its token opens that board alone, at the role it was
// given, until its end; it goes only into the mail to its address.

// The refusals an invite gets beyond a link's.
var (
	// ErrInviteDays is an end an invite doesn't take, "never" among them: 400.
	ErrInviteDays = &PublishInvalid{"An invite lasts 7, 14, 30 or 90 days."}
	// ErrInviteNeverEnds is "never" asked of an invite already made: 400,
	// its end kept.
	ErrInviteNeverEnds = &PublishInvalid{"An invite always ends: give it 7, 14, 30 or 90 days."}
	// ErrInviteAddress is an invite to something that isn't an address: 400.
	ErrInviteAddress = &PublishInvalid{"Write the guest's email address."}
	// ErrInviteMember is an invite to a workspace member's address: 409,
	// they are added to the board as a person.
	ErrInviteMember = errors.New("guest: that address is a member's")
	// ErrInviteDeactivated is an invite to the address of a member the
	// workspace turned off (deactivated or removed): 409. An admin brings
	// them back; a board's invite is no way back in.
	ErrInviteDeactivated = errors.New("guest: that address is a deactivated member's")
	// ErrInviteLive is a second live invite to one address on one board: 409.
	ErrInviteLive = errors.New("guest: that address already has a live invite")
)

// InviteUnsent is an invite whose mail the mailer refused: its grant is
// revoked (the row kept), and the inviter is told Reason (503).
type InviteUnsent struct{ Reason string }

func (e *InviteUnsent) Error() string { return "guest: the invite wasn't sent: " + e.Reason }

// inviteSendWait bounds the wait for the mailer's answer, as an invitation to
// the workspace waits: the inviter is told whether it went.
const inviteSendWait = 10 * time.Second

// InviteDays is how long a board invite lasts: 7, 14 (the default, for 0),
// 30 or 90 days; never, and any other number, refused. Pure.
func InviteDays(days int, never bool) (time.Duration, error) {
	if never {
		return 0, ErrInviteDays
	}
	switch days {
	case 0:
		return resourceGrantTTL, nil
	case 7, 14, 30, 90:
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return 0, ErrInviteDays
}

// NormalInviteAddress is an invite's address as it is kept and compared:
// trimmed and in lower case, "" when it isn't an address. Pure.
func NormalInviteAddress(s string) string {
	addr := helpers.NormalizeEmail(s)
	if !helpers.AddressIsASCII(addr) || !helpers.IsEmailAddress(addr) {
		return ""
	}
	return addr
}

// BoardInvite is one invite of a guest to one board, as asked.
type BoardInvite struct {
	// Board is the board, as its reader read it (the caller answers 404 to
	// someone who can't).
	Board *dgraphStruct.DgraphBoard
	// ByID and ByUUID are the inviter, as a user and as the board's rules
	// name them; ByName and ByEmail are who the mail is from and where its
	// replies go.
	ByID            uuid.UUID
	ByUUID          string
	ByName, ByEmail string
	Email, Role     string
	Days            int
	Never           bool
	Password        string
}

// Invited is an invite made: its grant, its address, and whether its mail
// went (false only on the demo, which mails no one).
type Invited struct {
	Grant  *ResourceGrant
	Email  string
	Mailed bool
}

// InviteToBoard invites a guest to one board: whoever may share it
// (boardBusiness.GuestInviteRefusal: the board's MayShare and the role cap),
// for 7, 14, 30 or 90 days (InviteDays), to an outsider's address
// (addressRefusal: no member's, live or deactivated) that holds no live invite
// to this board. The grant is made on a link's path
// (createLink: the guest policy, the label rule, the workspace's link cap, the
// password's hash), then mailed to the address; a mail the mailer refuses
// revokes it (*InviteUnsent). The raw token goes only into the mail.
func InviteToBoard(ctx context.Context, in BoardInvite) (*Invited, error) {
	if !guestOn() {
		return nil, ErrGuestDisabled
	}
	if err := boardBusiness.GuestInviteRefusal(in.Board, in.ByUUID, in.Role); err != nil {
		return nil, err
	}
	ttl, err := InviteDays(in.Days, in.Never)
	if err != nil {
		return nil, err
	}
	addr := NormalInviteAddress(in.Email)
	if addr == "" {
		return nil, ErrInviteAddress
	}
	if err := addressRefusal(ctx, addr); err != nil {
		return nil, err
	}
	grant, err := createLink(ctx, in.ByID, guestModel.ResourceBoard, in.Board.Uuid, in.Role, ttl, false, in.Password, addr)
	if err != nil {
		return nil, err
	}
	out := &Invited{Grant: grant, Email: addr}
	if helpers.DemoMode() {
		return out, nil
	}
	if err := mailBoardInvite(ctx, in, grant, addr); err != nil {
		// Not on the request's context: an inviter who has gone away while the
		// mail waited would leave a live invite nobody received.
		if rerr := RevokeGrant(context.WithoutCancel(ctx), grant.GrantID); rerr != nil {
			helpers.LogErrorWithContext(ctx, "business/Guest/InviteToBoard revoking the unsent invite %s: %+v", grant.GrantID, rerr)
		}
		return nil, &InviteUnsent{Reason: emailService.Reason(err)}
	}
	out.Mailed = true
	return out, nil
}

// addressRefusal is why addr (an invite's, normalised) may not be a guest's,
// nil when it may: the workspace's own accounts at it (userDomain.OwnAccountsAt)
// are asked of the one member check (principalBusiness.MembersAmong). A live
// member's is ErrInviteMember (they go on the board as a person); one that is
// no live member's, a deactivated or removed member's, is ErrInviteDeactivated.
// An outsider's, with no account here or only an external one, is a guest on
// purpose, under the guest policy, as a guest link's is.
func addressRefusal(ctx context.Context, addr string) error {
	ids, err := userDomain.OwnAccountsAt(ctx, addr)
	if err != nil || len(ids) == 0 {
		return err
	}
	live, err := principalBusiness.MembersAmong(ctx, ids)
	if err != nil {
		return err
	}
	if len(live) > 0 {
		return ErrInviteMember
	}
	return ErrInviteDeactivated
}

// mailBoardInvite sends an invite to addr as an invitation to the workspace
// goes (business/User SendInvitationEmail): from the workspace's sender, with
// the inviter's name and their address to reply to, under the daily reserve,
// waited for. Never its password: the inviter tells it another way.
func mailBoardInvite(ctx context.Context, in BoardInvite, grant *ResourceGrant, addr string) error {
	stored := ""
	if rows, err := configModels.GetMultipleConfigsByKeys([]string{"sender_email"}); err == nil && len(rows) > 0 {
		stored = rows[0].Value
	}
	subject, html, text := renderBoardInvite(in.ByName, in.Board.Title, userBusiness.WorkspaceAddress(),
		authService.FrontendBaseURL()+"/guest/b/"+grant.Token, grant.Capability, grant.ExpiresAt, in.Password != "")
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inviteSendWait)
	defer cancel()
	_, err := emailService.SendEmailWithOptions(sendCtx, emailService.SendOptions{
		From:    userBusiness.InviteSender(stored, emailService.SenderAddress()),
		To:      addr,
		Subject: subject,
		HTML:    html,
		Text:    text,
		ReplyTo: strings.TrimSpace(in.ByEmail),
		Tags:    map[string]string{"category": "board_guest"},
		Keep:    emailService.InvitationReserve,
	})
	if err != nil {
		helpers.LogWarnWithContext(ctx, "business/Guest/mailBoardInvite to %s not sent: %s (%v)", helpers.AddressTag(addr), emailService.Reason(err), err)
	}
	return err
}

// renderBoardInvite is a board invite's subject, HTML and plain text. The
// inviter's name and the board's title are whatever their owners typed, so
// they are in the body, escaped, never in the subject (as DefaultInviteSubject
// keeps the inviter's). Pure.
func renderBoardInvite(inviter, title, workspace, link, role string, ends *time.Time, locked bool) (string, string, string) {
	if inviter = strings.TrimSpace(inviter); inviter == "" {
		inviter = "A teammate"
	}
	if title = strings.TrimSpace(title); title == "" {
		title = "Untitled board"
	}
	can := "view it"
	switch role {
	case guestModel.CapabilityComment:
		can = "view it and comment"
	case guestModel.CapabilityEdit:
		can = "view it, comment and draw"
	}
	until := ""
	if ends != nil {
		until = " It works until " + ends.UTC().Format("2 January 2006") + "."
	}
	password := ""
	if locked {
		password = " It asks for a password, which " + inviter + " will give you another way."
	}
	subject := "You're invited to a board on " + workspace
	html := "<p>" + helpers.EscapeHTML(inviter) + " invited you to the board <strong>" + helpers.EscapeHTML(title) + "</strong> on " +
		helpers.EscapeHTML(workspace) + ", as a guest who can " + can + ".</p>" +
		`<p><a href="` + link + `">Open the board</a></p>` +
		"<p>" + helpers.EscapeHTML(strings.TrimSpace(until+password)) + "</p>"
	text := inviter + " invited you to the board \"" + title + "\" on " + workspace + ", as a guest who can " + can + ".\n\n" +
		"Open the board: " + link + "\n\n" + strings.TrimSpace(until+password)
	return subject, html, strings.TrimSpace(text)
}
