package customerBusiness

// Requests (linear-25): "Add as a request" on a message, a chat message, a
// comment (a client's among them), a mail or a form's answer keeps the quote
// and links its source to a customer and the customer to a task
// (domain/Customer: one graph node per customer, task and source). A task, and every list of tasks, then shows how
// many customers asked for it and, to the people money is for, their revenue.
//
// WHO (the server decides every one of these; the web only follows):
//   - Adding a request: a member (never a guest or a bot) who can see the task
//     (Work Access NeedView) and open its source (business/EntityLink, by the
//     source kind's own rule); a request typed by hand has no source.
//   - Reading a task's requests and counts: a member who can see the task.
//     A source the reader can't open is answered without its link.
//   - Revenue: a workspace admin, or an admin of the task's project (the
//     billing-rates rule: money is for admins). Nobody else is sent it.
//   - Removing a request: whoever added it, anyone who can change the task,
//     or a workspace admin.
//   - Guests and clients see none of it: a client's comment becomes a request
//     when a member adds it.
//   - Every plan: nothing here is a plan's feature.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	domain "github.com/akashc777/OneCamp/domain/Customer"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModel "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// The source kinds a request is quoted from: EntityLink's kinds, each read
// by its own rule (a mail for its owner alone; a row, a form's answer among
// them, by its table's); SourceNone is a quote typed by hand.
const (
	SourceMessage = "message"
	SourceChat    = "chat"
	SourceComment = "comment"
	SourceMail    = entityLinkBusiness.KindMail
	SourceRow     = tableAccess.KindTableRow
	SourceNone    = ""
)

// maxQuote, maxLink and maxSourceID bound a request's quote, its source's
// link and its source's id (a mail's names its owner and the conversation).
const (
	maxQuote    = 4000
	maxLink     = 500
	maxSourceID = 120
)

// MaxDemand is how many tasks one counts read names.
const MaxDemand = 500

// ErrNotVisible is a task, request or source the person can't see: answered
// as not there, so nothing says it exists.
var ErrNotVisible = errors.New("customers: that isn't there")

// Where tasks and sources are read and decided (seams for tests).
var (
	taskFor      = taskBusiness.TaskFor
	judgeTasks   = workAccess.JudgeTasks
	readEntities = entityLinkBusiness.ReadMany
	addRequest   = domain.AddRequest
	taskRequests = domain.TaskRequests
	requestByID  = domain.RequestByID
	dropRequest  = domain.RemoveRequest
	demandOf     = domain.Demand
)

// RequestInput is a request to add: the task, the customer (a listed one's
// id, or a new one), the quote, and where it was quoted from.
type RequestInput struct {
	Task        string       `json:"task_uuid"`
	Customer    string       `json:"customer_id"`
	NewCustomer *NewCustomer `json:"new_customer,omitempty"`
	Quote       string       `json:"quote"`
	SourceKind  string       `json:"source_kind"`
	SourceID    string       `json:"source_id"`
	// SourceLink is the source's path in the app ("/app/..."), never an
	// address elsewhere.
	SourceLink string `json:"source_link"`
}

// Request is one request as a member reads it.
type Request struct {
	ID         string   `json:"id"`
	Customer   Customer `json:"customer"`
	Quote      string   `json:"quote"`
	SourceKind string   `json:"source_kind,omitempty"`
	// SourceLink is left out when the reader can't open the source.
	SourceLink string `json:"source_link,omitempty"`
	AddedBy    string `json:"added_by,omitempty"`
	AddedAt    string `json:"added_at"`
	CanRemove  bool   `json:"can_remove"`
}

// TaskRequests is a task's requests as one member reads them, with its
// counts.
type TaskRequests struct {
	Requests []Request `json:"requests"`
	Demand   Demand    `json:"demand"`
	// Added is the request an add made or brought back (its Undo's id); empty
	// when the add changed nothing, so Undo never takes off a request that
	// was there before.
	Added string `json:"added,omitempty"`
}

// Demand is how many customers asked for a task (each once, however often),
// in how many requests, and their revenue to the people money is for.
type Demand struct {
	Customers int      `json:"customers"`
	Requests  int      `json:"requests"`
	Revenue   *float64 `json:"revenue,omitempty"`
}

