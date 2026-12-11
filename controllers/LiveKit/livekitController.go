package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	models "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"

	adapter "github.com/akashc777/OneCamp/adapter/LiveKit"
	aiBusiness "github.com/akashc777/OneCamp/business/AI"
	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	callControlBusiness "github.com/akashc777/OneCamp/business/CallControl"
	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	chatBusiness "github.com/akashc777/OneCamp/business/Chat"
	conversationBusiness "github.com/akashc777/OneCamp/business/Conversation"

	business "github.com/akashc777/OneCamp/business/LiveKit"
	workflowBusiness "github.com/akashc777/OneCamp/business/Workflow"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/livekitInit"
	callStateModel "github.com/akashc777/OneCamp/models/postgres/CallState"
	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/webhook"
	"google.golang.org/protobuf/encoding/protojson"
)

func HandleWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Create a KeyProvider
	keyProvider := auth.NewSimpleKeyProvider(
		livekitInit.LiveKitService.Config.ApiKey,
		livekitInit.LiveKitService.Config.ApiSecret,
	)

	// Receive and validate the webhook event
	bytes, err := webhook.Receive(r, keyProvider)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/HandleWebhook Error validating webhook event: %v", err)
		http.Error(w, "Webhook validation failed", http.StatusUnauthorized)
		return
	}

	var event livekit.WebhookEvent
	// Use DiscardUnknown to tolerate new protobuf fields from newer LiveKit versions
	// (e.g., "repairSsrc" added in v1.11.x) without breaking the webhook handler.
	unmarshaller := protojson.UnmarshalOptions{DiscardUnknown: true}
	if err := unmarshaller.Unmarshal(bytes, &event); err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/HandleWebhook Error unmarshalling webhook event: %v", err)
		http.Error(w, "Webhook parsing failed", http.StatusInternalServerError)
		return
	}

	// When it happened, as LiveKit says: Call State orders joins and leaves by
	// it, so a webhook that arrives late or twice changes nothing it shouldn't.
	at := time.Now()
	if event.CreatedAt > 0 {
		at = time.Unix(event.CreatedAt, 0)
	}

	// Handle specific events. A LiveKit server shared between workspaces tells
	// every one of them about every room: a room that isn't ours is left alone.
	switch event.Event {
	case "egress_ended":
		// Stamped on the recording and the call's record; a recording LiveKit
		// cut short while everyone was in the call's breakout rooms goes on
		// once they're back (business/CallControl).
		callControlBusiness.OnRecordingEnded(ctx, event.EgressInfo)

	case "room_finished":
		if event.Room == nil || !callStateBusiness.BelongsHere(ctx, event.Room.Name) {
			break
		}
		// The sidebar's kept answer of which calls are going on is out of date.
		business.CallRoomsChanged()
		roomName := event.Room.Name
		helpers.LogInfoWithContext(ctx, "Room finished: %s", roomName)
		// A call whose people are in its breakout rooms goes on there.
		if !callControlBusiness.OnEnded(ctx, roomName, event.Room.Sid, callStateModel.EndedRoomFinished) {
			break
		}
		broadcastCallStop(roomName)
		callFinished(ctx, event.Room)

	case "participant_joined":
		// Who joined this call, their part in it, and a check that they may be
		// in it now, since a token outlives the right it was minted for
		// (removed from the channel, a link revoked, put out by a host, a call
		// locked since): business/CallControl.
		if event.Room == nil || event.Participant == nil || !callStateBusiness.BelongsHere(ctx, event.Room.Name) {
			break
		}
		business.CallRoomsChanged()
		callControlBusiness.OnJoined(ctx, event.Room.Name, event.Room.Sid, event.Participant, at)

	case "participant_left":
		// Clear the call indicator the moment the LAST human leaves, instead
		// of waiting for room_finished — which only fires after LiveKit's
		// departure timeout AND after the transcription agent (a participant)
		// also leaves, so it can lag by many seconds or, if the agent lingers,
		// effectively never arrive. This is the primary fix for the call dot
		// that stays lit (and, for DMs, never clears) after a call ends. Only
		// a person's leave can end a call (livekitInit.IsPerson, as OnLeft asks).
		if event.Room == nil || !livekitInit.IsPerson(event.Participant) {
			break
		}
		roomName := event.Room.Name
		if !callStateBusiness.BelongsHere(ctx, roomName) {
			helpers.LogInfoWithContext(ctx, "controllers/HandleWebhook Skipping participant_left for non-local room: %s", roomName)
			break
		}
		business.CallRoomsChanged()
		// The leave is recorded, and the call ends only if nobody is left in
		// it (business/CallControl's OnLeft). A listing that fails ends
		// nothing; room_finished remains the backstop.
		if !callControlBusiness.OnLeft(ctx, roomName, event.Room.Sid, event.Participant, at) {
			break
		}

		helpers.LogInfoWithContext(ctx, "Last human left, ending call: %s", roomName)
		// Everyone left the call's own room for its breakout rooms: the call
		// goes on there, and its room stays for their way back.
		if !callControlBusiness.OnEnded(ctx, roomName, event.Room.Sid, callStateModel.EndedLastLeft) {
			break
		}
		broadcastCallStop(roomName)

		// Best-effort: evict the room so the lingering transcription
		// agent disconnects promptly and LiveKit reclaims resources,
		// rather than holding the room open for its departure timeout.
		business.DeleteRoom(ctx, roomName)
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("ok"))
}

