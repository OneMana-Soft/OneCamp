package business

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	configModels "github.com/akashc777/OneCamp/models/postgres/Config"
	"github.com/google/uuid"
)

// cacheFor is how long a read of the stored values is trusted.
const cacheFor = 15 * time.Second

// The kinds of policy, as the admin API names them.
const (
	KindBool   = "bool"
	KindInt    = "int"
	KindList   = "list"
	KindChoice = "choice"
	// KindObject is one JSON object a panel of its own keeps for a scope
	// (ObjectPolicy); never the workspace's, never in the admin's list.
	KindObject = "object"
)

// MaxObjectBytes bounds an object policy's value.
const MaxObjectBytes = 4 << 10

var (
	// ErrUnknownPolicy is a key no policy has.
	ErrUnknownPolicy = errors.New("policy: there's no such policy")
	// ErrBadValue is a value a policy can't take; its message says why.
	ErrBadValue = errors.New("policy: that value doesn't fit")
	// ErrNotRecorded is a change the audit log couldn't record: it was undone.
	ErrNotRecorded = errors.New("policy: the change couldn't be recorded, so it wasn't made")
)

// spec is one policy as the registry knows it.
type spec struct {
	key, kind, label, help string
	def                    any
	min, max               int      // for an int
	choices                []string // for a choice
	// scopes are the kinds of thing it can be set for beside the workspace
	// (ScopeProject); none, the workspace only.
	scopes []string
	// owner is the panel that sets an owned policy (ownedSpecs).
	owner string
}

// OwnerRetention is the retention panel (business/Retention), which shows
// what a rule would remove before it's saved.
const OwnerRetention = "retention"

// OwnerTriage is a project's triage panel (business/Triage), which keeps its
// rota after checking everyone on it is in the project.
const OwnerTriage = "triage"

// ErrNotOwner is an owned policy set by something other than its panel.
var ErrNotOwner = errors.New("policy: that policy is set in its own panel")

// ownedSpecs are policies a panel of their own sets, because setting one takes
// more than its value: the retention panel shows how many items a rule would
// remove before it can be saved, and its record says so. They aren't in the
// admin's list (ListAll) and Set doesn't take them; SetOwned does, for their
// owner, through the same check, record and undo as every other policy.
var ownedSpecs = []spec{
	{key: CalendarRetentionDays.Key, kind: KindInt, def: CalendarRetentionDays.Default, min: 0, max: 3650, owner: OwnerRetention,
		label: "Remove calendar events that ended this many days ago",
		help:  "0 keeps every event. People on a hold keep theirs, deleted ones included."},
	{key: BoardRetentionDays.Key, kind: KindInt, def: BoardRetentionDays.Default, min: 0, max: 3650, owner: OwnerRetention,
		label: "Remove boards that have been in the trash this many days",
		help:  "0 keeps them. Boards that aren't in the trash are never removed. People on a hold keep theirs, deleted ones included."},
	{key: ProjectsTriageRota.Key, kind: KindObject, scopes: []string{ScopeProject}, owner: OwnerTriage,
		label: "Triage rota", help: "Who is on triage duty in turns: the people, how many weeks a turn lasts, and the day the first turn starts."},
}