// sourceOK checks a request's source: a kind this knows, an id and a link
// for any source, and a link that stays in the app. Pure.
func sourceOK(in *RequestInput) error {
	in.SourceKind = strings.TrimSpace(in.SourceKind)
	in.SourceID = strings.TrimSpace(in.SourceID)
	in.SourceLink = strings.TrimSpace(in.SourceLink)
	switch in.SourceKind {
	case SourceNone:
		in.SourceID, in.SourceLink = "", ""
		return nil
	case SourceMessage, SourceChat, SourceComment, SourceMail, SourceRow:
	default:
		return &Refusal{"A request comes from a message, a chat, a comment, a mail or a form's answer."}
	}
	if in.SourceID == "" || len(in.SourceID) > maxSourceID {
		return &Refusal{"That request's source isn't one this knows."}
	}
	if len(in.SourceLink) > maxLink || !inApp(in.SourceLink) {
		in.SourceLink = ""
	}
	return nil
}

// inApp is whether link is a path in the app: it starts with one "/", and
// holds no backslash and no control character, which a browser drops or
// turns into "/" when it reads a link ("/\t/evil.example" is
// "//evil.example" to it). Pure.
func inApp(link string) bool {
	if !strings.HasPrefix(link, "/") || strings.HasPrefix(link, "//") {
		return false
	}
	for i := 0; i < len(link); i++ {
		if b := link[i]; b < 0x20 || b == 0x7f || b == '\\' {
			return false
		}
	}
	return true
}

// typedSourceID keys a quote typed by hand, which has no source of its own:
// the first 12 hex digits of its text's sha256 (trimmed, lower case), so
// another quote is another request and the same one again is the same. Pure.
func typedSourceID(quote string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(quote))))
	return hex.EncodeToString(sum[:])[:12]
}

// canOpen is, for each source (by kind and id, lower case), whether the
// reader can open it: one read per kind (EntityLink ReadMany; a task holds at
// most domain.MaxPerTask requests).
func canOpen(ctx context.Context, who accessBusiness.Subject, refs []entityLinkBusiness.Ref) (map[entityLinkBusiness.Ref]bool, error) {
	out := map[entityLinkBusiness.Ref]bool{}
	if len(refs) == 0 {
		return out, nil
	}
	got, err := readEntities(ctx, who, refs)
	if err != nil {
		return nil, err
	}
	for _, e := range got {
		if e.Access == entityLinkBusiness.AccessOK {
			out[entityLinkBusiness.Ref{Kind: e.Kind, ID: strings.ToLower(e.ID)}] = true
		}
	}
	return out, nil
}

// AddRequest adds in for who, and answers the task's requests as they read
// them now.
func AddRequest(ctx context.Context, who *userModel.UserInfo, in RequestInput) (*TaskRequests, error) {
	if !isMember(who) {
		return nil, ErrNotMember
	}
	taskID, err := uuid.Parse(strings.TrimSpace(in.Task))
	if err != nil {
		return nil, ErrNotVisible
	}
	in.Quote = strings.TrimSpace(in.Quote)
	if in.Quote == "" || utf8.RuneCountInString(in.Quote) > maxQuote {
		return nil, &Refusal{"A request keeps what the customer asked: at most 4,000 characters."}
	}
	if err := sourceOK(&in); err != nil {
		return nil, err
	}
	if _, _, err := taskFor(ctx, taskID, who, workAccess.NeedView); err != nil {
		return nil, err
	}
	if in.SourceKind != SourceNone {
		ref := entityLinkBusiness.Ref{Kind: in.SourceKind, ID: strings.ToLower(in.SourceID)}
		open, err := canOpen(ctx, accessBusiness.SubjectFor(ctx, who), []entityLinkBusiness.Ref{ref})
		if err != nil {
			return nil, err
		}
		if !open[ref] {
			return nil, ErrNotVisible
		}
	}
	// The table is read once for all the add does.
	l, err := tableFor(ctx, who)
	if err != nil {
		return nil, err
	}
	customer := strings.TrimSpace(in.Customer)
	if in.NewCustomer != nil {
		c, err := addCustomer(ctx, who, *in.NewCustomer, l)
		if err != nil {
			return nil, err
		}
		customer = c.ID
	}
	found, err := customersByID(ctx, l, []string{customer})
	if err != nil {
		return nil, err
	}
	if found[strings.ToLower(customer)] == nil {
		return nil, &Refusal{"That customer isn't listed any more: pick another, or add them again."}
	}
	sourceID := in.SourceID
	if in.SourceKind == SourceNone {
		sourceID = typedSourceID(in.Quote)
	}
	added, changed, err := addRequest(ctx, domain.Add{Customer: customer, Task: taskID.String(), SourceKind: in.SourceKind,
		SourceID: sourceID, SourceLink: in.SourceLink, Quote: in.Quote}, who.UserDgraphInfo.Uid)
	switch {
	case errors.Is(err, domain.ErrNoTask):
		return nil, ErrNotVisible
	case errors.Is(err, domain.ErrFull):
		return nil, &Refusal{"This task holds as many requests as it can: remove one first."}
	case err != nil:
		return nil, err
	}
	out, err := requestsOf(ctx, who, taskID, l)
	if err != nil {
		return nil, err
	}
	if changed {
		out.Added = added
	}
	return out, nil
}