// callFinished closes the books on the call that just ended in a room: its
// transcript gets an end (so it is listed, deletable and under retention), the
// switches and removals kept for it are dropped, and, if anybody actually
// joined it, the recap and the "meeting ended" workflows run.
//
// "If anybody joined": the room is made when the first token is minted, and a
// room nobody ever connected to closes empty. That is no meeting, and treating
// it as one fired "meeting ended" workflows and a recap for a call that never
// happened.
func callFinished(ctx context.Context, room *livekit.Room) {
	call := business.FinishedCall{
		Room:       room.Name,
		SessionKey: helpers.CallSessionKeyFor(room.Sid),
		Ended:      time.Now(),
	}
	if room.CreationTime > 0 {
		call.Began = time.Unix(room.CreationTime, 0)
	}
	business.EndCallSession(ctx, call.SessionKey, call.Began, call.Ended)
	business.ForgetCall(ctx, call.Room)
	// A breakout room's end is no meeting's end: its call's recap and
	// workflows come when the call itself ends.
	if callStateBusiness.IsBreakoutRoom(call.Room) {
		return
	}

	attendees, err := business.CallAttendees(ctx, call.SessionKey)
	if err == nil && len(attendees) == 0 {
		helpers.LogInfoWithContext(ctx, "controllers/HandleWebhook nobody joined the call in %s; no recap or workflows", call.Room)
		return
	}

	// Ambient AI: turn the finished call's transcript into a recap
	// (summary + decisions + action items) posted where the call keeps
	// what it makes: its conversation, or for an event's call the
	// conversation of the event's people (meet-02). Fire-and-forget;
	// self-gates on the meeting_recap_enabled setting, is idempotent per
	// call, and does nothing for an instant meeting, which keeps nothing.
	aiBusiness.MaybeRunMeetingRecap(call)

	// A finished call is the workspace event most likely to produce
	// work — a decision to record, a task somebody agreed to, a status
	// update the team is waiting on — and until now it was the only one
	// nothing could react to. Detached and panic-guarded inside, so a
	// workflow can never hold up or crash call teardown. Present on
	// both editions: the workflow engine is not an AI feature.
	workflowBusiness.NotifyMeetingEnded(call.Room)
}

// What a call's end publishes to clear a conversation's call dot (seams for
// tests): a DM's or a group's by its grouping id, a channel's by its uuid.
var (
	publishChatStop    = chatBusiness.PublishStopChatCall
	publishChannelStop = channelBusiness.PublishChannelCallStop
)

// broadcastCallStop clears the call dot of the conversation whose call ended
// in a room (business/CallState RefOfRoom).
func broadcastCallStop(roomName string) {
	ref, kind, ok := callStateBusiness.RefOfRoom(roomName)
	if !ok || kind == callStateModel.KindBreakout {
		// A breakout room has no call dot of its own: its call's is lit
		// while the call goes on. RefOfRoom answers a breakout with its
		// call's ref, so this is the one line that keeps a breakout's end
		// from clearing the live call's dot.
		return
	}
	switch ref.Kind {
	case conversationBusiness.KindDM, conversationBusiness.KindGroup:
		publishChatStop(ref.ID)
	case conversationBusiness.KindChannel:
		publishChannelStop(ref.ID)
	}
	// A meeting is pinned to no sidebar conversation, so it has no call dot to
	// clear: its guests and host see the end through LiveKit's own disconnect.
}

