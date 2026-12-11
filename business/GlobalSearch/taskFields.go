package business

// The task fields the one search filters on (design/QUERY_STACK_CONTRACT.md
// §3, rows asana-13, jira-13 and linear-31): projects' own names in the one
// registry, registered here beside the task source's index fields
// (sources.go) that compile them. The task index holds a task's status by
// its category (task_status: backlog, todo, inProgress, inReview, done,
// canceled; a custom status keeps its category there), its priority by
// name, and its assignee and project by id.
//
// A field the index doesn't hold yet (due, labels, estimate, a project's
// custom fields) isn't registered, so in a search it stays the words typed,
// never a filter that would quietly be left out.
//
// Who may see what is the sources' reach, as for every other condition: a
// filter only narrows what the asker already reaches, and project: and
// assignee: resolve names as the asker (searchQuery.ResolveProject,
// ResolvePerson).

import (
	"strings"

	querySpec "github.com/akashc777/OneCamp/business/QuerySpec"
	searchQuery "github.com/akashc777/OneCamp/business/SearchQuery"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// statusChoices are the categories a status: names, with the words people
// use for them (Jira's and Linear's among them).
var statusChoices = []searchQuery.Choice{
	{Value: dgraphStruct.TASK_STATUS_BACKLOG, Label: "Backlog"},
	{Value: dgraphStruct.TASK_STATUS_TODO, Synonyms: []string{"to_do", "to do", "unstarted", "not_started"}, Label: "To do"},
	{Value: dgraphStruct.TASK_STATUS_INPROGRESS, Synonyms: []string{"in_progress", "in progress", "started", "doing"}, Label: "In progress"},
	{Value: dgraphStruct.TASK_STATUS_INREVIEW, Synonyms: []string{"in_review", "in review", "review"}, Label: "In review"},
	{Value: dgraphStruct.TASK_STATUS_DONE, Synonyms: []string{"closed", "complete", "completed", "finished"}, Label: "Done"},
	{Value: dgraphStruct.TASK_STATUS_CANCELED, Synonyms: []string{"cancelled"}, Label: "Cancelled"},
}

// priorityOrder is the priorities from the lowest up: an ordered field's
// places, so priority > medium is high or urgent.
var priorityOrder = []string{dgraphStruct.TASK_PRIORITY_LOW, dgraphStruct.TASK_PRIORITY_MEDIUM,
	dgraphStruct.TASK_PRIORITY_HIGH, dgraphStruct.TASK_PRIORITY_URGENT}

// The is: values a task may be. Each is a query on the task index alone:
// no other kind is open, done or unassigned, so is:open finds only tasks,
// and -is:open keeps every other kind (compile.go's flags).
const (
	flagOpen       = "open"
	flagDone       = "done"
	flagUnassigned = "unassigned"
)

// flagQueries are what each has: or is: value means for the entries of a
// kind, by field and value; a kind with none for it has no entry it's true
// of.
var flagQueries = map[string]map[string]map[string]map[string]any{
	"is": {
		flagOpen: {KindTask: {"bool": map[string]any{"must_not": []map[string]any{
			terms("task_status", []string{dgraphStruct.TASK_STATUS_DONE, dgraphStruct.TASK_STATUS_CANCELED})}}}},
		flagDone: {KindTask: terms("task_status", []string{dgraphStruct.TASK_STATUS_DONE})},
		flagUnassigned: {KindTask: {"bool": map[string]any{"must_not": []map[string]any{
			{"exists": map[string]any{"field": "task_assignee_user_id"}}}}}},
	},
}

func init() { registerTaskFields(searchQuery.Fields) }

// fieldRegistry is where registerTaskFields registers: the one registry, or
// a test's.
type fieldRegistry interface {
	Register(searchQuery.Field)
	AddChoices(field string, choices ...searchQuery.Choice)
}

// registerTaskFields registers projects' fields and is: values into r.
func registerTaskFields(r fieldRegistry) {
	choices := make([]searchQuery.Choice, len(priorityOrder))
	for i, p := range priorityOrder {
		choices[i] = searchQuery.Choice{Value: p, Label: strings.ToUpper(p[:1]) + p[1:]}
	}
	r.Register(searchQuery.Field{Name: fieldStatus, Family: searchQuery.FamilyOption, Choices: statusChoices,
		Help: "A task's status: backlog, todo, in_progress, in_review, done, canceled"})
	r.Register(searchQuery.Field{Name: fieldPriority, Family: searchQuery.FamilyOption, Ordered: true, Choices: choices,
		Help: "A task's priority: low, medium, high, urgent (priority >= high)"})
	r.Register(searchQuery.Field{Name: fieldAssignee, Aliases: []string{"assigned", "owner"}, Family: searchQuery.FamilyPeople,
		Resolve: searchQuery.ResolvePerson, Label: searchQuery.LabelPerson, Help: "Who a task is assigned to (@sam, me)"})
	r.Register(searchQuery.Field{Name: fieldProject, Family: searchQuery.FamilyOption,
		Resolve: searchQuery.ResolveProject, Label: searchQuery.LabelProject, Help: "A task's project, by name"})
	r.AddChoices("is",
		searchQuery.Choice{Value: flagOpen, Synonyms: []string{"not_done", "incomplete"}, Label: "Open tasks"},
		searchQuery.Choice{Value: flagDone, Synonyms: []string{"completed", "closed"}, Label: "Done tasks"},
		searchQuery.Choice{Value: flagUnassigned, Label: "Tasks nobody is assigned"},
	)
}

// orderedFrom are the values an ordered compare on priority means: the
// places above (gt, gte) or below (lt, lte) the one named; false for any
// other operator or a value not in the list.
func orderedFrom(op, value string) ([]string, bool) {
	at := -1
	for i, p := range priorityOrder {
		if p == value {
			at = i
		}
	}
	if at < 0 {
		return nil, false
	}
	switch op {
	case querySpec.OperatorGt:
		return priorityOrder[at+1:], true
	case querySpec.OperatorGte:
		return priorityOrder[at:], true
	case querySpec.OperatorLt:
		return priorityOrder[:at], true
	case querySpec.OperatorLte:
		return priorityOrder[:at+1], true
	}
	return nil, false
}
