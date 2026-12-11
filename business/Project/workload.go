package business

// The workload: who has how much to do each week, across every project the
// person is in. A task counts for whoever it's assigned to in each week it
// runs, from its start to its due date; their capacity is how many tasks a
// week they take on. Asana keeps this view for its Advanced plan, monday for
// Pro, and ClickUp for its paid plans.

import (
	"context"
	"errors"
	"sort"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	domain "github.com/akashc777/OneCamp/domain/Project"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// DefaultWeeklyCapacity is how many tasks a week someone takes on when nobody
// has said: one a working day.
const DefaultWeeklyCapacity = 5

// MaxWeeklyCapacity is the most anyone can set.
const MaxWeeklyCapacity = 100

// DefaultWeeklyHours is how many hours a week someone works when nobody has
// said, for the workload counted in hours; MaxWeeklyHours is the most.
const (
	DefaultWeeklyHours = 40
	MaxWeeklyHours     = 168
)

// maxWorkloadTasks bounds the tasks one workload sends; the latest due stay.
const maxWorkloadTasks = 5000

var (
	ErrCapacityRange    = errors.New("capacity must be from 1 to 100 tasks, or 1 to 168 hours, a week")
	ErrCapacityNotYours = errors.New("only they or a workspace admin can change it")
	ErrPersonNotFound   = errors.New("person not found")
)

// WorkloadPerson is a row of the workload: someone in one of the person's
// projects, or with a task in one, and how many tasks a week they take on.
// project_uuids are the projects they're in (a member or an admin): the view
// keeps to the projects shown with them, and hands a task only to someone in
// its project, which the assignee change itself doesn't check.
type WorkloadPerson struct {
	UUID        string   `json:"user_uuid"`
	Name        string   `json:"user_name"`
	FullName    string   `json:"user_full_name,omitempty"`
	ProfileKey  *string  `json:"user_profile_object_key,omitempty"`
	Title       string   `json:"user_job_title,omitempty"`
	Capacity    int      `json:"capacity"`
	CapacitySet bool     `json:"capacity_set"`
	Hours       int      `json:"hours"`
	HoursSet    bool     `json:"hours_set"`
	CanEdit     bool     `json:"can_edit_capacity"`
	Projects    []string `json:"project_uuids"`

	inProject map[string]bool
}

// UndatedCount is how many open tasks of a project someone has with no dates,
// which no week can show; user_uuid is left out for nobody's.
type UndatedCount struct {
	ProjectUUID string `json:"project_uuid"`
	UserUUID    string `json:"user_uuid,omitempty"`
	Count       int    `json:"count"`
}

// WorkloadTask is an open task with dates, as the workload places it. Dates
// not set are left out. can_edit says whether the reader may move it or give
// it to someone else (its project's admins, as for every task edit).
type WorkloadTask struct {
	UUID         string     `json:"task_uuid"`
	Name         string     `json:"task_name"`
	Status       string     `json:"task_status"`
	CustomStatus *string    `json:"task_custom_status,omitempty"`
	CustomName   *string    `json:"task_custom_status_name,omitempty"`
	Start        *time.Time `json:"task_start_date,omitempty"`
	Due          *time.Time `json:"task_due_date,omitempty"`
	AssigneeUUID string     `json:"assignee_uuid,omitempty"`
	ProjectUUID  string     `json:"project_uuid"`
	ProjectName  string     `json:"project_name"`
	ParentName   string     `json:"parent_name,omitempty"`
	CanEdit      bool       `json:"can_edit"`
	// EstimateMinutes is how long it should take; 0 for no estimate.
	EstimateMinutes int `json:"task_estimate_minutes,omitempty"`
}

// AwaySpan is time off someone marked on their calendar: the workload takes
// its working days out of their capacity. Only the dates are sent.
type AwaySpan struct {
	UserUUID string    `json:"user_uuid"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
}

// Workload is what the workload view draws. A task whose assignee's account
// was deleted counts as unassigned: someone has to take it on.
type Workload struct {
	People          []*WorkloadPerson `json:"people"`
	Tasks           []WorkloadTask    `json:"tasks"`
	Undated         []UndatedCount    `json:"undated"`
	Away            []AwaySpan        `json:"away"`
	DefaultCapacity int               `json:"default_capacity"`
	DefaultHours    int               `json:"default_hours"`
	Truncated       bool              `json:"truncated"`
}

func datedOrNil(t *time.Time) *time.Time {
	if t == nil || t.Year() <= 1970 {
		return nil
	}
	return t
}

// GetWorkload reads the workload of every project the reader is in, for the
// tasks that start before until. A bot isn't a row, and a task an agent has
// is the agent's to run, so it isn't counted.
func GetWorkload(ctx context.Context, readerUID, readerUUID string, readerIsAdmin bool, from, until time.Time) (*Workload, error) {
	read, err := domain.GetDgraphWorkload(ctx, readerUID, from, until)
	if err != nil {
		return nil, err
	}
	projects := read.Projects
	people := map[string]*WorkloadPerson{}
	w := &Workload{People: []*WorkloadPerson{}, Tasks: []WorkloadTask{}, Undated: []UndatedCount{}, Away: []AwaySpan{}, DefaultCapacity: DefaultWeeklyCapacity, DefaultHours: DefaultWeeklyHours}
	add := func(u *dgraphStruct.DgraphUser, project string, member bool) *WorkloadPerson {
		if u == nil || u.Uuid == "" || u.IsBot || datedOrNil(u.DeletedAt) != nil {
			return nil
		}
		p, ok := people[u.Uuid]
		if !ok {
			p = &WorkloadPerson{UUID: u.Uuid, Name: u.UserName, FullName: u.UserFullName, ProfileKey: u.ProfileKey, Title: u.Title,
				Capacity: DefaultWeeklyCapacity, Hours: DefaultWeeklyHours, CanEdit: readerIsAdmin || u.Uuid == readerUUID, Projects: []string{}, inProject: map[string]bool{}}
			if u.WeeklyCapacity != nil && *u.WeeklyCapacity > 0 {
				p.Capacity, p.CapacitySet = *u.WeeklyCapacity, true
			}
			if u.WeeklyHours != nil && *u.WeeklyHours > 0 {
				p.Hours, p.HoursSet = *u.WeeklyHours, true
			}
			people[u.Uuid] = p
			w.People = append(w.People, p)
		}
		if member && !p.inProject[project] {
			p.inProject[project] = true
			p.Projects = append(p.Projects, project)
		}
		return p
	}
	for _, pr := range projects {
		for _, u := range pr.Members {
			add(u, pr.UUID, true)
		}
		for _, u := range pr.Admins {
			add(u, pr.UUID, true)
		}
		if pr.Truncated {
			w.Truncated = true
		}
		for _, t := range pr.Dated {
			if t.Assignee != nil && t.Assignee.IsBot {
				continue
			}
			task := WorkloadTask{EstimateMinutes: estimateOf(t), UUID: t.Uuid, Name: t.Name, Status: t.Status, CustomStatus: t.CustomStatus, CustomName: t.CustomStatusName,
				Start: datedOrNil(t.StartDate), Due: datedOrNil(t.DueDate), ProjectUUID: pr.UUID, ProjectName: pr.Name, CanEdit: pr.IsAdmin > 0}
			if p := add(t.Assignee, pr.UUID, false); p != nil {
				task.AssigneeUUID = p.UUID
			}
			if t.ParentTask != nil {
				task.ParentName = t.ParentTask.Name
			}
			w.Tasks = append(w.Tasks, task)
		}
	}
	// Who has the tasks without dates, by project, once everyone is known.
	for _, pr := range projects {
		counts := map[string]int{}
		var order []string
		for _, t := range pr.Undated {
			// As for dated tasks: an agent's isn't counted, a deleted account's
			// is nobody's, and someone who left the project keeps a row.
			if t.Assignee != nil && t.Assignee.IsBot {
				continue
			}
			who := ""
			if p := add(t.Assignee, pr.UUID, false); p != nil {
				who = p.UUID
			}
			if counts[who] == 0 {
				order = append(order, who)
			}
			counts[who]++
		}
		for _, who := range order {
			w.Undated = append(w.Undated, UndatedCount{ProjectUUID: pr.UUID, UserUUID: who, Count: counts[who]})
		}
	}
	// Time off of the people shown whose busy times the reader may see.
	shown := make([]string, 0, len(people))
	for id := range people {
		shown = append(shown, id)
	}
	away, err := awayShown(ctx, readerUUID, false, shown, from, until, helpers.CalendarReadsFromStore(), read.Away)
	if err != nil {
		return nil, err
	}
	w.Away = append(w.Away, away...)
	sort.SliceStable(w.Tasks, func(i, j int) bool { return lastOf(w.Tasks[i]).After(lastOf(w.Tasks[j])) })
	if len(w.Tasks) > maxWorkloadTasks {
		w.Tasks, w.Truncated = w.Tasks[:maxWorkloadTasks], true
	}
	sort.SliceStable(w.People, func(i, j int) bool { return w.People[i].Name < w.People[j].Name })
	return w, nil
}

// estimateOf is a task's estimate in minutes, 0 for none.
func estimateOf(t *dgraphStruct.DgraphTask) int {
	if t.EstimateMinutes == nil || *t.EstimateMinutes < 0 {
		return 0
	}
	return *t.EstimateMinutes
}

// lastOf is the day a task is done by: its due date, else its start.
func lastOf(t WorkloadTask) time.Time {
	if t.Due != nil {
		return *t.Due
	}
	if t.Start != nil {
		return *t.Start
	}
	return time.Time{}
}

// Capacity is what a person takes on in a week: Tasks, Hours, or both; nil
// leaves one as it is, 0 puts back its default.
type Capacity struct {
	Tasks *int
	Hours *int
}

// SetCapacity sets someone's weekly capacity. Anyone can set their own, and a
// workspace admin anyone's.
func SetCapacity(ctx context.Context, readerUUID string, readerIsAdmin bool, userUUID string, c Capacity) error {
	if userUUID != readerUUID && !readerIsAdmin {
		return ErrCapacityNotYours
	}
	if (c.Tasks == nil && c.Hours == nil) || (c.Tasks != nil && (*c.Tasks < 0 || *c.Tasks > MaxWeeklyCapacity)) || (c.Hours != nil && (*c.Hours < 0 || *c.Hours > MaxWeeklyHours)) {
		return ErrCapacityRange
	}
	for _, set := range []struct {
		value     *int
		predicate string
	}{{c.Tasks, domain.CapacityTasks}, {c.Hours, domain.CapacityHours}} {
		if set.value == nil {
			continue
		}
		found, err := domain.SetDgraphCapacity(ctx, userUUID, set.predicate, *set.value)
		if err != nil {
			return err
		}
		if !found {
			return ErrPersonNotFound
		}
	}
	return nil
}

// The calendar's one rule for whose busy times an asker sees (member: the
// caller holds the asker as a member now, so that isn't read again), and its
// time off; tests swap them.
var (
	peopleSeenBy = func(ctx context.Context, asker string, people []string, member bool) (seen, private []string, err error) {
		if member {
			return calendarBusiness.PeopleSeenByMember(ctx, asker, people)
		}
		return calendarBusiness.PeopleSeenBy(ctx, asker, people)
	}
	awaySpans = calendarBusiness.AwaySpans
)

// awayShown is the time off, between from and until, of each of people whose
// busy times readerUUID may see, by the calendar's one rule (PeopleSeenBy:
// their own always; anyone else's while the workspace shows members' busy
// times and that person hasn't kept theirs to themselves). Someone hidden
// from the reader adds no time off, so their capacity reads as whole, and
// when whose shows can't be decided nobody's is read. From the calendar's
// one store when its events are there (fromStore), else from graph, the
// graph's away events. member is whether the caller holds the reader as a
// member now (PeopleSeenByMember).
func awayShown(ctx context.Context, readerUUID string, member bool, people []string, from, until time.Time, fromStore bool, graph []*dgraphStruct.DgraphEvent) ([]AwaySpan, error) {
	seen, _, err := peopleSeenBy(ctx, readerUUID, people, member)
	if err != nil {
		return nil, err
	}
	shown := make(map[string]bool, len(seen))
	for _, id := range seen {
		shown[id] = true
	}
	out := []AwaySpan{}
	if fromStore {
		away, err := awaySpans(ctx, seen, from, until)
		if err != nil {
			return nil, err
		}
		for _, a := range away {
			if shown[a.Person] {
				out = append(out, AwaySpan{UserUUID: a.Person, Start: a.Start, End: a.End})
			}
		}
		return out, nil
	}
	for _, e := range graph {
		if e.CreatedBy == nil || !shown[e.CreatedBy.Uuid] || e.StartTime == nil || e.EndTime == nil || !e.EndTime.After(*e.StartTime) {
			continue
		}
		out = append(out, AwaySpan{UserUUID: e.CreatedBy.Uuid, Start: *e.StartTime, End: *e.EndTime})
	}
	return out, nil
}