// RequestsOf is the task's requests as who reads them, newest first, with
// its counts.
func RequestsOf(ctx context.Context, who *userModel.UserInfo, taskID uuid.UUID) (*TaskRequests, error) {
	return requestsOf(ctx, who, taskID, nil)
}

// requestsOf is RequestsOf in the Customers table l (read here, when the task
// has requests, when nil).
func requestsOf(ctx context.Context, who *userModel.UserInfo, taskID uuid.UUID, l *layout) (*TaskRequests, error) {
	if !isMember(who) {
		return nil, ErrNotMember
	}
	// TaskFor decides the view alone, and answers no standing for it:
	// canChange's judgement below says how who stands (their money with it).
	task, _, err := taskFor(ctx, taskID, who, workAccess.NeedView)
	if err != nil {
		return nil, err
	}
	out := &TaskRequests{Requests: []Request{}}
	got, err := taskRequests(ctx, task.Uuid)
	if err != nil || len(got) == 0 {
		return out, err
	}
	l, err = orTable(ctx, who, l)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(got))
	var refs []entityLinkBusiness.Ref
	for i, r := range got {
		ids[i] = r.Customer
		if r.SourceKind != SourceNone {
			refs = append(refs, entityLinkBusiness.Ref{Kind: r.SourceKind, ID: r.SourceID})
		}
	}
	rows, err := customersByID(ctx, l, ids)
	if err != nil {
		return nil, err
	}
	open, err := canOpen(ctx, accessBusiness.SubjectFor(ctx, who), refs)
	if err != nil {
		return nil, err
	}
	editor, standing, err := canChange(ctx, who, task)
	if err != nil {
		return nil, err
	}
	money := seesMoney(who, standing)
	asked := map[string]bool{}
	revenue := 0.0
	for _, r := range got {
		row := rows[strings.ToLower(r.Customer)]
		if row == nil {
			continue // a customer taken out of the table asks no more
		}
		req := Request{ID: r.UUID, Customer: l.customerOf(row, money), Quote: r.Quote, SourceKind: r.SourceKind,
			AddedAt: r.CreatedAt.UTC().Format("2006-01-02T15:04:05Z")}
		if open[entityLinkBusiness.Ref{Kind: r.SourceKind, ID: strings.ToLower(r.SourceID)}] {
			req.SourceLink = r.SourceLink
		}
		if r.CreatedBy != nil {
			req.AddedBy = helpers.FirstNonBlank(r.CreatedBy.UserFullName, r.CreatedBy.UserName)
			req.CanRemove = r.CreatedBy.Uid == who.UserDgraphInfo.Uid
		}
		req.CanRemove = req.CanRemove || editor
		out.Requests = append(out.Requests, req)
		if key := strings.ToLower(r.Customer); !asked[key] {
			asked[key] = true
			revenue += l.revenueOf(row)
		}
	}
	out.Demand.Customers, out.Demand.Requests = len(asked), len(out.Requests)
	if money {
		out.Demand.Revenue = &revenue
	}
	return out, nil
}

