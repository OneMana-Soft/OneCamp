package controllers

// The idle-channel archive's routes (business/Channel idleArchive.go): Admin
// reads and sets the rule; a workspace admin keeps a channel out of it from
// the channel's details. The business enforces who may (a workspace admin,
// who can read the channel); these read the request and say the answer.

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	business "github.com/akashc777/OneCamp/business/Channel"
	"github.com/akashc777/OneCamp/controllers/httpx"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// writeIdleRule answers the rule as actor sees it, or why it can't.
func writeIdleRule(w http.ResponseWriter, r *http.Request, actor *userModels.UserInfo, where string) {
	rule, err := business.GetIdleRule(r.Context(), actor)
	if err != nil {
		if helpers.WriteRefusal(w, err) {
			return
		}
		helpers.LogErrorWithContext(r.Context(), "%s err: %+v", where, err)
		helpers.WriteRetryLater(w, "Couldn't read the rule for quiet channels.")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": rule})
}

// GetIdleChannelRule handles GET /admin/channel-idle-archive: the days (0
// off), their range, and the kept channels the admin can read. With
// ?preview_days=N it answers instead what the next daily pass would archive
// at N days (business/Channel IdlePreview), before the admin saves them.
func GetIdleChannelRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Has("preview_days") {
		writeIdlePreview(w, r, &actor, r.URL.Query().Get("preview_days"))
		return
	}
	writeIdleRule(w, r, &actor, "controllers/GetIdleChannelRule")
}

// writeIdlePreview answers what the next daily pass would archive at the
// days asked (raw, a whole number), or why it can't.
func writeIdlePreview(w http.ResponseWriter, r *http.Request, actor *userModels.UserInfo, raw string) {
	days, err := strconv.Atoi(raw)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Say how many days to preview."})
		return
	}
	preview, err := business.PreviewIdleArchive(r.Context(), actor, days, time.Now())
	if err != nil {
		if helpers.WriteRefusal(w, err) {
			return
		}
		helpers.LogErrorWithContext(r.Context(), "controllers/GetIdleChannelRule preview err: %+v", err)
		helpers.WriteRetryLater(w, "Couldn't count the quiet channels.")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": preview})
}

// SetIdleChannelRule handles POST /admin/channel-idle-archive {days}: 0 turns
// it off, else days in the range. Answers the rule as it now is.
func SetIdleChannelRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Days *int `json:"days"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.Days == nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Say how many days, or 0 to turn it off."})
		return
	}
	if err := business.SetIdleDays(r.Context(), &actor, *body.Days); err != nil {
		if helpers.WriteRefusal(w, err) {
			return
		}
		helpers.LogErrorWithContext(r.Context(), "controllers/SetIdleChannelRule err: %+v", err)
		helpers.WriteRetryLater(w, "Couldn't save the rule for quiet channels.")
		return
	}
	summary := "Turned off archiving quiet channels"
	if *body.Days > 0 {
		summary = "Quiet channels are archived after " + strconv.Itoa(*body.Days) + " days"
	}
	auditBusiness.Record(r, "settings.channel_idle_archive", auditBusiness.CategorySettings, summary,
		map[string]interface{}{"days": *body.Days})
	writeIdleRule(w, r, &actor, "controllers/SetIdleChannelRule")
}

// SetChannelIdleExempt handles POST /ch/{channelId}/idle-exempt
// {exempt}: a workspace admin who can read the channel keeps it out of the
// idle archive, or puts it back under the rule.
func SetChannelIdleExempt(w http.ResponseWriter, r *http.Request) {
	actor, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	channelUUID, err := uuid.Parse(chi.URLParam(r, "channelId"))
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Invalid channel id"})
		return
	}
	var body struct {
		Exempt *bool `json:"exempt"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.Exempt == nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Say whether to keep the channel."})
		return
	}
	if err := business.SetIdleExempt(r.Context(), &actor, channelUUID, *body.Exempt); err != nil {
		if helpers.WriteRefusal(w, err) {
			return
		}
		helpers.LogErrorWithContext(r.Context(), "controllers/SetChannelIdleExempt err: %+v", err)
		helpers.WriteRetryLater(w, "Couldn't change whether the channel is kept.")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": map[string]bool{"exempt": *body.Exempt}})
}
