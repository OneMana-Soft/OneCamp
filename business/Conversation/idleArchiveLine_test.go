package business

import (
	"strings"
	"testing"

	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// A channel the server archived for being quiet says why and who can bring it
// back, naming nobody; the same data from a person is their archive as ever.
func TestAnIdleArchiveSaysWhyNamingNobody(t *testing.T) {
	people := map[string]*dgraphStruct.DgraphUser{"u-bot": {Uuid: "u-bot", UserName: "onecamp-ai", IsBot: true}, "u-maya": {Uuid: "u-maya", UserName: "Maya"}}
	idle := map[string]string{resourceEventBusiness.IdleDaysKey: "90"}
	ev := func(actor resourceEventBusiness.Actor) resourceEventBusiness.Event {
		return resourceEventBusiness.Event{Kind: resourceEventBusiness.ChannelArchived, ResourceKind: KindChannel, ResourceUUID: "c1", Actor: actor, Data: idle}
	}
	l, text, show := channelLine(ev(resourceEventBusiness.Actor{UserUUID: "u-bot", System: true}), people, channelFacts{Members: 8}, false)
	if !show || l.Kind != LineChannelArchived || text != "Archived automatically: no messages for 90 days. Its admins or a workspace admin can restore it." {
		t.Errorf("the server's archive: %v %q %v", l, text, show)
	}
	if strings.Contains(text, "onecamp") {
		t.Errorf("the line names the bot: %q", text)
	}
	if _, text, _ := channelLine(ev(resourceEventBusiness.Actor{UserUUID: "u-maya"}), people, channelFacts{Members: 8}, false); text != "Maya archived the channel." {
		t.Errorf("a person's archive with the same data: %q", text)
	}
}
