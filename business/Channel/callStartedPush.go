package business

// The call dot when a channel's call begins, for the screens that still read
// MqttChannelCall: sent when the first person really joins the call
// (call.started, from business/CallState), never when a token is minted
// (CL2). Its start rings nobody: whom a channel's call rings, its door names
// (V-1436).

import (
	"context"

	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"

	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
)

func init() {
	resourceEventBusiness.Sinks.Register(resourceEventBusiness.Sink{
		Name:  "channel.call.started",
		Wants: channelCallStarted,
		Run:   announceChannelCall,
	})
}

// channelCallStarted is a channel's call beginning. Pure.
func channelCallStarted(e resourceEventBusiness.Event) bool {
	return e.Kind == resourceEventBusiness.CallStarted && e.ResourceKind == "channel"
}

// announceChannelCall shows the call live in the channel.
func announceChannelCall(_ context.Context, e resourceEventBusiness.Event) {
	channelUUID := e.ResourceUUID
	mqttBusiness.PublishChannelCall(&mqttStruct.MqttChannelCall{CallActive: mqttStruct.MESSAGE_CALL_ACTIVE, ChannelUUID: channelUUID}, channelUUID)
}