// specs are every policy, in the order an admin sees them.
var specs = []spec{
	{key: DocsExportMembers.Key, kind: KindBool, def: DocsExportMembers.Default,
		label: "Members can export docs", help: "Admins can always export."},
	{key: GuestLinkMaxDays.Key, kind: KindInt, def: GuestLinkMaxDays.Default, min: 0, max: 3650,
		label: "Longest a guest link lasts, in days", help: "0 sets no limit of its own. Personal rooms stay open until their owner closes them or you turn rooms off."},
	{key: EmbedAllowlist.Key, kind: KindList, def: EmbedAllowlist.Default,
		label: "Sites docs can embed", help: "With no list, docs can embed any site they could before."},
	{key: DocsHistoryDays.Key, kind: KindInt, def: DocsHistoryDays.Default, min: 30, max: 3650,
		label: "Keep doc history, in days",
		help:  "Versions older than this are removed at the next tidy, within six hours. Named and pinned versions are always kept."},
	{key: ProjectsEditWho.Key, kind: KindChoice, def: ProjectsEditWho.Default, choices: ProjectsEditWho.Choices, scopes: []string{ScopeProject},
		label: "Who can change tasks", help: "Members, members on the tasks assigned to them, or admins only. Each project can choose its own."},
	fieldSpec(ProjectsFieldsStatusWho, "Who can change a task's status", "status, completing and reopening"),
	fieldSpec(ProjectsFieldsDatesWho, "Who can change due and start dates", "due and start dates"),
	fieldSpec(ProjectsFieldsAssigneeWho, "Who can change the assignee", "assignee"),
	fieldSpec(ProjectsFieldsValuesWho, "Who can change custom field values", "custom field values"),
	fieldSpec(ProjectsFieldsPlanningWho, "Who can change planning", "priority, labels, estimate, cycle and milestone"),
	fieldSpec(ProjectsFieldsContentWho, "Who can change a task's name and description", "name, description and files"),
	{key: ProjectsTriage.Key, kind: KindBool, def: ProjectsTriage.Default, scopes: []string{ScopeProject},
		label: "Triage incoming work", help: "Tasks from forms and the API wait in triage until someone accepts them. Each project can choose its own."},
	{key: ProjectsTriagePriority.Key, kind: KindBool, def: ProjectsTriagePriority.Default, scopes: []string{ScopeProject},
		label: "A priority before accepting", help: "A task waiting in triage needs a priority before it is accepted. Each project can choose its own."},
	{key: ProjectsCreateWho.Key, kind: KindChoice, def: ProjectsCreateWho.Default, choices: ProjectsCreateWho.Choices,
		label: "Who can make projects", help: "A team's admins, or everyone in the team."},
	{key: ProjectsSLA.Key, kind: KindBool, def: ProjectsSLA.Default, scopes: []string{ScopeProject},
		label: "SLA timers", help: "Tasks matching a rule are due within its time, counted in the project's work week. Each project can choose its own."},
	{key: ChatBroadcastMembers.Key, kind: KindBool, def: ChatBroadcastMembers.Default, scopes: []string{ScopeChannel},
		label: "Members can notify a whole channel", help: "@channel, @here and @everyone. A channel's managers and admins always can. Each channel can choose its own."},
	{key: ChatBroadcastConfirmAt.Key, kind: KindInt, def: ChatBroadcastConfirmAt.Default, min: 0, max: 100000,
		label: "Ask before notifying this many people", help: "Notifying a channel this size or larger asks first. 0 never asks."},
	{key: ChatBroadcastAdminsOnlyAt.Key, kind: KindInt, def: ChatBroadcastAdminsOnlyAt.Default, min: 0, max: 100000,
		label: "Only admins notify channels larger than", help: "In a channel with more members than this, only its managers and admins can notify all of it. 0 sets no limit."},
	{key: ChatLinkPreviews.Key, kind: KindBool, def: ChatLinkPreviews.Default,
		label: "Link previews in messages", help: "A link to another site shows its title, a line about it and a picture, read by this server. Off, links stay links."},
	{key: ChatCustomEmojiAdminsOnly.Key, kind: KindBool, def: ChatCustomEmojiAdminsOnly.Default,
		label: "Only admins add custom emoji", help: "Off, any member can add an emoji of their own. Whoever added one, or an admin, can delete it."},
	{key: ChatLinesJoinsInLarge.Key, kind: KindBool, def: ChatLinesJoinsInLarge.Default,
		label: "Join and leave lines in large channels", help: "In public channels of more than 20 people. Private channels and smaller ones always show them."},
	{key: CalendarFreeBusy.Key, kind: KindBool, def: CalendarFreeBusy.Default, scopes: []string{ScopePerson},
		label: "Members see when others are busy", help: "Only when, never what. A calendar shared with someone shows what it's shared to show."},
	{key: CalendarFeedsAllowed.Key, kind: KindBool, def: CalendarFeedsAllowed.Default,
		label: "Members can show a calendar in another app", help: "A secret link per calendar for Google Calendar, Apple Calendar or Outlook. Off, every link stops working at once."},
}

