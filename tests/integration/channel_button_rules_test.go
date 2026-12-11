//go:build integration
// +build integration

package integration_test

// slack-11 H5 FIX (CR-VERDICT-H5 1 and 2) against Postgres 12 and Dgraph, on
// the routes behind the buttons. The edit dialog's route refuses a new name
// the one name rule refuses (helpers.IsValidName) and a topic over the
// dialog's 250 characters, 400 with the refusal's code and words, and saves
// nothing; 250 characters of a two-byte letter is a topic. A workspace admin
// who joins a channel twice is answered as joined both times, and the join is
// written once: one audit row. Someone deactivated is never added: the add
// button's route answers 409 in their words (MayAdd, through the one add path
// it shares with /invite) and writes nothing.
// Run: go test -tags=integration ./tests/integration/ -run TestTheChannelRoutesKeepTheButtonsRules -v

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	channelAdapter "github.com/akashc777/OneCamp/adapter/Channel"
	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	channelController "github.com/akashc777/OneCamp/controllers/Channel"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
)

func TestTheChannelRoutesKeepTheButtonsRules(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "")
	t.Setenv("APP_SECRET_KEK", "channel-button-rules-integration-kek")
	lr := setupLandReady(t)
	id, _, err := userBusiness.CreateUserWithMethod(lr.ctx, "dana@example.test", "Dana", nil, userModels.AuthMethodEmail, false)
	if err != nil {
		t.Fatal(err)
	}
	dana := lr.info(id)
	err, ch := channelBusiness.CreateChannel(lr.ctx, &channelAdapter.InputCreateChannel{ChannelName: "street"}, &dana)
	if err != nil {
		t.Fatal(err)
	}
	as := func(who userModels.UserInfo, body any) *http.Request {
		raw, _ := json.Marshal(body)
		return httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).
			WithContext(context.WithValue(lr.ctx, helpers.UserInfoContextKey, who))
	}
	read := func() (name, about string) {
		t.Helper()
		info, err := channelBusiness.GetBasicDgraphChannelInfoByUUID(lr.ctx, ch, dana.UserDgraphInfo.Uid)
		if err != nil || info == nil {
			t.Fatalf("reading the channel: %v", err)
		}
		return info.Name, info.About
	}

	// The dialog sends the whole form: the name as it is and the topic, or
	// the new name and the topic as it is.
	long := strings.Repeat("é", 250)
	rows := []struct {
		what, name, about string
		status            int
		code              string
		wantName, wantAbt string
	}{
		{"one letter", "x", "", http.StatusBadRequest, "channel_name", "street", ""},
		{"a dot", "hello.world", "", http.StatusBadRequest, "channel_name", "street", ""},
		{"a topic over 250 characters", "street", long + "é", http.StatusBadRequest, "channel_topic", "street", ""},
		{"a topic of 250 characters (not bytes)", "street", long, http.StatusOK, "", "street", long},
	}
	for _, row := range rows {
		rec := httptest.NewRecorder()
		channelController.UpdateChannelInfo(rec, as(dana, channelAdapter.UpdateChannelInfo{
			ChannelUuid: ch.String(), ChannelName: row.name, ChannelAbout: &row.about}))
		if rec.Code != row.status {
			t.Errorf("%s: answered %d %s, want %d", row.what, rec.Code, rec.Body.String(), row.status)
		}
		if row.code != "" {
			var body struct{ Code, Msg string }
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Code != row.code || body.Msg == "" {
				t.Errorf("%s: answered %s, want the refusal %q with words to act on", row.what, rec.Body.String(), row.code)
			}
		}
		if name, about := read(); name != row.wantName || about != row.wantAbt {
			t.Errorf("%s: the channel is %q, %d characters of topic; want %q, %d", row.what, name, len([]rune(about)), row.wantName, len([]rune(row.wantAbt)))
		}
	}

	// A workspace admin joins twice: joined both times, written once.
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		channelController.JoinChannel(rec, as(lr.owner, channelAdapter.InputJoinChannel{ChannelUuid: ch.String()}))
		if rec.Code != http.StatusOK {
			t.Fatalf("join %d: answered %d %s", i+1, rec.Code, rec.Body.String())
		}
	}
	helpers.SettleBackground(10 * time.Second)
	var joins int
	if err := lr.env.PG.QueryRow(`SELECT count(*) FROM admin_audit_log WHERE action = 'channel.admin.join'
		AND metadata->>'channel_uuid' = $1`, ch.String()).Scan(&joins); err != nil || joins != 1 {
		t.Errorf("joining twice wrote %d join rows (%v), want 1", joins, err)
	}

	// Sam leaves, as an admin deactivates anyone; Dana then adds Sam.
	sam, _, err := userBusiness.CreateUserWithMethod(lr.ctx, "sam@example.test", "Sam Rivera", nil, userModels.AuthMethodEmail, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := userBusiness.DeactivateUser(lr.ctx, sam); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	channelController.AddChannelMember(rec, as(dana, channelAdapter.InputChannelMemberInfo{ChannelUuid: ch.String(), UserUuid: sam.String()}))
	var said struct{ Msg string }
	_ = json.Unmarshal(rec.Body.Bytes(), &said)
	if want := "Sam Rivera can't be added: their account is deactivated."; rec.Code != http.StatusConflict || said.Msg != want {
		t.Errorf("adding someone deactivated: answered %d %q, want %d %q", rec.Code, said.Msg, http.StatusConflict, want)
	}
	var levels int
	if err := lr.env.PG.QueryRow(`SELECT count(*) FROM users_channel_notification WHERE user_id = $1 AND channel_id = $2`,
		sam.String(), ch.String()).Scan(&levels); err != nil || levels != 0 {
		t.Errorf("adding someone deactivated wrote %d channel levels (%v), want 0", levels, err)
	}
}
