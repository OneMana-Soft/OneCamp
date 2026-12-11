package models

import (
	"strings"
	"testing"
)

// The read rule's filter keeps each of MayRead's three arms, joined by OR:
// the assignee reads it, a member or admin of its project reads it
// (readerProjects), and a task in no project is its creator's. Losing or
// narrowing any one of them would list too much or too little.
func TestReaderMayReadKeepsEachArmOfTheRule(t *testing.T) {
	got := ReaderMayRead("$me")
	arms := []string{
		"uid_in(task_assignee, $me)",
		"uid_in(task_project, uid(readerProjects))",
		"(NOT has(task_project) AND uid_in(task_created_by, $me))",
	}
	if want := "(" + strings.Join(arms, " OR ") + ")"; got != want {
		t.Errorf("ReaderMayRead:\n got %s\nwant %s", got, want)
	}
}
