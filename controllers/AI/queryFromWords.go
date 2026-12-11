package controllers

import (
	"encoding/json"
	"errors"
	"net/http"

	business "github.com/akashc777/OneCamp/business/AI"
	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	searchQuery "github.com/akashc777/OneCamp/business/SearchQuery"
	"github.com/akashc777/OneCamp/helpers"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// QueryFromWords handles POST /ai/query/from-words {words}: "Filter with AI"
// on the search page (business/AI queryFromWords). It answers {text, used}:
// query text read as the signed-in person, which the page shows in the field
// as chips before anything runs; used is false when the words came back as
// they were. It searches nothing itself.
func QueryFromWords(w http.ResponseWriter, r *http.Request) {
	user, subject := accessBusiness.RequestSubject(r)
	if subject.UserUUID == "" {
		helpers.WriteUnauthorized(w)
		return
	}
	var req struct {
		Words string `json:"words"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Send the words as JSON: {\"words\": \"…\"}."})
		return
	}
	who := searchQuery.Asker{Subject: subject, Email: user.UserPostgresInfo.EmailID}
	text, used, err := business.QueryFromWords(r.Context(), who, req.Words)
	if err != nil {
		switch {
		case errors.Is(err, business.ErrNoFilterWords):
			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Say what you want to find."})
		case errors.Is(err, ai.ErrRateLimited):
			const words = "You've asked AI a lot in the last minute. Try again in a moment."
			ai.SetRetryAfter(w.Header(), err, words)
			helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"msg": words})
		case errors.Is(err, ai.ErrAIDisabled):
			helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "AI is off for this workspace."})
		default:
			helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": ai.FriendlyProviderError(err)})
		}
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": map[string]any{"text": text, "used": used}})
}
