package business

import (
	"context"
	"errors"
	"testing"

	conversationBusiness "github.com/akashc777/OneCamp/business/Conversation"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
)

// wrote answers what a pipeline under test writes.
type wrote struct{ err error }

func (w wrote) Write(context.Context, *userModels.UserInfo, Write) (Written, error) {
	return Written{ID: "m1"}, w.err
}

// Every DM a person sends, by either write (today's or the durable one),
// asks once whether the other person is away (B37B); a failed send, an edit
// and a channel or group send never do.
func TestADirectMessageSentAsksWhetherTheOtherPersonIsAway(t *testing.T) {
	was := answerForAway
	t.Cleanup(func() { answerForAway = was })
	var asked []conversationBusiness.Ref
	answerForAway = func(_ context.Context, _ *userModels.UserInfo, ref conversationBusiness.Ref) {
		asked = append(asked, ref)
	}
	who := &userModels.UserInfo{}
	dm := conversationBusiness.Ref{Kind: conversationBusiness.KindDM, ID: "a b"}
	if _, err := (durable{today: wrote{}}).Write(context.Background(), who, Write{Op: OpSend, To: dm}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != dm {
		t.Fatalf("a DM sent asked %v", asked)
	}
	asked = nil
	_, _ = (durable{today: wrote{err: errors.New("refused")}}).Write(context.Background(), who, Write{Op: OpSend, To: dm})
	_, _ = (durable{today: wrote{}}).Write(context.Background(), who, Write{Op: OpEdit, To: dm, Message: "m1"})
	for _, k := range []string{conversationBusiness.KindChannel, conversationBusiness.KindGroup} {
		_, _ = (durable{today: wrote{}}).Write(context.Background(), who, Write{Op: OpSend, To: conversationBusiness.Ref{Kind: k, ID: "c"}})
	}
	if len(asked) != 0 {
		t.Errorf("a failed send, an edit, a channel or a group asked %v", asked)
	}
}