// transcriptRefusal answers a line the server declines to keep, with the code
// the client acts on (see the CALLS-FE ↔ CALLS-BE contract). Not a 500: each
// is a normal answer, and the first is also what a browser sees for a beat
// after everyone hangs up.
func transcriptRefusal(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, business.ErrNotInCall), errors.Is(err, business.ErrNotASpeaker):
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"code": "not_in_call", "msg": "You're not in this call."})
	case errors.Is(err, business.ErrTranscriptionDisabled):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"code": "transcription_disabled", "msg": "Transcription is turned off for this workspace."})
	case errors.Is(err, business.ErrTranscriptionOff):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"code": "transcription_off", "msg": "Transcription isn't on in this call."})
	case errors.Is(err, business.ErrTranscriptNotKept):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"code": "transcript_not_kept", "msg": "This call keeps no transcript."})
	case errors.Is(err, business.ErrNotBrowserMode):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"code": "not_browser_mode", "msg": "This workspace transcribes calls another way."})
	case errors.Is(err, business.ErrTranscriberDown):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"code": "transcriber_not_running", "msg": "Nothing on this server is transcribing calls right now."})
	default:
		return false
	}
	return true
}

// SaveMyTranscript POST /livekit/my-transcript — a participant persisting their
// OWN speech, from browser transcription mode, while the call's transcription
// is on.
//
// The identity is taken from the SESSION, never from the body: a caller can
// only ever attribute words to themselves. Presence in the room is checked
// against LiveKit, so they cannot post into a call they are not in, and the
// call is resolved server-side rather than accepted, so they cannot choose
// which call their words land in. And nothing is kept unless somebody turned
// transcription on in the call, which told everyone in it.
func SaveMyTranscript(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var input struct {
		RoomName string `json:"room_name"`
		Text     string `json:"text"`
		OffsetMs *int64 `json:"offset_ms,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That line couldn't be read."})
		return
	}

	text := strings.TrimSpace(input.Text)
	if text == "" || strings.TrimSpace(input.RoomName) == "" {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Say which call and what was said."})
		return
	}
	// Same cap as the agent path: a transcript chunk is a sentence, not a file.
	if len(text) > 16*1024 {
		helpers.WriteJSON(w, http.StatusRequestEntityTooLarge, helpers.Envolope{"msg": "That line is too long to keep."})
		return
	}

	userInfo, ok := ctx.Value(helpers.UserInfoContextKey).(models.UserInfo)
	if !ok || strings.TrimSpace(userInfo.UserDgraphInfo.Uid) == "" {
		helpers.WriteUnauthorized(w)
		return
	}

	err := business.StoreCallLine(ctx, business.CallLine{
		RoomName:  input.RoomName,
		Identity:  userInfo.UserDgraphInfo.Uid,
		Text:      text,
		Timestamp: time.Now().UnixMilli(),
		OffsetMs:  input.OffsetMs,
	})
	if err != nil {
		if transcriptRefusal(w, err) {
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/SaveMyTranscript failed to save err: %+v", err)
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"msg": "Failed to save transcript"})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Transcript saved"})
}

// ReportTranscriptionCapability POST /livekit/my-capability — a participant
// telling the server their browser cannot transcribe them.
//
// In browser mode the Web Speech API does the transcribing, and it exists only
// in Chrome and Edge. A participant on Firefox or Safari contributes nothing,
// and nothing anywhere errors: the transcript just has their turns missing and
// the recap summarises half a conversation as though it were all of it.
//
// The identity comes from the session and presence is checked against
// LiveKit, so a caller can only report about themselves, in a call they are
// actually in. Kept for THAT call (its session), not the room: a room's caveat
// reached every later call in the channel that day.
func ReportTranscriptionCapability(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var input struct {
		RoomName      string `json:"room_name"`
		CanTranscribe bool   `json:"can_transcribe"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil || strings.TrimSpace(input.RoomName) == "" {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Say which call."})
		return
	}

	userInfo, ok := ctx.Value(helpers.UserInfoContextKey).(models.UserInfo)
	if !ok || strings.TrimSpace(userInfo.UserDgraphInfo.Uid) == "" {
		helpers.WriteUnauthorized(w)
		return
	}
	identity := userInfo.UserDgraphInfo.Uid

	// Reuses the transcript grant: same question (are you in this call), same
	// cached answer, so a capability report costs no extra LiveKit calls.
	sessionKey, err := business.ResolveTranscriptSession(ctx, input.RoomName, identity)
	if err != nil {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"code": "not_in_call", "msg": "You're not in this call."})
		return
	}

	// Only the negative is recorded. "I can transcribe" is the assumption
	// everywhere else, so storing it would be a set of everyone in every call
	// to express the absence of a problem.
	if !input.CanTranscribe {
		if err := redisStore.AddToSet(ctx, registry.CallUntranscribed, []string{sessionKey}, identity); err != nil {
			helpers.LogErrorWithContext(ctx, "controllers/ReportTranscriptionCapability could not record: %+v", err)
		}
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Noted."})
}