// canChange is whether who may change task (Work Access NeedEditTask, by the
// task rule's facts: an "assigned people only" project's assignee among
// them), or is a workspace admin; and how they stand in its project, from
// the same judgement (none read for a workspace admin, who needs none).
func canChange(ctx context.Context, who *userModel.UserInfo, task *dgraphStruct.DgraphTask) (bool, workAccess.Standing, error) {
	if isAdmin(who) {
		return true, workAccess.Standing{}, nil
	}
	verdicts, err := judgeTasks(ctx, who.UserDgraphInfo.Uuid, who.UserDgraphInfo.Uid, task)
	if err != nil {
		return false, workAccess.Standing{}, err
	}
	v := verdicts[strings.ToLower(task.Uuid)]
	return v.Move, v.Standing, nil
}

// seesMoney is whether who sees revenue on a task where they stand so: a
// workspace admin, or an admin of the task's project.
func seesMoney(who *userModel.UserInfo, s workAccess.Standing) bool {
	return isAdmin(who) || (isMember(who) && s.Role == workAccess.RoleAdmin)
}

// RemoveRequest takes request id off task for who: whoever added it, anyone
// who can change the task, or a workspace admin.
func RemoveRequest(ctx context.Context, who *userModel.UserInfo, taskID uuid.UUID, id string) error {
	if !isMember(who) {
		return ErrNotMember
	}
	task, _, err := taskFor(ctx, taskID, who, workAccess.NeedView)
	if err != nil {
		return err
	}
	r, _, err := requestByID(ctx, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if r == nil || r.Task == nil || !strings.EqualFold(r.Task.Uuid, taskID.String()) {
		return ErrNotVisible
	}
	mine := r.CreatedBy != nil && r.CreatedBy.Uid == who.UserDgraphInfo.Uid
	if !mine {
		editor, _, err := canChange(ctx, who, task)
		if err != nil {
			return err
		}
		if !editor {
			return workAccess.ErrNotAllowed
		}
	}
	_, err = dropRequest(ctx, r.UUID, taskID.String(), who.UserDgraphInfo.Uid)
	return err
}

// DemandFor is, for each of tasks (at most MaxDemand) who can see, how many
// customers asked and in how many requests, and their revenue where who sees
// money; a task they can't see is left out, as is one nobody asked for.
func DemandFor(ctx context.Context, who *userModel.UserInfo, tasks []string) (map[string]Demand, error) {
	if !isMember(who) {
		return nil, ErrNotMember
	}
	if len(tasks) > MaxDemand {
		return nil, &Refusal{"Ask for at most 500 tasks at once."}
	}
	out := map[string]Demand{}
	got, err := demandOf(ctx, tasks, who.UserDgraphInfo.Uid)
	if err != nil || len(got) == 0 {
		return out, err
	}
	var asked []*dgraphStruct.DgraphTask
	var customers []string
	for _, a := range got {
		if len(a.Customers) > 0 {
			asked = append(asked, a.Task)
			customers = append(customers, a.Customers...)
		}
	}
	if len(asked) == 0 {
		return out, nil
	}
	verdicts, err := judgeTasks(ctx, who.UserDgraphInfo.Uuid, who.UserDgraphInfo.Uid, asked...)
	if err != nil {
		return nil, err
	}
	l, err := tableFor(ctx, who)
	if err != nil {
		return nil, err
	}
	rows, err := customersByID(ctx, l, customers)
	if err != nil {
		return nil, err
	}
	for key, a := range got {
		v, ok := verdicts[key]
		if !ok || !v.See || len(a.Customers) == 0 {
			continue
		}
		d := Demand{}
		seen := map[string]bool{}
		revenue := 0.0
		for _, c := range a.Customers {
			row := rows[strings.ToLower(c)]
			if row == nil {
				continue
			}
			d.Requests++
			if !seen[strings.ToLower(c)] {
				seen[strings.ToLower(c)] = true
				revenue += l.revenueOf(row)
			}
		}
		d.Customers = len(seen)
		if d.Customers == 0 {
			continue
		}
		if seesMoney(who, v.Standing) {
			d.Revenue = &revenue
		}
		out[key] = d
	}
	return out, nil
}
