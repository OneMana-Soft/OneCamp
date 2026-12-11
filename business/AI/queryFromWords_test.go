package business

import (
	"context"
	"errors"
	"strings"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	searchQuery "github.com/akashc777/OneCamp/business/SearchQuery"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// "Filter with AI" (jira-13, linear-31): the model's text is used only when
// it builds as the asker in list mode; otherwise it is asked once more with
// what couldn't be read, and then the words come back as they were.

var filterAsker = searchQuery.Asker{Subject: accessBusiness.Subject{UserUUID: "11111111-1111-1111-1111-111111111111"}}

// fakeFilterModel answers each ask in turn, and keeps what it was asked.
func fakeFilterModel(t *testing.T, answers ...string) *[]string {
	t.Helper()
	asked := &[]string{}
	was := askFilterModel
	t.Cleanup(func() { askFilterModel = was })
	askFilterModel = func(_ context.Context, userUUID, system, user string) (string, error) {
		if userUUID != filterAsker.Subject.UserUUID {
			t.Fatalf("the model was asked as %q, not the asker", userUUID)
		}
		if len(*asked) == 0 && !strings.Contains(system, "- type") {
			t.Fatalf("the prompt doesn't list the registry's fields:\n%s", system)
		}
		*asked = append(*asked, user)
		if len(*asked) > len(answers) {
			t.Fatalf("asked %d times, the model has %d answers", len(*asked), len(answers))
		}
		return answers[len(*asked)-1], nil
	}
	return asked
}

func TestFilterWordsBecomeTextThatBuildsAsTheAsker(t *testing.T) {
	asked := fakeFilterModel(t, `{"text": "type:task launch"}`)
	text, used, err := QueryFromWords(context.Background(), filterAsker, "  tasks about the launch ")
	if err != nil || !used || text != "type:task launch" {
		t.Fatalf("got %q used=%v err=%v, want the model's text", text, used, err)
	}
	if len(*asked) != 1 || (*asked)[0] != "Words: tasks about the launch" {
		t.Fatalf("asked %q", *asked)
	}
}

func TestFilterTextThatCantRunIsAskedOnceMoreThenTheWordsComeBack(t *testing.T) {
	asked := fakeFilterModel(t, `{"text": "colour:red"}`, `{"text": "colour:red"}`)
	text, used, err := QueryFromWords(context.Background(), filterAsker, "red things")
	if err != nil || used || text != "red things" {
		t.Fatalf("got %q used=%v err=%v, want the words back", text, used, err)
	}
	if len(*asked) != 2 || !strings.Contains((*asked)[1], "Your last answer was: colour:red") || !strings.Contains((*asked)[1], "It can't run: ") {
		t.Fatalf("the second ask doesn't say what couldn't run: %q", *asked)
	}
}

func TestFilterRetryCanMend(t *testing.T) {
	fakeFilterModel(t, `{"text": "colour:red"}`, `{"text": "type:task red"}`)
	text, used, err := QueryFromWords(context.Background(), filterAsker, "red tasks")
	if err != nil || !used || text != "type:task red" {
		t.Fatalf("got %q used=%v err=%v, want the mended text", text, used, err)
	}
}

func TestFilterAnswerThatIsntJSONIsTheWords(t *testing.T) {
	fakeFilterModel(t, "SELECT * FROM tasks", `{"query": "x"}`)
	text, used, err := QueryFromWords(context.Background(), filterAsker, "open tasks")
	if err != nil || used || text != "open tasks" {
		t.Fatalf("got %q used=%v err=%v, want the words back", text, used, err)
	}
}

func TestFilterWordsNeedWordsAndAnAI(t *testing.T) {
	fakeFilterModel(t)
	if _, _, err := QueryFromWords(context.Background(), filterAsker, "   "); !errors.Is(err, ErrNoFilterWords) {
		t.Fatalf("no words: err=%v", err)
	}
	was := askFilterModel
	t.Cleanup(func() { askFilterModel = was })
	askFilterModel = func(context.Context, string, string, string) (string, error) { return "", ai.ErrRateLimited }
	if _, _, err := QueryFromWords(context.Background(), filterAsker, "my tasks"); !errors.Is(err, ai.ErrRateLimited) {
		t.Fatalf("a rate-limited AI: err=%v", err)
	}
}

func TestFilterPromptListsFieldsAndValuesOnly(t *testing.T) {
	p := filterSystemPrompt([]searchQuery.Field{
		{Name: "status", Family: searchQuery.FamilyOption, Help: "A task's status", Choices: []searchQuery.Choice{{Value: "todo"}, {Value: "done", Synonyms: []string{"closed"}}}},
		{Name: "from", Aliases: []string{"by"}, Family: searchQuery.FamilyPeople, Help: "Written by"},
	})
	for _, want := range []string{"- status: A task's status. Values: todo, done", `- from (also by): Written by. Values: @me, @handle or "Full Name"`, `{"text": "<the query>"}`, "never invent a name"} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, p)
		}
	}
}
