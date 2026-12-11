//go:build integration
// +build integration

package integration_test

// slack-11 gap 1 against Postgres 12, Redis and Dgraph, on the edit dialog's
// route (POST /ch/updateInfo): a topic sent empty takes the topic away, and
// the channel's history says "<name> removed the topic." (chat B28, the same
// event as setting one). An update that doesn't send the topic leaves it as
// it is; a member who isn't one of the channel's managers is refused, as
// setting a topic is, and the topic stays; sending empty again changes
// nothing and writes no second line.
// Run: PKGS=./tests/integration/ integ_rel.sh <wt> <log> TestAnEmptyTopicRemovesTheTopic

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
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

func TestAnEmptyTopicRemovesTheTopic(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "")
	t.Setenv("APP_SECRET_KEK", "channel-topic-removed-integration-kek")
	lr := setupLandReady(t)
	person := func(email, name string) userModels.UserInfo {
		t.Helper()
		id, _, err := userBusiness.CreateUserWithMethod(lr.ctx, email, name, nil, userModels.AuthMethodEmail, false)
		if err != nil {
			t.Fatal(err)
		}
		return lr.info(id)
	}
	dana, sam := person("dana@example.test", "Dana"), person("sam@example.test", "Sam Rivera")
	err, ch := channelBusiness.CreateChannel(lr.ctx, &channelAdapter.InputCreateChannel{ChannelName: "street"}, &dana)
	if err != nil {
		t.Fatal(err)
	}
	post := func(who userModels.UserInfo, h http.HandlerFunc, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).
			WithContext(context.WithValue(lr.ctx, helpers.UserInfoContextKey, who)))
		return rec
	}
	if rec := post(sam, channelController.JoinChannel, channelAdapter.InputJoinChannel{ChannelUuid: ch.String()}); rec.Code != http.StatusOK {
		t.Fatalf("Sam joining: %d %s", rec.Code, rec.Body.String())
	}
	topic := func() string {
		t.Helper()
		info, err := channelBusiness.GetBasicDgraphChannelInfoByUUID(lr.ctx, ch, dana.UserDgraphInfo.Uid)
		if err != nil || info == nil {
			t.Fatalf("reading the channel: %v", err)
		}
		return info.About
	}
	// The channel's topic lines, oldest first, as stored: a line's text is one
	// escaped paragraph (Conversation/systemLine.go), and channel_lines_test
	// and slack_import_lines_test compare it the same way.
	lines := func() []string {
		t.Helper()
		helpers.SettleBackground(10 * time.Second)
		raw := lr.dg.Query(t, `{ q(func: eq(post_kind, "system")) { post_text post_created_at } }`)
		var got struct {
			Q []struct {
				Text string    `json:"post_text"`
				At   time.Time `json:"post_created_at"`
			} `json:"q"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("reading the lines: %v (%s)", err, raw)
		}
		sort.SliceStable(got.Q, func(i, j int) bool { return got.Q[i].At.Before(got.Q[j].At) })
		var out []string
		for _, p := range got.Q {
			if strings.Contains(p.Text, "topic") {
				out = append(out, p.Text)
			}
		}
		return out
	}
	str := func(s string) *string { return &s }
	update := func(who userModels.UserInfo, about *string) *httptest.ResponseRecorder {
		t.Helper()
		return post(who, channelController.UpdateChannelInfo, channelAdapter.UpdateChannelInfo{
			ChannelUuid: ch.String(), ChannelName: "street", ChannelAbout: about})
	}

	if rec := update(dana, str("Ship on Friday")); rec.Code != http.StatusOK || topic() != "Ship on Friday" {
		t.Fatalf("setting the topic: %d %s, topic %q", rec.Code, rec.Body.String(), topic())
	}
	// Not sent (as a restore or an archive sends the form): left as it is.
	if rec := update(dana, nil); rec.Code != http.StatusOK || topic() != "Ship on Friday" {
		t.Fatalf("an update without the topic: %d %s, topic %q; want it kept", rec.Code, rec.Body.String(), topic())
	}
	// A member who isn't a manager: refused, as setting it is.
	if rec := update(sam, str("")); rec.Code != http.StatusForbidden || topic() != "Ship on Friday" {
		t.Fatalf("Sam, a member, removing the topic: %d %s, topic %q; want 403 and the topic kept", rec.Code, rec.Body.String(), topic())
	}
	// Sent empty by a manager: gone, and the history says so.
	if rec := update(dana, str("")); rec.Code != http.StatusOK || topic() != "" {
		t.Fatalf("Dana removing the topic: %d %s, topic %q; want 200 and no topic", rec.Code, rec.Body.String(), topic())
	}
	want := []string{"<p>Dana set the topic: Ship on Friday</p>", "<p>Dana removed the topic.</p>"}
	if got := lines(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("the channel's topic lines: %q, want %q", got, want)
	}
	// Empty again: nothing changes, no second line.
	if rec := update(dana, str("")); rec.Code != http.StatusOK || topic() != "" {
		t.Fatalf("removing no topic: %d %s, topic %q", rec.Code, rec.Body.String(), topic())
	}
	if got := lines(); len(got) != 2 {
		t.Fatalf("removing no topic wrote a line: %q", got)
	}
}