// SaveTranscript POST /livekit/transcript — a line the server's own
// transcriber (the agent) heard, behind the internal secret.
//
// The agent used to relay every lk.transcription data packet it saw, taking
// the speaker from a field inside the packet: any participant, a guest on a
// meeting link included, could publish a line naming somebody else and have it
// stored in their name, in the transcript, the AI recap and the notes. Now
// only lines the agent transcribed itself are accepted (source "stt": an old
// agent still relaying sends none), the speaker must be connected to the call
// and a workspace member, the line is filed under the call the server
// resolves rather than one the agent names, and only while the call's
// transcription is on.
func SaveTranscript(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var input adapter.TranscriptInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/SaveTranscript Failed to decode transcript request: %v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Invalid request body"})
		return
	}
	if input.Source != adapter.TranscriptSourceSTT {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"code": "not_transcribed_here", "msg": "Only lines the transcriber heard itself are kept."})
		return
	}
	// Length caps so an abusive (or buggy) agent can't push oversized
	// payloads into Dgraph. Real transcripts are < 1 KB per chunk.
	if len(input.Text) > 16*1024 {
		helpers.WriteJSON(w, http.StatusRequestEntityTooLarge, helpers.Envolope{"msg": "That line is too long to keep."})
		return
	}

	err := business.StoreCallLine(ctx, business.CallLine{
		RoomName:   input.RoomName,
		Identity:   input.ParticipantIdentity,
		Text:       input.Text,
		Timestamp:  input.Timestamp,
		OffsetMs:   input.OffsetMs,
		FromServer: true,
	})
	if err != nil {
		if transcriptRefusal(w, err) {
			return
		}
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"msg": "Failed to save transcript"})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Transcript saved"})
}

// SetCallTranscription POST /livekit/transcription — a member in a call turns
// its transcription on or off, for everyone in it.
//
// The one switch behind captions and the kept transcript: while it is off,
// nobody's browser runs a recogniser (in Chrome and Edge that sends the
// person's speech to Google's or Microsoft's speech service) and the server's
// transcriber stays idle. Turning it on writes it into the room's metadata, so
// every client, guests too, shows who turned it on and where the audio goes.
func SetCallTranscription(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input struct {
		RoomName string `json:"room_name"`
		On       bool   `json:"on"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil || strings.TrimSpace(input.RoomName) == "" {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Say which call."})
		return
	}
	userInfo, ok := ctx.Value(helpers.UserInfoContextKey).(models.UserInfo)
	if !ok || strings.TrimSpace(userInfo.UserDgraphInfo.Uid) == "" {
		helpers.WriteUnauthorized(w)
		return
	}
	sw, err := business.SetTranscription(ctx, input.RoomName, userInfo.UserDgraphInfo.Uid, userInfo.UserDgraphInfo.DisplayName(), input.On)
	if err != nil {
		if transcriptRefusal(w, err) {
			return
		}
		helpers.LogErrorWithContext(ctx, "controllers/SetCallTranscription failed: %+v", err)
		helpers.WriteRetryLater(w, "The call server couldn't answer just now.")
		return
	}
	action, summary := "call.transcription.off", "Turned transcription off in a call"
	if input.On {
		action, summary = "call.transcription.on", "Turned transcription on in a call"
	}
	auditBusiness.Record(r, action, auditBusiness.CategoryCalls, summary,
		map[string]interface{}{"room": input.RoomName, "where": sw.Where})
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": sw})
}