// Info is one policy as an admin sees it.
type Info struct {
	Key   string `json:"key"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Help  string `json:"help"`
	// Value is what it is now; Default what it is when nobody set it.
	Value   any  `json:"value"`
	Default any  `json:"default"`
	IsSet   bool `json:"is_set"`
	Min     *int `json:"min,omitempty"`
	Max     *int `json:"max,omitempty"`
	// Choices are a choice's values.
	Choices []string `json:"choices,omitempty"`
}

// Changer is the admin making a change, for its record.
type Changer struct {
	UserID uuid.UUID
	Email  string
}

// Registry is the policies, their stored values and their changes.
type Registry struct {
	mu     sync.Mutex
	values map[string]string // stored values, by key
	readAt time.Time
}

// Admin is the registry, for the admin routes: Policies reads the same one.
var Admin = &Registry{}

// Seams for tests: where values are read and written, and where changes are
// recorded.
var (
	readValues = func(keys []string) (map[string]string, error) {
		if postgresInit.DBConn == nil || postgresInit.DBConn.SqlDB == nil {
			return map[string]string{}, nil
		}
		rows, err := configModels.GetMultipleConfigsByKeys(keys)
		if err != nil {
			return nil, err
		}
		out := map[string]string{}
		for _, r := range rows {
			if r != nil {
				out[r.Key] = r.Value
			}
		}
		return out, nil
	}
	writeValue = configModels.UpsertConfig
	recordIt   = auditBusiness.RecordForPrincipal
	now        = time.Now
)

func (r *Registry) Bool(ctx context.Context, p BoolPolicy) bool {
	raw, ok := r.stored(ctx, p.Key)
	if !ok {
		return p.Default
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return p.Default
	}
	return b
}

func (r *Registry) Int(ctx context.Context, p IntPolicy) int {
	raw, ok := r.stored(ctx, p.Key)
	return intOf(raw, ok, p)
}

// intOf is p's value from its stored text: its default when unset or unread.
func intOf(raw string, ok bool, p IntPolicy) int {
	if !ok {
		return p.Default
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return p.Default
	}
	return n
}

// Ints is several numeric policies at once, by key, through ONE read of the
// store (the cache's): for a loop over policies, such as the retention sweep
// over its kinds, so the loop itself reads nothing.
func (r *Registry) Ints(ctx context.Context, ps []IntPolicy) map[string]int {
	values := r.snapshot(ctx)
	out := make(map[string]int, len(ps))
	for _, p := range ps {
		raw, ok := values[p.Key]
		out[p.Key] = intOf(raw, ok, p)
	}
	return out
}

func (r *Registry) List(ctx context.Context, p ListPolicy) []string {
	raw, ok := r.stored(ctx, p.Key)
	if !ok {
		return append([]string(nil), p.Default...)
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return append([]string(nil), p.Default...)
	}
	return out
}

func (r *Registry) Choice(ctx context.Context, p ChoicePolicy) string {
	raw, ok := r.stored(ctx, p.Key)
	return choiceOf(raw, ok, p)
}

// choiceOf is p's answer for its stored value raw (ok: one is stored): raw
// when it is one of p's choices, else its default. Pure.
func choiceOf(raw string, ok bool, p ChoicePolicy) string {
	if !ok || !p.Allows(raw) {
		return p.Default
	}
	return raw
}

// Require refuses a member while p is off, asked at each request.
func (r *Registry) Require(p BoolPolicy) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if isAdmin(req) || r.Bool(req.Context(), p) {
				next.ServeHTTP(w, req)
				return
			}
			helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": TurnedOffWords})
		})
	}
}

// stored is a key's stored value, through the cache.
func (r *Registry) stored(ctx context.Context, key string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fill(ctx)
	v, ok := r.values[key]
	return v, ok
}

// snapshot is every stored value, through the cache, as one copy.
func (r *Registry) snapshot(ctx context.Context) map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fill(ctx)
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out
}

// fill reads every policy's stored value once the cache is empty or old.
// r.mu is held.
func (r *Registry) fill(ctx context.Context) {
	if r.values == nil || now().Sub(r.readAt) > cacheFor {
		// Every policy's key, the owned ones too: a key not asked for reads
		// as unset, so a saved retention rule would read as 0 forever.
		keys := make([]string, 0, len(specs)+len(ownedSpecs))
		for _, s := range specs {
			keys = append(keys, s.key)
		}
		for _, s := range ownedSpecs {
			keys = append(keys, s.key)
		}
		values, err := readValues(keys)
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/Policy: the policies couldn't be read, so their defaults apply: %+v", err)
			values = map[string]string{}
		}
		r.values, r.readAt = values, now()
	}
}

// forget drops the cache, so the next read is fresh.
func (r *Registry) forget() {
	r.mu.Lock()
	r.values = nil
	r.mu.Unlock()
}

// ListAll is every policy, its value and its default.
func (r *Registry) ListAll(ctx context.Context) []Info {
	out := make([]Info, 0, len(specs))
	for _, s := range specs {
		out = append(out, r.info(ctx, s))
	}
	return out
}

func (r *Registry) info(ctx context.Context, s spec) Info {
	in := Info{Key: s.key, Kind: s.kind, Label: s.label, Help: s.help, Default: s.def}
	_, in.IsSet = r.stored(ctx, s.key)
	switch s.kind {
	case KindBool:
		in.Value = r.Bool(ctx, BoolPolicy{Key: s.key, Default: s.def.(bool)})
	case KindInt:
		in.Value = r.Int(ctx, IntPolicy{Key: s.key, Default: s.def.(int)})
		lo, hi := s.min, s.max
		in.Min, in.Max = &lo, &hi
	case KindList:
		def, _ := s.def.([]string)
		in.Value = r.List(ctx, ListPolicy{Key: s.key, Default: def})
	case KindChoice:
		in.Value = r.Choice(ctx, s.choice())
		in.Choices = append([]string(nil), s.choices...)
	}
	return in
}

// choice is a choice spec as the policy it declares. Pure.
func (s spec) choice() ChoicePolicy {
	def, _ := s.def.(string)
	return ChoicePolicy{Key: s.key, Default: def, Choices: s.choices}
}

// Set changes a policy to value (JSON: true, 30, ["youtube.com"], or null for
// a list with no list) and records the change; a change the audit log can't
// record is undone and refused.
func (r *Registry) Set(ctx context.Context, key string, value json.RawMessage, by Changer) (Info, error) {
	var s *spec
	for i := range specs {
		if specs[i].key == key {
			s = &specs[i]
		}
	}
	if s == nil {
		return Info{}, ErrUnknownPolicy
	}
	return r.apply(ctx, s, value, by, "", nil)
}

// OwnedInfo is an owned policy as its panel shows it: value, default, bounds.
func (r *Registry) OwnedInfo(ctx context.Context, owner, key string) (Info, error) {
	s, err := ownedSpec(owner, key)
	if err != nil {
		return Info{}, err
	}
	return r.info(ctx, *s), nil
}

// SetOwned changes an owned policy for its panel. note ends the record's
// summary ("12 events would be removed at the next sweep") and extra joins its
// details, so the log says what the admin saw when they saved it.
func (r *Registry) SetOwned(ctx context.Context, owner, key string, value json.RawMessage, by Changer, note string, extra map[string]interface{}) (Info, error) {
	s, err := ownedSpec(owner, key)
	if err != nil {
		return Info{}, err
	}
	return r.apply(ctx, s, value, by, note, extra)
}

// ownedSpec is key's owned spec, if owner is its panel.
func ownedSpec(owner, key string) (*spec, error) {
	for i := range ownedSpecs {
		if ownedSpecs[i].key != key {
			continue
		}
		if ownedSpecs[i].owner != owner {
			return nil, ErrNotOwner
		}
		return &ownedSpecs[i], nil
	}
	return nil, ErrUnknownPolicy
}

// apply checks value against s, stores it and records the change; a change
// the audit log can't record is undone and refused.
func (r *Registry) apply(ctx context.Context, s *spec, value json.RawMessage, by Changer, note string, extra map[string]interface{}) (Info, error) {
	key := s.key
	stored, shown, err := canonical(*s, value)
	if err != nil {
		return Info{}, err
	}
	before := r.info(ctx, *s)
	prev, wasSet := r.stored(ctx, key)
	if err := writeValue(key, stored); err != nil {
		return Info{}, err
	}
	r.forget()
	summary := fmt.Sprintf("Changed “%s” from %s to %s", s.label, describe(before.Value), shown)
	if note != "" {
		summary += "; " + note
	}
	meta := map[string]interface{}{"policy": key, "from": before.Value, "to": storedJSON(*s, stored)}
	for k, v := range extra {
		if _, taken := meta[k]; !taken {
			meta[k] = v
		}
	}
	if err := recordIt(ctx, &by.UserID, by.Email, auditBusiness.ActorHuman, "policy.changed", auditBusiness.CategorySettings, summary, meta); err != nil {
		helpers.LogErrorWithContext(ctx, "business/Policy: the change to %s couldn't be recorded, so it's undone: %+v", key, err)
		undo := defaultRaw(*s)
		if wasSet {
			undo = prev
		}
		if werr := writeValue(key, undo); werr != nil {
			helpers.LogErrorWithContext(ctx, "business/Policy: undoing the change to %s failed too: %+v", key, werr)
		}
		r.forget()
		return Info{}, ErrNotRecorded
	}
	return r.info(ctx, *s), nil
}

// storedJSON is a stored value as JSON, for a change's record: a choice is
// stored bare, every other kind as JSON already. Pure.
func storedJSON(s spec, stored string) json.RawMessage {
	if s.kind == KindChoice {
		return json.RawMessage(strconv.Quote(stored))
	}
	return json.RawMessage(stored)
}

// hostPattern is a host a list of sites may name: "youtube.com", or a
// wildcard for its subdomains, "*.figma.com".
var hostPattern = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// maxListItems bounds a list policy.
const maxListItems = 200

// canonical checks value against the policy and answers it as stored and as
// the record shows it. Pure.
func canonical(s spec, value json.RawMessage) (stored, shown string, err error) {
	bad := func(why string) (string, string, error) { return "", "", fmt.Errorf("%w: %s", ErrBadValue, why) }
	switch s.kind {
	case KindBool:
		var b bool
		if json.Unmarshal(value, &b) != nil {
			return bad("it's on or off: true or false")
		}
		return strconv.FormatBool(b), describe(b), nil
	case KindInt:
		var n int
		if json.Unmarshal(value, &n) != nil {
			return bad("it's a whole number")
		}
		if n < s.min || n > s.max {
			return bad(fmt.Sprintf("it's from %d to %d", s.min, s.max))
		}
		return strconv.Itoa(n), describe(n), nil
	case KindList:
		if strings.TrimSpace(string(value)) == "null" {
			return "null", "no list", nil
		}
		var items []string
		if json.Unmarshal(value, &items) != nil {
			return bad("it's a list of sites, like [\"youtube.com\"]")
		}
		if len(items) > maxListItems {
			return bad(fmt.Sprintf("it lists at most %d sites", maxListItems))
		}
		out := []string{}
		seen := map[string]bool{}
		for _, it := range items {
			host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(it)), ".")
			if !hostPattern.MatchString(host) || len(host) > 253 {
				return bad(fmt.Sprintf("%q isn't a site's name, like youtube.com or *.figma.com", it))
			}
			if !seen[host] {
				seen[host] = true
				out = append(out, host)
			}
		}
		raw, _ := json.Marshal(out)
		return string(raw), describe(out), nil
	case KindObject:
		if len(value) > MaxObjectBytes {
			return bad(fmt.Sprintf("it's at most %d bytes", MaxObjectBytes))
		}
		var fields map[string]json.RawMessage
		var buf bytes.Buffer
		if json.Unmarshal(value, &fields) != nil || fields == nil || json.Compact(&buf, value) != nil {
			return bad("it's one object, like {\"weeks\": 1}")
		}
		return buf.String(), buf.String(), nil
	case KindChoice:
		var v string
		if json.Unmarshal(value, &v) != nil || !s.choice().Allows(v) {
			return bad("it's one of " + strings.Join(s.choices, ", "))
		}
		return v, describe(v), nil
	}
	return bad("unknown kind")
}

// defaultRaw is a policy's default as stored.
func defaultRaw(s spec) string {
	switch v := s.def.(type) {
	case bool:
		return strconv.FormatBool(v)
	case int:
		return strconv.Itoa(v)
	case []string:
		if v == nil {
			return "null"
		}
		raw, _ := json.Marshal(v)
		return string(raw)
	case string:
		return v
	}
	return "null"
}

// describe is a value as a change's record reads it. Pure.
func describe(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "on"
		}
		return "off"
	case int:
		return strconv.Itoa(x)
	case []string:
		if x == nil {
			return "no list"
		}
		if len(x) == 0 {
			return "an empty list"
		}
		return strings.Join(x, ", ")
	}
	return fmt.Sprint(v)
}

// fieldSpec is the admin's listing of a field rule (asana-14): a choice each
// project can set, which only narrows "Who can change tasks".
func fieldSpec(p ChoicePolicy, label, what string) spec {
	return spec{key: p.Key, kind: KindChoice, def: p.Default, choices: p.Choices, scopes: []string{ScopeProject},
		label: label, help: "Whoever can change tasks, or fewer, for the task's " + what + ". Each project can choose its own."}
}
