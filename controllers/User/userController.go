package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	chatSectionBusiness "github.com/akashc777/OneCamp/business/ChatSection"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	recordingDomain "github.com/akashc777/OneCamp/domain/Recording"

	adapter "github.com/akashc777/OneCamp/adapter/User"
	adminAuditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	attachmentBusiness "github.com/akashc777/OneCamp/business/Attachment"
	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	chatBusiness "github.com/akashc777/OneCamp/business/Chat"
	fileAccessBusiness "github.com/akashc777/OneCamp/business/FileAccess"
	liveKitBusiness "github.com/akashc777/OneCamp/business/LiveKit"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	projectBusiness "github.com/akashc777/OneCamp/business/Project"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	taskStatusBusiness "github.com/akashc777/OneCamp/business/TaskStatus"
	teamBusiness "github.com/akashc777/OneCamp/business/Team"
	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	postgressStruct "github.com/akashc777/OneCamp/models/postgres"
	aiModels "github.com/akashc777/OneCamp/models/postgres/AI"
	models "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
	authService "github.com/akashc777/OneCamp/services/Auth"
	emailService "github.com/akashc777/OneCamp/services/Email"

	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	bulkPostAndChatbusiness "github.com/akashc777/OneCamp/business/BulkPostAndChat"
	placesBusiness "github.com/akashc777/OneCamp/business/Places"
	preferencesBusiness "github.com/akashc777/OneCamp/business/Preferences"
	sendBusiness "github.com/akashc777/OneCamp/business/Send"
	business "github.com/akashc777/OneCamp/business/User"
	userChatNotificationBusiness "github.com/akashc777/OneCamp/business/UserChatNotification"
	userFCMtokenBusiness "github.com/akashc777/OneCamp/business/UserFCMToken"
	userProjectNotificationBusiness "github.com/akashc777/OneCamp/business/UserProjectNotification"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	"github.com/akashc777/OneCamp/controllers/httpx"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/authcookie"
	"github.com/akashc777/OneCamp/helpers/dgraphquery"
)

func GetLoggedInUserProfile(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	// The @handle lives in Postgres, where it is unique; the profile editor
	// shows it and lets them change it. A member without one is given theirs
	// here when their graph record was read (business.HandleOnRead), not on
	// /basicSelfProfile, which reads Postgres alone. A copy, so it never
	// reaches a write to the graph.
	profile := userInfo.UserDgraphInfo
	profile.Handle = business.HandleOnRead(ctx, &userInfo.UserPostgresInfo, &userInfo.UserDgraphInfo)
	markDemoVisitor(&profile, userInfo.UserPostgresInfo.EmailID)
	// Its projects are what My Tasks' filters offer, so archived ones stay
	// out (V-161). The middleware's record keeps every project they're in,
	// for access; this narrows the copy.
	profile.Projects = projectBusiness.LiveOnly(ctx, profile.Projects)
	// How many devices they have connected is read live (H2-E1), never from
	// the cached profile, which no longer holds it.
	userDomain.DevicesConnectedOf(ctx, &profile)

	// Their preferences ride with it (design #37), so the app starts with
	// them; a read that fails leaves them out, and the app asks on its own.
	prefs, err := preferencesBusiness.Get(ctx, userInfo.UserPostgresInfo.Id)
	if err != nil {
		prefs = nil
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success", "data": struct {
		dgraphStruct.DgraphUser
		Preferences map[string]json.RawMessage `json:"preferences,omitempty"`
	}{profile, prefs}})
}

// markDemoVisitor says on the person's own profile whether they are the public
// demo's shared visitor, whom the demo refuses a password, two-step sign-in,
// passkeys and personal accounts (middleware DemoSignInStays,
// NoPersonalAccountsInDemo): the app leaves those out for them instead of
// offering what always fails (QA SH-07).
func markDemoVisitor(profile *dgraphStruct.DgraphUser, email string) {
	profile.DemoVisitor = helpers.IsDemoVisitor(email)
}

// changedNameProblem is why a display or full name that changed cannot be
// kept, or "" when it can: one rule for a person's name, the web app's
// (helpers.IsValidPersonName), checked only for a name that changes. One
// already saved, whatever made it (a sign-up before the rule, an identity
// provider), never stops someone saving the rest of their profile. An empty
// one keeps what is saved. Pure.
func changedNameProblem(label, sent, saved string) string {
	sent = helpers.NormalizePersonName(sent)
	if sent == "" || sent == helpers.NormalizePersonName(saved) || helpers.IsValidPersonName(sent) {
		return ""
	}
	return label + " can use letters, spaces, apostrophes, hyphens and full stops, up to 60 characters, with at least one letter or number."
}

func GetActiveUserEmojiStatus(w http.ResponseWriter, r *http.Request) {

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var statusDraphInfo *dgraphStruct.DgraphUserStatusEmoji

	if len(userInfo.UserDgraphInfo.StatusEmoji) > 0 {
		statusDraphInfo = userInfo.UserDgraphInfo.StatusEmoji[0]
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success", "data": statusDraphInfo})

}

func GetDgraphUserTaskListForKanban(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	queryParams := r.URL.Query()

	filtersParamString := queryParams["filters"]
	var filtersParam []adapter.FilterParam

	if len(filtersParamString) != 0 {
		err := json.Unmarshal([]byte(filtersParamString[0]), &filtersParam)
		if err != nil {

			helpers.LogErrorWithContext(ctx,
				"controllers/GetDgraphUserTaskListForKanban Failed to parse filters query param err: %+v",
				err)

			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
				"msg": "Failed to parse filters query param",
				"err": err,
			})
			return

		}

	}

	var err error

	// One builder for every task list (domain/Task.TaskListFilter, PR1).
	params := make([]taskDomain.TaskListParam, 0, len(filtersParam))
	for _, p := range filtersParam {
		params = append(params, taskDomain.TaskListParam{ID: p.Id, Value: p.Value})
	}
	listFilter := taskDomain.TaskListFilter{Params: params, Now: time.Now(), Status: taskStatusBusiness.FilterClause}
	filterQuery, err := listFilter.Clause()
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "search string is too long or invalid"})
		return
	}

	dgraphUser, err := business.GetDgraphUserTaskListForKanban(ctx, userInfo.UserDgraphInfo.Uuid, userInfo.UserDgraphInfo.Uid, filterQuery, helpers.OpenLimit(r.URL.Query()), helpers.ClosedLimit(r.URL.Query()))

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetDgraphUserTaskListForKanban Failed to get dgraph user task err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Couldn't load your tasks.",
			"err": err,
		})
		return

	}

	if dgraphUser != nil {
		decorateMine(ctx, userInfo, dgraphUser.TasksTodo, dgraphUser.TasksInProgress, dgraphUser.TasksBacklog,
			dgraphUser.TasksInReview, dgraphUser.TasksCanceled, dgraphUser.TasksDone)
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":  "Sucessful got task list",
		"data": dgraphUser,
	})
}

// decorateMine sets what the person may do with each of their tasks
// (task_access, Work Access) and in each task's project, for My Tasks to offer
// only that, with one read of their roles. A failed read is logged and the
// list still shows: the app then keeps to the project's admins changing tasks.
func decorateMine(ctx context.Context, u models.UserInfo, lists ...[]*dgraphStruct.DgraphTask) {
	var all []*dgraphStruct.DgraphTask
	for _, l := range lists {
		all = append(all, l...)
	}
	if err := workAccess.DecorateTasks(ctx, u.UserDgraphInfo.Uuid, u.UserDgraphInfo.Uid, all...); err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/User couldn't read what the reader may do with their tasks err: %+v", err)
	}
}

func GetDgraphUserProjectList(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	userDgraphInfo, err := business.GetDgraphUserProjectList(ctx, userInfo.UserDgraphInfo.Uuid)

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetDgraphUserProjectList Failed to get dgraph user task err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Couldn't load your projects.",
			"err": err,
		})
		return

	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":  "Sucessful got task list",
		"data": userDgraphInfo,
	})

}

func GetDgraphUserTaskList(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	queryParams := r.URL.Query()
	// My work's views (linear-33): the caller's own, never a user a request
	// names. Focus (domain/Task SortFocus) ranks the open tasks.
	view, err := userDomain.ParseWorkView(queryParams.Get("view"))
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": err.Error()})
		return
	}
	focus := queryParams.Get("sorting") == "focus"

	filtersParamString := queryParams["filters"]
	var filtersParam []adapter.FilterParam

	if len(filtersParamString) != 0 {
		err := json.Unmarshal([]byte(filtersParamString[0]), &filtersParam)
		if err != nil {

			helpers.LogErrorWithContext(ctx,
				"controllers/GetDgraphUserTaskList Failed to parse filters query param err: %+v",
				err)

			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
				"msg": "Failed to parse filters query param",
				"err": err,
			})
			return

		}

	}

	taskSearchStr := queryParams["taskSearchString"]

	getAll, pageSize, pageIndex, err := helpers.ListPaging(queryParams)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": err.Error()})
		return
	}

	// One builder for every task list (domain/Task.TaskListFilter, PR1).
	params := make([]taskDomain.TaskListParam, 0, len(filtersParam))
	for _, p := range filtersParam {
		params = append(params, taskDomain.TaskListParam{ID: p.Id, Value: p.Value})
	}
	listFilter := taskDomain.TaskListFilter{Params: params, Now: time.Now(), Status: taskStatusBusiness.FilterClause}
	if len(taskSearchStr) != 0 {
		listFilter.Search = taskSearchStr[0]
	}
	// RFC 3339 dates only: parsed, so nothing else reaches the query.
	if from, e := time.Parse(time.RFC3339, queryParams.Get("startDate")); e == nil {
		if to, e := time.Parse(time.RFC3339, queryParams.Get("endDate")); e == nil {
			listFilter.From, listFilter.To = &from, &to
		}
	}
	if dueBy, e := time.Parse(time.RFC3339, queryParams.Get("dueBy")); e == nil {
		listFilter.DueBy = &dueBy
	}
	listFilter.Open = queryParams.Get("open") == "1" || focus
	filterQuery, err := listFilter.Clause()
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "search string is too long or invalid"})
		return
	}

	// One mapping from the sorts the list offers to the graph's: no key a
	// request names is passed to the graph as it came.
	sorting := queryParams.Get("sorting")
	if focus {
		sorting = ""
	}
	sortingQuery, err := dgraphquery.TaskListOrder(sorting)
	if dgraphquery.SideOrdered(sortingQuery) {
		// My Tasks spans projects, each with its own order and SLAs: newest
		// first.
		sortingQuery, _ = dgraphquery.TaskListOrder("")
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetDgraphUserTaskList Failed to parse sorting query param err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse sorting query param",
			"err": err,
		})
		return
	}

	dgraphUser, err := business.GetDgraphUserWorkList(ctx, view, userInfo.UserDgraphInfo.Uuid, userInfo.UserDgraphInfo.Uid, filterQuery, sortingQuery, pageSize, pageIndex, getAll, focus, time.Now())

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetDgraphUserTaskList Failed to get dgraph user task err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Couldn't load your tasks.",
			"err": err,
		})
		return

	}

	pageCount := uint64(1)

	if pageSize > 0 {
		pageCount = (dgraphUser.TaskCount + uint64(pageSize) - 1) / uint64(pageSize)
	}
	decorateMine(ctx, userInfo, dgraphUser.Tasks)

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":       "Sucessful got task list",
		"data":      dgraphUser,
		"pageCount": pageCount,
	})
}

func GetDgraphUserInfoByUUIDForSidebarNav(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	dgraphUser, err := business.GetDgraphUserInfoByUUIDForSidebarNav(ctx, userInfo.UserPostgresInfo.Id)

	// It wrote nothing on an error, which answered an empty 200, and the
	// sidebar sat on its skeleton until the next read. A count that fails is
	// left out by the business layer; what's left to fail is the graph.
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetDgraphUserInfoByUUIDForSidebarNav Failed to get dgraph user info err: %+v",
			err)
		helpers.WriteRetryLater(w, "Couldn't load your sidebar.")
		return
	}
	if dgraphUser == nil {
		helpers.WriteNotFound(w, "That account isn't in this workspace.")
		return
	}

	dgraphUser.IsAdmin = userInfo.UserDgraphInfo.IsAdmin
	// The DM list's online dots, read live in one pipeline (H2-E1).
	chatBusiness.FillDevicesConnected(ctx, dgraphUser.DMs)
	// Their sidebar sections, in order, holding only what the sidebar lists
	// (and External's channels marked while they have it on).
	chatSectionBusiness.Sidebar(ctx, dgraphUser)

	out := helpers.Envolope{"status": "success", "data": dgraphUser}
	// The person's starred pages, in their order (docs programme A3). A failed
	// read leaves "starred" out rather than sending an empty list, so the app
	// can tell "no stars" from "couldn't read them".
	who := placesBusiness.Person{UUID: userInfo.UserDgraphInfo.Uuid, UID: userInfo.UserDgraphInfo.Uid}
	if starred, err := placesBusiness.List(ctx, who, "star", ""); err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/GetDgraphUserInfoByUUIDForSidebarNav stars: %+v", err)
	} else {
		if starred == nil {
			starred = []placesBusiness.Item{}
		}
		out["starred"] = starred
	}
	helpers.WriteJSON(w, http.StatusOK, out)
}

func AddChannelToUserFav(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channelId := chi.URLParam(r, "channel_id")

	channelUUID, err := uuid.Parse(channelId)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get parse channelUUID",
			"err": err,
		})
		return
	}

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	dgrpahChannel, err := channelBusiness.GetBasicDgraphChannelInfoByUUID(ctx, channelUUID, userInfo.UserDgraphInfo.Uid)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/AddChannelToUserFav Failed to get channel info err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get channel info err",
			"err": err,
		})
		return
	}

	if dgrpahChannel.IsMember == 0 {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
			"msg": "User is not member of channel",
		})
		return
	}

	err = business.AddFavChannel(ctx, userInfo.UserDgraphInfo.Uuid, dgrpahChannel.Uid)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/AddChannelToUserFav Failed to add fav channel err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to add fav channel",
			"err": err,
		})
		return
	}

	// Invalidate this user's cached basic-channel-info so the next fetch
	// recomputes ch_is_user_fav. Without this, the header star (which reads
	// the cached ChannelBasicInfo) shows stale "not favourite" until the TTL
	// expires, even though the favourite is persisted and shown in the sidebar.
	_ = redisStore.Delete(ctx, registry.ChannelBasicInfo, []string{channelUUID.String(), userInfo.UserDgraphInfo.Uid})

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success"})

}

func RemoveChannelToUserFav(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channelId := chi.URLParam(r, "channel_id")

	channelUUID, err := uuid.Parse(channelId)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get parse channelUUID",
			"err": err,
		})
		return
	}

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	dgrpahChannel, err := channelBusiness.GetBasicDgraphChannelInfoByUUID(ctx, channelUUID, userInfo.UserDgraphInfo.Uid)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/RemoveChannelToUserFav Failed to get channel info err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get channel info err",
			"err": err,
		})
		return
	}

	if dgrpahChannel.IsMember == 0 {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
			"msg": "User is not member of channel",
		})
		return
	}

	err = business.RemoveFavChannel(ctx, userInfo.UserDgraphInfo.Uid, dgrpahChannel.Uid)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/RemoveChannelToUserFav Failed to remove fav channel err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to remove fav channel",
			"err": err,
		})
		return
	}

	// Invalidate this user's cached basic-channel-info so the next fetch
	// recomputes ch_is_user_fav (mirrors the add path).
	_ = redisStore.Delete(ctx, registry.ChannelBasicInfo, []string{channelUUID.String(), userInfo.UserDgraphInfo.Uid})

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success"})

}

func GetUsersListWhoDontBelongToTheDM(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	grpIDString := chi.URLParam(r, "grp_id")

	dgraphDm, err := chatBusiness.GetDgraphDmBasicInfoFromDgraph(ctx, userInfo.UserDgraphInfo.Uid, grpIDString)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetUsersListWhoDontBelongToTheDM Failed to get Dm info err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get Dm info",
			"err": err,
		})
		return
	}

	if dgraphDm == nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Group chat not found",
		})
		return
	}

	if dgraphDm.ParticipantIsMember == 0 {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
			"msg": "Not authorised",
		})
		return
	}

	dgraphUsers, err := business.GetUsersListWhoDontBelongToTheDM(ctx, dgraphDm.Uid)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetUsersListWhoDontBelongToTheDM Failed to users list  err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to users list",
			"err": err,
		})
		return
	}

	// This list feeds the add-to-group-chat picker. Among bot principals it
	// includes ONLY the shared AI coworker (so a member can add the AI to a
	// group, then @mention it there), gated on the coworker feature being on so
	// there is no dangling affordance. Per-AGENT bots are channel teammates and
	// are NOT group-addable here, so they are dropped. Humans are unaffected.
	dgraphUsers = filterGroupAddBots(ctx, dgraphUsers)

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":   "Got users list!",
		"users": userDomain.DemoVisibleUsers(userInfo.UserPostgresInfo.EmailID, dgraphUsers),
	})

}

// filterGroupAddBots keeps only the shared coworker bot among bot principals
// (and only when the coworker feature is enabled); all human users pass through.
func filterGroupAddBots(ctx context.Context, users []*dgraphStruct.DgraphUser) []*dgraphStruct.DgraphUser {
	coworkerOn := false
	if s, serr := aiModels.GetSettings(ctx); serr == nil && s != nil && s.Enabled && s.CoworkerEnabled {
		coworkerOn = true
	}
	sharedBotUUID := ""
	if bot := business.GetAutomationBot(ctx); bot != nil {
		sharedBotUUID = bot.UUID
	}
	filtered := users[:0]
	for _, u := range users {
		if u == nil {
			continue
		}
		if u.IsBot {
			if coworkerOn && u.Uuid == sharedBotUUID {
				filtered = append(filtered, u)
			}
			continue
		}
		filtered = append(filtered, u)
	}
	return filtered
}

func GetUsersListWhoDontBelongToTheTeam(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	teamUUIDString := chi.URLParam(r, "team_uuid")

	_, err := uuid.Parse(teamUUIDString)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetUsersListWhoDontBelongToTheTeam Failed to parse teamUUID string to uuid err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse teamUUID string to uuid",
			"err": err,
		})
		return
	}

	dgraphTeam, err := teamBusiness.GetBasicDgraphTeamInfoByUUID(ctx, teamUUIDString, userInfo.UserDgraphInfo.Uid)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetUsersListWhoDontBelongToTheTeam Failed to get dgraph team info err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Couldn't load the people you can add to the team.",
			"err": err,
		})
		return
	}

	// Whoever may add people to the team (its admins, a workspace admin) may see who could be added.
	if dgraphTeam.IsAdmin == 0 && !userInfo.UserPostgresInfo.IsAdmin {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
			"msg": "Not Authorised",
			"err": err,
		})
		return

	}

	dgraphUsers, err := business.GetUsersListWhoDontBelongToTheTeam(ctx, teamUUIDString)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetUsersListWhoDontBelongToTheTeam Failed to get users list err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get users list",
			"err": err,
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":   "Got users list!",
		"users": userDomain.DemoVisibleUsers(userInfo.UserPostgresInfo.EmailID, dgraphUsers),
	})

}

func GetUsersListWhoDontBelongToTheProjectButBelongToTheTeam(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	projectUUIDString := chi.URLParam(r, "project_uuid")

	_, err := uuid.Parse(projectUUIDString)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetUsersListWhoDontBelongToTheProjectButBelongToTheTeam Failed to parse projectUUID string to uuid err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse projectUUID string to uuid",
			"err": err,
		})
		return
	}

	dgraphProject, err := projectBusiness.GetDgraphProjectInfoAndTeamAdminFlag(ctx, projectUUIDString, userInfo.UserDgraphInfo.Uid)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetUsersListWhoDontBelongToTheProjectButBelongToTheTeam Failed to get dgraph project info err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Couldn't load the people you can add to the project.",
			"err": err,
		})
		return
	}

	// Whoever manages the project's people (Work Access: its admins, its
	// team's admins) may see who could be added.
	standing, err := workAccess.Of(ctx, userInfo.UserDgraphInfo.Uuid, dgraphProject)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/GetUsersListWhoDontBelongToTheProjectButBelongToTheTeam couldn't read the caller's role err: %+v", err)
		helpers.WriteRetryLater(w, "Couldn't load the people you can add to the project.")
		return
	}
	if !standing.Can(workAccess.NeedManagePeople) {
		helpers.WriteForbidden(w, "Not Authorised")
		return
	}

	dgraphUsers, err := business.GetUsersListWhoDontBelongToTheProjectButBelongToTheTeam(ctx, dgraphProject.Team.Uuid, dgraphProject.Uuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetUsersListWhoDontBelongToTheProjectButBelongToTheTeam Failed to get users list err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get users list",
			"err": err,
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":   "Got users list!",
		"users": userDomain.DemoVisibleUsers(userInfo.UserPostgresInfo.EmailID, dgraphUsers),
	})

}

// GetBotKinds answers which kind each bot is (GET /user/botKinds), so a name
// carries "Agent" only when an AI is behind it.
func GetBotKinds(w http.ResponseWriter, r *http.Request) {
	kinds, err := business.BotKinds(r.Context())
	if err != nil {
		helpers.LogErrorWithContext(r.Context(), "controllers/GetBotKinds err: %+v", err)
		helpers.WriteRetryLater(w, "Something went wrong.")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": kinds})
}

func GetProfileByUserId(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userId := chi.URLParam(r, "user_id")

	// Nobody by that id is a 404, "Person not found", and a failed read a
	// 503: a DM with an unknown person said "Failed to get user info err"
	// (QA F-09), and an id that wasn't one answered nothing at all.
	const where = "controllers/GetProfileByUserId"
	personID, err := uuid.Parse(userId)
	if err != nil {
		helpers.WriteReadFailure(w, r, helpers.ErrNotFound, "person", where)
		return
	}

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	otherUserInfo, err := business.GetDgraphUserInfoByUUID(ctx, userId)

	if err != nil {
		helpers.WriteReadFailure(w, r, err, "person", where)
		return
	}
	userDomain.DevicesConnectedOf(ctx, otherUserInfo)
	// Which channels someone is in is theirs: another person's profile says
	// who they are, never where they talk (their private channels included).
	if !strings.EqualFold(otherUserInfo.Uuid, userInfo.UserDgraphInfo.Uuid) {
		otherUserInfo.Channels = nil
	}

	grpId := helpers.GetGroupingId(userInfo.UserDgraphInfo.Uuid, otherUserInfo.Uuid)

	notificationType, err := userChatNotificationBusiness.GetNotificationTypeByUserIdAndToUserId(ctx, userInfo.UserDgraphInfo.Uuid, grpId)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "person", where)
		return
	}

	if len(notificationType) > 0 {
		otherUserInfo.NotificationType = notificationType
	}

	otherUserInfo.CallActive = liveKitBusiness.IsCallActive(ctx, grpId)

	// The day they are back from the time off they are in now, and nothing
	// else of it, to a teammate in the app alone (AwayBackFor).
	var data any = otherUserInfo
	if back := notificationBusiness.AwayBackFor(ctx, &userInfo, personID); back != "" {
		data = struct {
			*dgraphStruct.DgraphUser
			AwayUntil string `json:"away_until"`
		}{otherUserInfo, back}
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success", "data": data})
}

func GetIfUserNameIsAvailable(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()

	var rawUserName adapter.InputUserNameValid

	err := json.NewDecoder(r.Body).Decode(&rawUserName)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetIfUserNameIsValid Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse the body of the req",
			"err": err,
		})
		return

	}

	exists, err := business.CheckIfUserExistByUserName(ctx, &rawUserName.Uname)

	if !exists || err != nil {
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
			"unameExist": false,
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"unameExist": true,
	})

}

//func Login(w http.ResponseWriter, r *http.Request) {
//	ctx := r.Context()
//	var userInfo models.User
//
//	err := json.NewDecoder(r.Body).Decode(&userInfo)
//	if err != nil {
//
//		helpers.LogErrorWithContext(ctx,
//			"controllers/user Failed to parse the body of the req err: %+v",
//			err)
//
//		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
//			"msg": "Failed to parse the body of the req",
//			"err": err,
//		})
//		return
//
//	}
//
//	dbUserInfo, tokenString, err := business.LoginUserByEmailID(userInfo.EmailID)
//
//	if err != nil {
//
//		helpers.LogErrorWithContext(ctx,
//			"controllers/user Failed to login err: %+v",
//			err)
//
//		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
//			"msg": "Failed to parse the body of the req",
//			"err": err,
//		})
//		return
//
//	}
//	currentTime := time.Now()
//	dgraphUser := dgraphStruct.DgraphUser{
//		Uuid:      dbUserInfo.Id.String(),
//		UserName:  dbUserInfo.UserName,
//		EmailID:   dbUserInfo.EmailID,
//		UpdatedAt: &currentTime,
//		CreatedAt: &dbUserInfo.CreatedAt,
//	}
//	_, err = business.CreateOrUpdateDgraphUser(ctx, &dgraphUser)
//
//	if err != nil {
//		helpers.LogErrorWithContext(ctx,
//			"controllers/UpdateUNameByEmailID Failed to create user in dgraph err: %+v",
//			err)
//
//		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
//			"msg": "Failed to create user in dgraph",
//			"err": err,
//		})
//		return
//	}
//
//	http.SetCookie(w, &http.Cookie{
//		Name:    "Authorization",
//		Value:   tokenString,
//		Expires: time.Now().Add(time.Hour),
//	})
//
//	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
//		"msg":         "successfully loggedIn !",
//		"tokenString": tokenString,
//	})
//}

func UploadFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// The body is capped at the workspace's upload limit before anything is
	// parsed, so no upload can push gigabytes through the parse or fill the
	// disk, and a file past it is answered 413 with the limit, which the web
	// shows as "File exceeds the 10 MB limit" (httpx.ReadUpload).
	file, fHeader, ok := httpx.ReadUpload(w, r, settingsBusiness.UploadLimitMB())
	if !ok {
		return
	}
	defer file.Close()

	jsonData := r.FormValue("jsonData")
	var uploadData adapter.AddOrRemoveAttachmentInput
	err := json.Unmarshal([]byte(jsonData), &uploadData)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UploadMedia Failed to parse json data err: %+v",
			err)

		er := errors.New("Failed to upload the file")
		helpers.ErrorJSON(w, er, http.StatusBadRequest)
		return
	}

	var objUUID uuid.UUID

	// A file is the file of the places it goes to, and is served to whoever
	// may see them: only someone who may write in every one of them may
	// upload it, decided before anything is stored.
	user, _ := ctx.Value(helpers.UserInfoContextKey).(models.UserInfo)
	if len(uploadData.ChannelUuids) == 0 && len(uploadData.ChatUuids) == 0 {
		place := fileAccessBusiness.Place{Kind: uploadData.SrcKey, ID: uploadData.SrcValue, People: uploadData.Participants}
		if !mayAddFileTo(ctx, w, user, place) {
			return
		}

		objUUID, err = business.UploadUserFile(ctx, file, fHeader.Size, fHeader.Filename, uploadData.SrcKey, uploadData.SrcValue)
	}

	if len(uploadData.ChannelUuids) > 0 || len(uploadData.ChatUuids) > 0 {
		for _, place := range placesSentTo(uploadData.ChannelUuids, uploadData.ChatUuids) {
			if !mayAddFileTo(ctx, w, user, place) {
				return
			}
		}

		objUUID, err = business.UploadUserFileToChannelsAndChats(ctx, file, fHeader.Size, fHeader.Filename, uploadData.ChannelUuids, uploadData.ChatUuids)

	}

	if err != nil || objUUID == uuid.Nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UploadMedia Failed to upload the file err: %+v",
			err)

		helpers.WriteUploadFailure(ctx, w, err, "The file couldn't be saved. Try again, and tell your admin if it keeps happening.")
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":         "successfully Uploaded !",
		"object_uuid": objUUID,
	})
}

func OAuthLogin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	provider := chi.URLParam(r, "oauth_provider")

	// Sanitize the redirect URI: only accept FE-host-anchored targets so a
	// crafted ?redirect_uri=https://attacker.com can't turn this endpoint
	// into an open redirector after a successful login.
	requested := strings.TrimSpace(r.URL.Query().Get("redirect_uri"))
	redirectURL := authService.FrontendBaseURL() + "/app"
	if requested != "" && authService.IsRedirectAllowed(requested) {
		redirectURL = requested
	}

	// Mint a single-use state token, stash the redirect target in Redis
	// keyed by the token. This is the standard OAuth/OIDC anti-CSRF
	// pattern; the IdP echoes the token back on /oauth_callback/{provider}
	// where we exchange it for the redirect URL we stored.
	state, err := authService.GenerateAndStoreSSOState(ctx, redirectURL)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/OAuthLogin state mint err: %+v", err)
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{
			"msg": "Failed to start sign-in",
		})
		return
	}

	url, err := business.OAuthLogin(ctx, state, provider)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to OAuth login URL",
			"err": err,
		})
		return
	}

	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

func LogOutUser(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()

	// Clear the cookies first, whatever happens below: this host's own, and
	// this server's from before they moved. Only this workspace's: it used to
	// expire every cookie the request carried, on FE_DOMAIN, which on a shared
	// zone signed the person out of the other workspaces too and deleted the
	// storefront's cookies.
	deviceId := authcookie.DeviceID(r)
	authcookie.ClearSession(w, r)

	if deviceId == "" {
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
			"msg": "Logged out (DeviceID not found, cookies cleared anyway)",
		})
		return
	}

	valUserInfo := ctx.Value(helpers.UserInfoContextKey)
	if valUserInfo == nil {
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "User already logged out, cookies cleared"})
		return
	}
	userInfo, ok := valUserInfo.(models.UserInfo)
	if !ok {
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Invalid user info, session cleared"})
		return
	}

	err := redisStore.Delete(ctx, registry.UserRefreshToken, []string{userInfo.UserPostgresInfo.Id.String(), deviceId})

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/LogOutUser Failed to remove refresh key in redis err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Couldn't sign you out. Try again.",
			"err": err,
		})
		return
	}

	err = userFCMtokenBusiness.DeleteByUserIdAndDeviceId(ctx, userInfo.UserPostgresInfo.Id.String(), deviceId)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/LogOutUser Failed to remove fcm token err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": " Failed to remove fcm token",
			"err": err,
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "successfully cleared server cookies !"})

}

func RefreshToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	// The session VerifyRefreshToken checked: this host's own cookies, or this
	// server's from before they moved, which this answer moves.
	presented := authcookie.RefreshToken(r)
	deviceId := authcookie.DeviceID(r)
	if presented == "" || deviceId == "" {
		helpers.WriteJSON(w, http.StatusUnauthorized, helpers.Envolope{
			"msg": "Not Authorised",
		})
		return
	}

	refreshTokenTTLDuration := registry.UserRefreshToken.TTL

	authExpiryTime := time.Now().Add(time.Minute * 6)
	authCookieExpiryTime := time.Now().Add(time.Minute * 5)
	refreshExpiryTime := time.Now().Add(refreshTokenTTLDuration)

	authTokenString, newRefreshTokenString, err := business.RotateRefreshToken(ctx, userInfo.UserPostgresInfo.Id.String(), deviceId,
		presented, authExpiryTime.Unix(), refreshExpiryTime.Unix())
	if errors.Is(err, business.ErrRefreshUnknown) || errors.Is(err, business.ErrRefreshReused) {
		if errors.Is(err, business.ErrRefreshReused) {
			helpers.LogWarnWithContext(ctx, "controllers/RefreshToken a rotated refresh token was used again; device signed out")
		}
		helpers.WriteJSON(w, http.StatusUnauthorized, helpers.Envolope{
			"msg": "Not Authorised",
		})
		return
	}

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/RefreshToken Failed generate new token err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed generate new token err",
			"err": err,
		})
		return
	}

	authcookie.SetSession(w, r, authcookie.Session{
		Access: authTokenString, AccessExpires: authCookieExpiryTime,
		Refresh: newRefreshTokenString, RefreshExpires: refreshExpiryTime,
		Device: deviceId,
	})

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{})

}

func OAuthCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	provider := chi.URLParam(r, "oauth_provider")
	state := r.FormValue("state")
	oauthCode := r.FormValue("code")

	// Defense-in-depth: a missing code means the IdP never authenticated
	// the user (consent denied, navigation accident). Send them back to
	// the login page rather than to a half-broken callback, saying which:
	// pressing Cancel at Google or GitHub comes back as error=access_denied,
	// and used to read as "your account is not authorized".
	if state == "" || oauthCode == "" {
		code, message := oauthFailed, oauthFailedMessage
		if r.FormValue("error") == "access_denied" {
			code, message = authService.SignInCancelled, authService.SignInCancelledMessage
		}
		http.Redirect(w, r, authService.SignInErrorURL(code, message), http.StatusFound)
		return
	}

	// Atomically consume the state — single-use, prevents CSRF and replay.
	// The redirectURL was stashed at /oauth_login time, so we never have to
	// trust whatever the IdP echoed back.
	redirectURL, err := authService.ConsumeSSOState(ctx, state)
	if err != nil {
		// The sign-in took longer than the state lives, or this callback was
		// opened twice (a back button, a second tab): start again.
		helpers.LogErrorWithContext(ctx,
			"controllers/OAuthCallback consume state err: %+v", err)
		http.Redirect(w, r, authService.SignInErrorURL(authService.SignInExpired, authService.SignInExpiredMessage), http.StatusFound)
		return
	}

	// Re-validate the redirect target — defensive against a corrupted Redis
	// entry. Falls back to /app on the FE base.
	if !authService.IsRedirectAllowed(redirectURL) {
		redirectURL = authService.FrontendBaseURL() + "/app"
	}

	emailID, uname, landing, err := business.OAuthCallback(ctx, oauthCode, provider)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/OAuthCallback Failed to get user email err: %+v",
			err)

		// Back to the sign-in page (not /app, which would only bounce there),
		// saying why in a code the page has words for: a full workspace, an
		// address to verify, an invitation that expired or none at all.
		code, message := oauthRefusal(err)
		http.Redirect(w, r, authService.SignInErrorURL(code, message), http.StatusFound)
		return
	}

	refreshTokenTTLDuration := registry.UserRefreshToken.TTL

	authExpiryTime := time.Now().Add(time.Minute * 6)
	authCookieExpiryTime := time.Now().Add(time.Minute * 5)
	refreshExpiryTime := time.Now().Add(refreshTokenTTLDuration)

	_, authTokenString, refreshTokenString, deviceId, err := business.LoginUserByEmailID(ctx, emailID, uname, authExpiryTime.Unix(), refreshExpiryTime.Unix())

	if err != nil || len(authTokenString) == 0 {
		helpers.LogErrorWithContext(ctx,
			"controllers/OAuthCallback could not start the session: %+v", err)
		// Back to the sign-in page, which says to try again. This used to go to
		// /app?error=login_failed, which the web app has no words for, so a
		// person admitted by Google or GitHub met a blank failure instead.
		http.Redirect(w, r, authService.SignInErrorURL(oauthFailed, oauthFailedMessage), http.StatusFound)
		return
	}
	authcookie.SetSession(w, r, authcookie.Session{
		Access: authTokenString, AccessExpires: authCookieExpiryTime,
		Refresh: refreshTokenString, RefreshExpires: refreshExpiryTime,
		Device: deviceId,
	})

	// Best-effort audit: record which provider this login came through.
	// "google" / "github" — the URL-param value is canonical. Before it, the
	// one thing a first sign-in decides: a member the directory provisioned
	// arrives now, and starts where a new member does.
	if user, err := userDomain.GetUserByEmailId(ctx, &emailID); err == nil && user != nil {
		if landing == uuid.Nil {
			landing = channelBusiness.FirstSignInLanding(ctx, user.Id)
		}
		_ = userDomain.RecordLoginMethod(ctx, user.Id, provider)
	}

	// Someone who has just joined opens on the channel they were put in,
	// with the message box ready, instead of an empty Home.
	http.Redirect(w, r, authService.LandingAfterSignIn(redirectURL, landing), http.StatusFound)

}

// oauthFailed is the sign-in page's code for a Google or GitHub sign-in that
// didn't finish: failed on either side. Cancelling at the provider and a
// sign-in that outlived its state have codes of their own
// (authService.SignInCancelled, SignInExpired). The page says to try again.
const (
	oauthFailed        = "oauth_failed"
	oauthFailedMessage = "Signing in with Google or GitHub didn't finish. Please try again."
)

// oauthRefusal is why a Google or GitHub sign-in was refused, as a code the
// sign-in page has words for (app/page.tsx in the web app), and those words
// for the URL. Four are the person's to act on, and each has its own code:
// an address the provider hasn't verified, one nobody invited, an invitation
// past its expiry, and a free workspace with no seat left. Anything else is a
// sign-in that didn't finish;
// its error is logged and never sent, since it can carry what the provider
// answered. All three used to arrive as "unauthorized", which the page reads
// as not invited. Pure.
func oauthRefusal(err error) (code, message string) {
	var seat *helpers.SeatLimitError
	switch {
	case errors.As(err, &seat):
		return "seat_limit", seat.Error()
	case errors.Is(err, business.ErrUnverifiedEmail):
		return "oauth_email_unverified", business.ErrUnverifiedEmail.Error()
	case errors.Is(err, business.ErrNotInvited):
		return "oauth_not_invited", business.ErrNotInvited.Error()
	case errors.Is(err, business.ErrInvitationExpired):
		return "invitation_expired", business.ErrInvitationExpired.Error()
	case errors.Is(err, business.ErrAddressNotASCII):
		return "address_unsupported", business.ErrAddressNotASCII.Error()
	}
	return oauthFailed, oauthFailedMessage
}

func UsersListNotBelongToChannelId(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}
	channelId := chi.URLParam(r, "channel_id")
	if channelId == "" {

		helpers.LogErrorWithContext(ctx,
			"controllers/UsersListNotBelongToChannelId Received empty channelID key in the req")

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Received empty channelID key in the req",
		})
		return

	}

	channelUUID, err := uuid.Parse(channelId)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UsersListNotBelongToChannelId Failed to parse channel string to uuid err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse channel string to uuid",
			"err": err,
		})
		return
	}

	// Who isn't in a channel is for the people who can read it: anyone else,
	// told who isn't in a private channel, would know who is.
	readable, err := channelBusiness.ReadableBy(ctx, userInfo.UserDgraphInfo.Uuid, channelUUID.String())
	if err == nil && !readable {
		err = helpers.ErrNotFound
	}
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "channel", "controllers/UsersListNotBelongToChannelId")
		return
	}

	usersList, err := business.UsersListNotExistInGivenChannel(ctx, channelUUID.String())
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UsersListNotBelongToChannelId Failed to get users list err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get users list",
			"err": err,
		})
		return

	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":   "Got the users list!",
		"users": userDomain.DemoVisibleUsers(userInfo.UserPostgresInfo.EmailID, usersList),
	})
}

func GetUserRecordingsList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	queryParams := r.URL.Query()
	startDate := queryParams.Get("startDate")
	endDate := queryParams.Get("endDate")

	page := helpers.PageParam(r.URL.Query(), 20, 100)
	pageIndex, pageSize := page.Index, page.Size

	recordingsPagination, err := business.GetUserRecordingsList(ctx, userInfo.UserDgraphInfo.Uid, startDate, endDate, pageIndex, pageSize)

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetUserRecordingsList Failed to get users recording list err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get users recording list",
			"err": err,
		})
		return

	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success", "data": recordingsPagination})

}

func AllUsersList(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	// A picker that searches on the server (the goal owner's) asks for the
	// people matching q, at most limit (20 by default, 50 at most); the
	// @mention picker, asking for neither, gets the whole list it searches.
	query := r.URL.Query()
	var usersList []*dgraphStruct.DgraphUser
	var err error
	if query.Has("q") || query.Has("limit") {
		usersList, err = business.PickerPeople(ctx, query.Get("q"), helpers.SizeParam(query, "limit", 20, 50))
	} else {
		usersList, err = business.GetDgraphAllUsersList(ctx)
	}
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/AllUsersList Failed to get users list err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get users list",
			"err": err,
		})
		return

	}

	// This list feeds the global @mention typeahead. Among bot principals it
	// includes ONLY the shared AI coworker bot (gated on the coworker feature
	// being on, so there is never a dangling "@AI" that can't respond). Per-AGENT
	// bots are deliberately excluded here: an agent is a channel teammate, so it
	// is surfaced only in the @mention typeahead of channels it has been added to
	// (see the channel mention-agents endpoint), not globally. Human users are
	// unaffected.
	coworkerOn := false
	if s, serr := aiModels.GetSettings(ctx); serr == nil && s != nil && s.Enabled && s.CoworkerEnabled {
		coworkerOn = true
	}
	sharedBotUUID := ""
	if bot := business.GetAutomationBot(ctx); bot != nil {
		sharedBotUUID = bot.UUID
	}
	filtered := usersList[:0]
	for _, u := range usersList {
		if u == nil {
			continue
		}
		if u.IsBot {
			// Keep only the shared coworker bot, and only when coworker is on.
			if coworkerOn && u.Uuid == sharedBotUUID {
				filtered = append(filtered, u)
			}
			continue
		}
		filtered = append(filtered, u)
	}
	// On the public demo the visitor sees only the demo's own people
	// (helpers.DemoListsPerson); everywhere else this is the list as it is.
	usersList = userDomain.DemoVisibleUsers(userInfo.UserPostgresInfo.EmailID, filtered)

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":   "Got the all users list!",
		"users": usersList,
	})
}

func GetPublicFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	objectUUIDString := chi.URLParam(r, "obj_uuid")
	if objectUUIDString == "" {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetPublicFile Received empty object uuid in the req")

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Received empty object uuid in the req",
		})
		return

	}

	attachmentPostgresInfo, err := attachmentBusiness.GetAttachmentByObjUUID(ctx, objectUUIDString, postgressStruct.ATTACHMENT_SRC_PUBLIC)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetPublicFile Failed to get attachmentInfo from postgres err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get attachmentInfo",
			"err": err,
		})
		return
	}

	if attachmentPostgresInfo.SrcKey != postgressStruct.ATTACHMENT_SRC_PUBLIC {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
			"msg": "Not Authorised",
			"err": err,
		})
		return
	}

	url, err := business.GetFileURLByObjectName(ctx, attachmentPostgresInfo.ObjKey)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetPublicFile Failed to get url err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse the body of the req",
			"err": err,
		})
		return

	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg": "Got the url!",
		"url": url,
	})

}

// GetGroupChatFile answers the address of a group conversation's file, for
// the people in it.
func GetGroupChatFile(w http.ResponseWriter, r *http.Request) {
	serveFileOf(w, r, fileAccessBusiness.Place{Kind: postgressStruct.ATTACHMENT_SRC_GRP_CHAT, ID: chi.URLParam(r, "grp_id")}, false)
}

// GetDocFile answers the address of a doc's file, for whoever may read the
// doc. A deleted doc's files go with it: 410 to someone it was shared with,
// 404 to anyone else.
func GetDocFile(w http.ResponseWriter, r *http.Request) {
	serveFileOf(w, r, fileAccessBusiness.Place{Kind: postgressStruct.ATTACHMENT_SRC_DOC, ID: chi.URLParam(r, "doc_uuid")}, false)
}

// GetDocAttachment is GetDocFile for a picture in a doc: a redirect to it.
func GetDocAttachment(w http.ResponseWriter, r *http.Request) {
	serveFileOf(w, r, fileAccessBusiness.Place{Kind: postgressStruct.ATTACHMENT_SRC_DOC, ID: chi.URLParam(r, "doc_uuid")}, true)
}

// GetTableFile serves a table's file (its files cells') to whoever may read
// the table's rows.
func GetTableFile(w http.ResponseWriter, r *http.Request) {
	serveFileOf(w, r, fileAccessBusiness.Place{Kind: postgressStruct.ATTACHMENT_SRC_TABLE, ID: chi.URLParam(r, "id")}, false)
}

// GetBoardAttachment serves a picture on a board to whoever may read the
// board: a redirect to it.
func GetBoardAttachment(w http.ResponseWriter, r *http.Request) {
	serveFileOf(w, r, fileAccessBusiness.Place{Kind: postgressStruct.ATTACHMENT_SRC_BOARD, ID: chi.URLParam(r, "board_uuid")}, true)
}

// GetChatFile answers the address of a direct conversation's file, for the two
// people in it. The route names the other person; the conversation is named
// by both (GetGroupingId).
func GetChatFile(w http.ResponseWriter, r *http.Request) {
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}
	grpID := helpers.GetGroupingId(chi.URLParam(r, "chat_uuid"), userInfo.UserDgraphInfo.Uuid)
	serveFileOf(w, r, fileAccessBusiness.Place{Kind: postgressStruct.ATTACHMENT_SRC_CHAT, ID: grpID}, false)
}

func GetAllUserEmojiStatusList(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	userDgraphInfo, err := business.GetAllUserEmojiStatusList(ctx, userInfo.UserDgraphInfo.Uuid)

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetAllUserEmojiStatusList Failed to get user's status list err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get user's status list",
			"err": err,
		})
		return

	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success", "data": userDgraphInfo.StatusEmoji})

}

// ClearUserEmojiStatus ends every status of the caller's in force. It read the
// status from the profile cached at sign-in, so it said "No status to clear"
// beside a status set since, and it answered success with no body.
func ClearUserEmojiStatus(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	if err := business.ClearUserEmojiStatus(ctx, userInfo.UserDgraphInfo.Uuid); err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/ClearUserEmojiStatus Failed to clear user's status err: %+v",
			err)
		helpers.WriteRetryLater(w, "Your status couldn't be cleared.")
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "status cleared",
		"status": "success",
	})
}

func UpdateUserEmojiStatus(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var userInputStatus adapter.UserEmojiStatusInput

	err := json.NewDecoder(r.Body).Decode(&userInputStatus)
	if err != nil {

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse the body of the req",
			"err": err,
		})
		return

	}

	err = business.UpdateUserEmojiStatus(ctx, &userInfo.UserDgraphInfo, &userInputStatus)

	// What the rule refuses says why (a 400); a store that didn't answer is a
	// 503 the app offers to try again.
	var refused *business.StatusRefused
	if errors.As(err, &refused) {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": refused.Error()})
		return
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserEmojiStatus Failed to update user status err: %+v",
			err)
		helpers.WriteRetryLater(w, "Your status couldn't be saved.")
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "status updated",
		"status": "success",
	})

}

func GetGrpChatRecordingURL(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	grpIdString := chi.URLParam(r, "grp_id")
	if grpIdString == "" {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetGrpChatRecordingURL Received empty group chat uuid in the req")

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Received empty group chat uuid in the req",
		})
		return

	}

	egressIdString := chi.URLParam(r, "egress_id")
	if egressIdString == "" {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetGrpChatRecordingURL Received empty egressId in the req")

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Received empty egress id in the req",
		})
		return

	}

	dgraphRecording, err := recordingDomain.GetDmRecordingForPlay(ctx, egressIdString, userInfo.UserDgraphInfo.Uid)
	if errors.Is(err, recordingDomain.ErrNotFound) {
		dgraphRecording = nil
	} else if err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/GetDmRecordingForPlay err: %+v", err)
		helpers.WriteRetryLater(w, httpx.RecordingUnavailable)
		return
	}
	if code := chatRecordingAccess(dgraphRecording, grpIdString); code != 0 {
		httpx.WriteRecordingRefusal(w, code)
		return
	}

	httpx.WriteRecordingURL(w, r, dgraphRecording, grpIdString, userInfo.UserDgraphInfo.Uid, egressIdString)
}

func GetChatRecordingURL(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	chatUUIDString := chi.URLParam(r, "chat_uuid")
	if chatUUIDString == "" {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetChatRecordingURL Received empty chat uuid in the req")

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Received empty chat uuid in the req",
		})
		return

	}

	egressIdString := chi.URLParam(r, "egress_id")
	if egressIdString == "" {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetChatRecordingURL Received empty egressId in the req")

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Received empty egress id in the req",
		})
		return

	}

	grpId := helpers.GetGroupingId(chatUUIDString, userInfo.UserDgraphInfo.Uuid)

	dgraphRecording, err := recordingDomain.GetDmRecordingForPlay(ctx, egressIdString, userInfo.UserDgraphInfo.Uid)
	if errors.Is(err, recordingDomain.ErrNotFound) {
		dgraphRecording = nil
	} else if err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/GetDmRecordingForPlay err: %+v", err)
		helpers.WriteRetryLater(w, httpx.RecordingUnavailable)
		return
	}
	if code := chatRecordingAccess(dgraphRecording, grpId); code != 0 {
		httpx.WriteRecordingRefusal(w, code)
		return
	}

	httpx.WriteRecordingURL(w, r, dgraphRecording, grpId, userInfo.UserDgraphInfo.Uid, egressIdString)
}

func GetChannelRecordingURL(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	channelUUIDString := chi.URLParam(r, "channel_uuid")
	if channelUUIDString == "" {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetChannelRecordingURL Received empty channel uuid in the req")

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Received empty channel uuid in the req",
		})
		return

	}

	egressIdString := chi.URLParam(r, "egress_id")
	if egressIdString == "" {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetChannelRecordingURL Received empty egressId in the req")

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Received empty egress id in the req",
		})
		return

	}

	dgraphRecording, err := recordingDomain.GetChannelRecordingForPlay(ctx, egressIdString, userInfo.UserDgraphInfo.Uid)
	if errors.Is(err, recordingDomain.ErrNotFound) {
		dgraphRecording = nil
	} else if err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/GetChannelRecordingForPlay err: %+v", err)
		helpers.WriteRetryLater(w, httpx.RecordingUnavailable)
		return
	}
	if code := channelRecordingAccess(dgraphRecording, channelUUIDString); code != 0 {
		httpx.WriteRecordingRefusal(w, code)
		return
	}

	httpx.WriteRecordingURL(w, r, dgraphRecording, channelUUIDString, userInfo.UserDgraphInfo.Uid, egressIdString)
}

// channelRecordingAccess is whether a recording opened by a channel's route
// may be played: 0 when it may, else 404, the one answer for a recording
// there isn't, a DM's or a group's (that used to dereference a nil channel
// and answer 500), another channel's, or one in a channel the asker isn't in.
// Whoever can't see a recording learns nothing of whether its id exists
// (V-1126). Pure.
func channelRecordingAccess(rec *dgraphStruct.DgraphRecording, channelUUID string) int {
	if rec == nil || rec.Channel == nil || !rec.ReaderIsIn(channelUUID) {
		return http.StatusNotFound
	}
	return 0
}

// chatRecordingAccess is channelRecordingAccess for a DM's or a group's
// route: 404 for a recording there isn't, a channel's, another
// conversation's, or one in a conversation the asker isn't in. Pure.
func chatRecordingAccess(rec *dgraphStruct.DgraphRecording, groupingID string) int {
	if rec == nil || rec.Dm == nil || !rec.ReaderIsIn(groupingID) {
		return http.StatusNotFound
	}
	return 0
}

// GetChannelFile answers the address of a channel's file, for whoever may
// read the channel.
func GetChannelFile(w http.ResponseWriter, r *http.Request) {
	serveFileOf(w, r, fileAccessBusiness.Place{Kind: postgressStruct.ATTACHMENT_SRC_CHANNEL, ID: chi.URLParam(r, "channel_uuid")}, false)
}

func FwdUserMessage(w http.ResponseWriter, r *http.Request) {

	ctx := r.Context()

	var userFwdMsgRawInfo adapter.UserFwdMsgInput
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	err := json.NewDecoder(r.Body).Decode(&userFwdMsgRawInfo)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/FwdUserMessage Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"status": "failed",
		})
		return
	}

	if len(userFwdMsgRawInfo.FwdTo) == 0 {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Fwd list is empty",
		})
		return
	}
	// A forward writes to every place it names in one request (DG4's probe:
	// 5.7 s at 1,000), so it names at most sendBusiness.MaxForwardPlaces, and
	// a longer list is refused in words with the limit, before anything is read.
	if len(userFwdMsgRawInfo.FwdTo) > sendBusiness.MaxForwardPlaces {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":   sendBusiness.TooManyForwardPlaces,
			"limit": sendBusiness.MaxForwardPlaces,
		})
		return
	}

	var userDgraphPost *dgraphStruct.DgraphPost

	var userDgraphChat *dgraphStruct.DgraphChat

	if userFwdMsgRawInfo.ChannelUuid != "" {
		channelDgraph, err := channelBusiness.GetBasicChannelAndPostInfoByUUID(ctx, userFwdMsgRawInfo.ChannelUuid, userFwdMsgRawInfo.PostUuid, userInfo.UserDgraphInfo.Uid)

		if err != nil {
			helpers.LogErrorWithContext(ctx,
				"controllers/FwdUserMessage failed to forward message err: %+v",
				err)

			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
				"msg": "Failed to forward message",
				"err": err,
			})
			return
		}

		if channelDgraph.IsMember == 0 || len(channelDgraph.Posts) == 0 {

			helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
				"msg": "Not authorised",
			})
			return
		}

		userDgraphPost = channelDgraph.Posts[0]
		// A forward shows the message it carries, so a deleted one isn't
		// forwarded: its text stays in the graph after the delete.
		if helpers.IsSoftDeleted(userDgraphPost.DeletedAt) {
			helpers.WriteNotFound(w, "That message was deleted, so it can't be forwarded.")
			return
		}
	}

	if userFwdMsgRawInfo.ChatUuid != "" {

		userDgraphChat, err = chatBusiness.GetDgraphChatBasicByUUID(ctx, userFwdMsgRawInfo.ChatUuid, userInfo.UserDgraphInfo.Uid)

		if err != nil {
			helpers.LogErrorWithContext(ctx,
				"controllers/FwdUserMessage Failed to get chat info err: %+v",
				err)

			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
				"msg": "Failed to get chat info req",
				"err": err,
			})
			return
		}

		// Verify the user is a member of the DM that contains this chat
		if userDgraphChat.DM == nil || userDgraphChat.DM.ParticipantIsMember == 0 {
			helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
				"msg": "Not authorised to forward this message",
			})
			return
		}
		if helpers.IsSoftDeleted(userDgraphChat.DeletedAt) {
			helpers.WriteNotFound(w, "That message was deleted, so it can't be forwarded.")
			return
		}
	}

	// Every destination is checked, then written from what was checked: a
	// channel by its graph uid (its uuid and name come from the channel), a
	// group by its grouping id (its node from the group), a person by their
	// uuid (their node and name from them). The other ids a request carries
	// used to be written as they came, so a check on one id and a write to
	// another, or a channel uuid with no uid to check at all, put a forward
	// into a channel or conversation the sender isn't in.
	// The groups and people are read at once (chatBusiness.StandingsOf), not
	// one trip each.
	var grpIDs, personUUIDs []string
	for _, t := range userFwdMsgRawInfo.FwdTo {
		switch {
		case t.ChannelDgraphUid != "" || t.ChannelUuid != "":
		case t.GrpId != "":
			grpIDs = append(grpIDs, t.GrpId)
		case t.UserUuid != "":
			personUUIDs = append(personUUIDs, t.UserUuid)
		}
	}
	standings, errStandings := chatBusiness.StandingsOf(ctx, userInfo.UserDgraphInfo.Uid, grpIDs, personUUIDs)
	if errStandings != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/FwdUserMessage Failed to read the places to forward to err: %+v",
			errStandings)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Couldn't check the places to forward to. Try again.",
		})
		return
	}
	var channelDgraphUIDs []string
	for i := range userFwdMsgRawInfo.FwdTo {
		t := &userFwdMsgRawInfo.FwdTo[i]
		switch {
		case t.ChannelDgraphUid != "" || t.ChannelUuid != "":
			if t.ChannelDgraphUid == "" {
				helpers.WriteBadRequest(w, "A channel to forward to needs its id")
				return
			}
			t.GrpId, t.UserUuid = "", ""
			channelDgraphUIDs = append(channelDgraphUIDs, t.ChannelDgraphUid)
		case t.GrpId != "":
			grpDmInfo := standings.Groups[t.GrpId]
			if grpDmInfo == nil || grpDmInfo.ParticipantIsMember == 0 {
				helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
					"msg": "Not authorised to forward to this group",
				})
				return
			}
			t.GrpDgraphUid, t.UserUuid = grpDmInfo.Uid, ""
		case t.UserUuid != "":
			to := standings.People[t.UserUuid]
			if to == nil {
				helpers.WriteBadRequest(w, "There's no such person to forward to")
				return
			}
			// The rule a direct message is sent by (business/Send).
			if rj := sendBusiness.MayMessage(to); rj != nil {
				helpers.WriteJSON(w, rj.Status, helpers.Envolope{"msg": rj.Msg})
				return
			}
			t.UserDgraphUid, t.UserName, t.UserProfileKey = to.Uid, to.UserName, ""
			if to.ProfileKey != nil {
				t.UserProfileKey = *to.ProfileKey
			}
		default:
			helpers.WriteBadRequest(w, "Each place to forward to needs its id")
			return
		}
	}

	// get mentions
	mentions, err := helpers.GetMentions(userFwdMsgRawInfo.HtmlText)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/FwdUserMessage Failed to get post mentions err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get post mentions",
			"err": err,
		})
		return
	}
	// validate mentions (will be sent via FE)

	mentionsDgraphUsersList, err := business.GetDgraphUserInfoByUUIDs(ctx, mentions)

	if len(mentionsDgraphUsersList) != len(mentions) {

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Got unregistered users in mentions",
			"err": err,
		})
		return
	}

	if len(channelDgraphUIDs) > 0 {

		dgraphChannelList, err := channelBusiness.GetChannelListWithMemberFlag(ctx, userInfo.UserDgraphInfo.Uid, channelDgraphUIDs)

		if err != nil {
			helpers.LogErrorWithContext(ctx,
				"controllers/FwdUserMessage failed to get channel into err: %+v",
				err)

			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
				"msg": "Failed to forward message",
				"err": err,
			})
			return
		}

		byUID := make(map[string]*dgraphStruct.DgraphChannel, len(dgraphChannelList))
		for _, ch := range dgraphChannelList {
			byUID[ch.Uid] = ch
		}
		for i := range userFwdMsgRawInfo.FwdTo {
			t := &userFwdMsgRawInfo.FwdTo[i]
			if t.ChannelDgraphUid == "" {
				continue
			}
			ch := byUID[t.ChannelDgraphUid]
			if ch == nil || ch.IsMember == 0 {
				helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
					"msg": "User is not member of channel",
				})
				return
			}
			// The rule a post is written by (business/Send): not an archived
			// channel, and in an announcement channel only its admins.
			if rj := sendBusiness.MayPostIn(ch); rj != nil {
				helpers.WriteJSON(w, rj.Status, helpers.Envolope{"msg": rj.Msg})
				return
			}
			t.ChannelUuid, t.ChannelName = ch.Uuid, ch.Name
		}
	}

	// The server's own messages (a system line, a call's post) aren't forwarded:
	// a call's card belongs to its conversation (calls CALLS-3b).
	if userDgraphPost.ServerWritten() || userDgraphChat.ServerWritten() {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "This message can't be forwarded."})
		return
	}
	// Once per person, message and the id the app gave this forward, as a
	// message's send is (business/Send Once): Send again after an answer that
	// was lost (it went; the app never heard) forwards nothing more, and one
	// sent again while the first is still going is told so.
	_, err = sendBusiness.Once(ctx, userInfo.UserDgraphInfo.Uuid, sendBusiness.ForwardOnce(userDgraphPost, userDgraphChat), userFwdMsgRawInfo.ClientMsgID, func() (struct{}, error) {
		return struct{}{}, bulkPostAndChatbusiness.BulkPostAndChatForward(ctx, &userInfo.UserDgraphInfo, &userFwdMsgRawInfo, mentionsDgraphUsersList, userDgraphPost, userDgraphChat)
	})
	if rj, ok := sendBusiness.AsRejection(err); ok {
		helpers.WriteJSON(w, rj.Status, helpers.Envolope{"msg": rj.Msg})
		return
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/FwdUserMessage failed to forward message err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to forward message",
			"err": err,
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Forwarded messaage",
		"status": "success",
	})

}

// GetProjectFile answers the address of a project's file, for its members and
// admins.
func GetProjectFile(w http.ResponseWriter, r *http.Request) {
	serveFileOf(w, r, fileAccessBusiness.Place{Kind: postgressStruct.ATTACHMENT_SRC_PROJECT, ID: chi.URLParam(r, "project_uuid")}, false)
}

func GetAllUsersList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	q := r.URL.Query()
	page := helpers.PageParam(q, 20, 100)
	// Searched (q: a name or an address) and narrowed to admins or members
	// (is_admin) here, and counted (total), so the admin's list need not walk
	// every page to find someone.
	filter := userDomain.MembersFilter{Q: q.Get("q")}
	if v := q.Get("is_admin"); v == "true" || v == "false" {
		admins := v == "true"
		filter.Admins = &admins
	}
	dgraphUsers, hasMore, total, err := business.ListMembers(ctx, page, filter)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetAllUsersList Failed to get users list err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get users list",
			"err": err,
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":      "Got users list",
		"data":     dgraphUsers,
		"has_more": hasMore,
		"total":    total,
	})
}

func UpdateUserStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var userStatusInfo adapter.InputUserStatus
	err := json.NewDecoder(r.Body).Decode(&userStatusInfo)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserProfile Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse the body of the req",
			"err": err,
		})
		return
	}

	var userStatus string

	switch userStatusInfo.Status {

	case dgraphStruct.USER_OPT_STATUS_OFFLINE:
		userStatus = dgraphStruct.USER_OPT_STATUS_OFFLINE
	case dgraphStruct.USER_OPT_STATUS_ONLINE:
		userStatus = dgraphStruct.USER_OPT_STATUS_ONLINE
	}

	if len(userStatus) == 0 {
		// The caller's mistake, not a session problem: a 401 here would read
		// to the web app as "sign in again".
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Status must be online or offline",
		})
		return
	}

	err = business.UpdateUserStatusInDgraph(ctx, userStatus, userInfo.UserDgraphInfo.Uuid)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserProfile Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse the body of the req",
			"err": err,
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Updated user's status",
		"status": "success",
	})

}

func UpdateUserProfile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}
	var userRawInfo adapter.InputEditUserProfile

	err := json.NewDecoder(r.Body).Decode(&userRawInfo)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserProfile Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"err":    err,
			"status": "failed",
		})
		return
	}

	// Names: refused only when they change and break the rule. The rule this
	// replaced allowed ASCII letters, digits, hyphens and spaces under 25
	// bytes, so José, O'Brien, priya.raman and most names sign-up or an
	// identity provider gave could never be saved, even to change a job title.
	saved := userInfo.UserDgraphInfo
	for _, name := range []struct{ label, sent, saved string }{
		{"Display name", userRawInfo.UserName, saved.UserName},
		{"Full name", userRawInfo.UserFullName, saved.UserFullName},
	} {
		if problem := changedNameProblem(name.label, name.sent, name.saved); problem != "" {
			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
				"msg":    problem,
				"status": "failed",
			})
			return
		}
	}

	// The handle has its own rule, and is unique: checked only when it is
	// sent, and only when it changes.
	if userRawInfo.Handle != nil {
		if _, err := business.ChangeHandle(ctx, userInfo.UserPostgresInfo.Id, *userRawInfo.Handle); err != nil {
			var refusal *business.HandleRefusal
			if errors.As(err, &refusal) {
				status := http.StatusBadRequest
				if refusal.Taken {
					status = http.StatusConflict
				}
				helpers.WriteJSON(w, status, helpers.Envolope{
					"msg":    refusal.Msg,
					"status": "failed",
				})
				return
			}
			helpers.LogErrorWithContext(ctx, "controllers/UpdateUserProfile Failed to change the handle err: %+v", err)
			helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{
				"msg":    "Couldn't change your handle. Try again in a moment.",
				"status": "failed",
			})
			return
		}
	}

	currentTime := time.Now()
	// err = business.UpdateUNameByEmailID(userInfo.UserPostgresInfo.EmailID, userRawInfo.UserName, currentTime)

	// if err != nil {

	// 	helpers.LogErrorWithContext(ctx,
	// 		"controllers/UpdateUserProfile Failed to update user name err: %+v", //'/
	// 		err)

	// 	helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
	// 		"msg":    "Failed to update user name",
	// 		"err":    err,
	// 		"status": "failed",
	// 	})
	// 	return

	// }
	// An empty name keeps the one saved: written empty, it would blank the
	// name in search too.
	// Kept in NFC (helpers.NormalizePersonName), as sign-up keeps them.
	if name := helpers.NormalizePersonName(userRawInfo.UserName); name != "" {
		userInfo.UserDgraphInfo.UserName = name
	}
	userInfo.UserDgraphInfo.Hobbies = userRawInfo.Hobbies
	userInfo.UserDgraphInfo.Title = userRawInfo.Title
	if name := helpers.NormalizePersonName(userRawInfo.UserFullName); name != "" {
		userInfo.UserDgraphInfo.UserFullName = name
	}
	userInfo.UserDgraphInfo.Uuid = userInfo.UserPostgresInfo.Id.String()
	userInfo.UserDgraphInfo.ProfileKey = &userRawInfo.ProfilePicKey
	userInfo.UserDgraphInfo.CreatedAt = &userInfo.UserPostgresInfo.CreatedAt
	userInfo.UserDgraphInfo.UpdatedAt = &currentTime
	userInfo.UserDgraphInfo.EmailID = userInfo.UserPostgresInfo.EmailID
	userInfo.UserDgraphInfo.AppLang = userRawInfo.AppLang
	userInfo.UserDgraphInfo.Status = userRawInfo.Status

	// if len(userInfo.UserPostgresInfo.UserName) != 0 {
	// 	userDgraphInfo, errTemp := domain.GetDgraphUserInfoByUUID(ctx, userInfo.UserPostgresInfo.Id.String())

	// 	err = errTemp
	// 	if err != nil {
	// 		helpers.LogErrorWithContext(ctx,
	// 			"controllers/UpdateUserProfile Failed to user info in dgraph err: %+v",
	// 			err)

	// 		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
	// 			"msg":    "Failed to user info in dgraph err",
	// 			"err":    err,
	// 			"status": "failed",
	// 		})
	// 		return
	// 	}
	// 	userInfo.UserDgraphInfo.Status = userDgraphInfo.Status
	// }

	if len(userInfo.UserDgraphInfo.Status) == 0 {
		userInfo.UserDgraphInfo.Status = dgraphStruct.USER_OPT_STATUS_ONLINE
	}

	// The form sends every field, so a job title or hobbies sent empty is the
	// person clearing it (SaveProfile), never a field left out.
	err = business.SaveProfile(ctx, &userInfo.UserDgraphInfo)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserProfile Failed to create user in dgraph err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Couldn't save your profile. Try again.",
			"err":    err,
			"status": "failed",
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Updated user",
		"status": "success",
	})
}

func UpdateUserTheme(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}
	var themeInput adapter.InputUserTheme

	err := json.NewDecoder(r.Body).Decode(&themeInput)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserTheme Failed to parse the body of the req err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"err":    err,
			"status": "failed",
		})
		return
	}

	err = business.UpdateUserTheme(ctx, userInfo.UserDgraphInfo.Uuid, themeInput.ThemeColor, themeInput.ThemeMode)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserTheme Failed to update user theme err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to update user theme",
			"status": "failed",
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Updated user theme",
		"status": "success",
	})
}

func GetUserPosts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	page := helpers.PageParam(r.URL.Query(), 20, 100)
	pageIndex, pageSize := page.Index, page.Size

	dgraphUser, err := business.GetUsersPosts(ctx, userInfo.UserDgraphInfo.Uuid, userInfo.UserDgraphInfo.Uid, pageIndex, pageSize)

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetUserPosts Failed to get users post err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to get users post",
			"status": "failed",
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"data":   dgraphUser,
		"status": "success",
	})

}

func UpdateUserFCMToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	deviceId := ctx.Value(helpers.DeviceIdContextKey).(string)

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var userFCMToken adapter.InputUserFCMToken

	err := json.NewDecoder(r.Body).Decode(&userFCMToken)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserFCMToken Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"status": "failed",
		})
		return
	}

	err = userFCMtokenBusiness.CreateOrUpdateUserFCMToken(ctx, userInfo.UserDgraphInfo.Uuid, deviceId, userFCMToken.FCMToken)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserFCMToken Failed to create/update user's fcm token err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to create/update user's fcm token",
			"status": "failed",
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Updated user's token",
		"status": "success",
	})
}

func UpdateUserGroupChatNotification(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var userNotificationStatus adapter.InputUserGroupChatNotification

	err := json.NewDecoder(r.Body).Decode(&userNotificationStatus)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserGroupChatNotification Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"status": "failed",
		})
		return
	}

	dgraphDm, err := chatBusiness.GetDgraphDmBasicInfoFromDgraph(ctx, userInfo.UserDgraphInfo.Uid, userNotificationStatus.GrpId)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserGroupChatNotification failed to get group dm info err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "failed to get group dm info",
			"err": err,
		})

		return
	}

	if err != nil || dgraphDm.ParticipantIsMember == 0 {

		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
			"msg": "Not Authorised",
		})
		return
	}

	if userNotificationStatus.NotificationType != postgressStruct.NOTIFICATION_TYPE_ALL && userNotificationStatus.NotificationType != postgressStruct.NOTIFICATION_TYPE_MENTION && userNotificationStatus.NotificationType != postgressStruct.NOTIFICATION_TYPE_BLOCK {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChatNotification Invalid notification status err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Invalid notification status",
			"status": "failed",
		})
		return
	}

	err = userChatNotificationBusiness.UpdateChatNotificationType(ctx, userInfo.UserDgraphInfo.Uuid, userNotificationStatus.GrpId, userNotificationStatus.NotificationType)

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChatNotification Failed to update user's chat notification err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to update user's chat notification",
			"status": "failed",
		})
		return
	}
}

func UpdateUserChatNotification(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var userNotificationStatus adapter.InputUserChatNotification

	err := json.NewDecoder(r.Body).Decode(&userNotificationStatus)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChatNotification Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"status": "failed",
		})
		return
	}

	toUserId, err := uuid.Parse(userNotificationStatus.ToUserUuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChatNotification failed to parse toUserId err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "failed to parse toUserId",
			"err": err,
		})

		return
	}

	toUserInfo, err := business.GetUserByUUID(ctx, toUserId)
	if err != nil || toUserInfo == nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChatNotification Invalid userID err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Invalid userID",
			"status": "failed",
		})
		return
	}

	if userNotificationStatus.NotificationType != postgressStruct.NOTIFICATION_TYPE_ALL && userNotificationStatus.NotificationType != postgressStruct.NOTIFICATION_TYPE_MENTION && userNotificationStatus.NotificationType != postgressStruct.NOTIFICATION_TYPE_BLOCK {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChatNotification Invalid notification status err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Invalid notification status",
			"status": "failed",
		})
		return
	}

	grpId := helpers.GetGroupingId(userInfo.UserDgraphInfo.Uuid, userNotificationStatus.ToUserUuid)
	err = userChatNotificationBusiness.UpdateChatNotificationType(ctx, userInfo.UserDgraphInfo.Uuid, grpId, userNotificationStatus.NotificationType)

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChatNotification Failed to update user's chat notification err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to update user's chat notification",
			"status": "failed",
		})
		return
	}
}

func DeactivateUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var inputUserInfoRaw adapter.InputUserUUID

	err := json.NewDecoder(r.Body).Decode(&inputUserInfoRaw)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/DeactivateUser Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"status": "failed",
		})
		return
	}

	inputUserUUID, err := uuid.Parse(inputUserInfoRaw.UserUuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/DeactivateUser Failed to parse userUUID err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse userUUID in req",
			"err": err,
		})
		return
	}

	if userInfo.UserPostgresInfo.Id == inputUserUUID {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to block self",
		})
		return
	}

	err = business.DeactivateUser(ctx, inputUserUUID)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/DeactivateUser Failed to block user err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to block user",
		})
		return
	}

	adminAuditBusiness.Record(r, "member.deactivated", adminAuditBusiness.CategorySecurity,
		"Switched a member's account off", map[string]interface{}{"user_uuid": inputUserInfoRaw.UserUuid})
	helpers.GoSafeNamed("userFCMtokenBusiness.DeleteByUserId", func() { userFCMtokenBusiness.DeleteByUserId(inputUserInfoRaw.UserUuid) })

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Blocked user",
		"status": "success",
	})

}

func CreateAdmin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var inputUserInfoRaw adapter.InputUserUUID

	err := json.NewDecoder(r.Body).Decode(&inputUserInfoRaw)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/CreateAdmin Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"status": "failed",
		})
		return
	}

	_, err = uuid.Parse(inputUserInfoRaw.UserUuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/CreateAdmin Failed to parse userUUID err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse userUUID in req",
			"err": err,
		})
		return
	}

	userDgraphInfo, err := business.GetDgraphUserInfoByUUID(ctx, inputUserInfoRaw.UserUuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/CreateAdmin Failed to get userDgraph info err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get userDgraph info",
			"err": err,
		})
		return
	}

	// Someone deactivated is answered 409 and someone from outside or a bot
	// 400, in words that say why (principalBusiness.MayBeGiven).
	if err = business.MakeAdmin(ctx, userDgraphInfo); err != nil {
		helpers.WriteWriteFailure(w, r, err, "Couldn't make them an admin.", "controllers/CreateAdmin")
		return
	}

	adminAuditBusiness.Record(r, "admin.granted", adminAuditBusiness.CategorySecurity,
		"Made a member a workspace admin", map[string]interface{}{"user_uuid": inputUserInfoRaw.UserUuid})

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Created admin user",
		"status": "success",
	})
}

func FwdUserAndChannelList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var searchTextInputRaw adapter.SearchInputFwdMsgText

	err := json.NewDecoder(r.Body).Decode(&searchTextInputRaw)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/FwdUserAndChannelList Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse the body of the req",
			"err": err,
		})
		return
	}

	// Cleaned here; each search escapes it for its own query.
	cleanSearch, sErr := dgraphquery.CleanSearchTerm(searchTextInputRaw.SearchText)
	if sErr != nil {
		if errors.Is(sErr, dgraphquery.ErrEmpty) {
			helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "empty search", "data": []*adapter.UserAndChannelFwdMessage{}})
			return
		}
		helpers.WriteBadRequest(w, "search text is too long or invalid")
		return
	}

	resultList, err := business.GetChannelsAndUsers(ctx, userInfo.UserDgraphInfo.Uid, userInfo.UserDgraphInfo.Uuid, userInfo.UserPostgresInfo.EmailID, cleanSearch)

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/FwdUserAndChannelList Failed to get user and channel list err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get search result",
			"err": err,
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"data":   helpers.NonNil(resultList),
		"status": "success",
	})

}

func RemoveAdmin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var inputUserInfoRaw adapter.InputUserUUID

	err := json.NewDecoder(r.Body).Decode(&inputUserInfoRaw)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/RemoveAdmin Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"status": "failed",
		})
		return
	}

	inputUserUUID, err := uuid.Parse(inputUserInfoRaw.UserUuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/RemoveAdmin Failed to parse userUUID err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse userUUID in req",
			"err": err,
		})
		return
	}

	if userInfo.UserPostgresInfo.Id == inputUserUUID {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Can't remove self from admin",
		})
		return
	}

	userDgraphInfo, err := business.GetDgraphUserInfoByUUID(ctx, inputUserInfoRaw.UserUuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/RemoveAdmin Failed to get userDgraph info err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get userDgraph info",
			"err": err,
		})
		return
	}

	// The role's row is kept, marked by the admin who took it (V-184).
	err = business.RevokeAdminUserByEmailId(ctx, userDgraphInfo.EmailID, userInfo.UserPostgresInfo.Id, inputUserInfoRaw.UserUuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/RemoveAdmin Failed to delete admin user err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to get delete admin user",
			"err": err,
		})
		return
	}

	adminAuditBusiness.Record(r, "admin.revoked", adminAuditBusiness.CategorySecurity,
		"Took a member's workspace admin role away", map[string]interface{}{"user_uuid": inputUserInfoRaw.UserUuid})

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Deleted admin user",
		"status": "success",
	})
}

func GetAllAdminUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	page := helpers.PageParam(r.URL.Query(), 20, 500)
	pageIndex, pageSize := page.Index, page.Size

	// held=true is who holds the role, deactivated admins included (the
	// Members tab: a reactivation brings their role back); the default is
	// the admins now (the Admins card).
	scope := userDomain.LiveAdmins
	switch r.URL.Query().Get("held") {
	case "", "false":
	case "true":
		scope = userDomain.HeldAdmins
	default:
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "held is true or false",
			"status": "failed",
		})
		return
	}

	usersInfo, hasMore, err := business.GetAllAdminUsers(ctx, scope, pageIndex, pageSize)

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/GetAllAdminUsers Failed to get all admin users err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to get all admin users",
			"status": "failed",
		})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":      "Got admin users",
		"data":     usersInfo,
		"has_more": hasMore,
	})

}

func GetSelfAdminProfile(w http.ResponseWriter, r *http.Request) {

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":  "Self user profile",
		"data": userInfo.UserPostgresInfo,
	})
}

func ActivateUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var inputUserInfoRaw adapter.InputUserUUID

	err := json.NewDecoder(r.Body).Decode(&inputUserInfoRaw)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/ActivateUser Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"status": "failed",
		})
		return
	}

	inputUserUUID, err := uuid.Parse(inputUserInfoRaw.UserUuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/ActivateUser Failed to parse userUUID err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse userUUID in req",
			"err": err,
		})
		return
	}

	err = business.ActivateUser(ctx, inputUserUUID)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/ActivateUser Failed to unblock user err: %+v",
			err)
		if helpers.WriteSeatLimit(w, err) {
			return
		}

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to unblock user",
		})
		return
	}

	adminAuditBusiness.Record(r, "member.reactivated", adminAuditBusiness.CategorySecurity,
		"Switched a member's account back on", map[string]interface{}{"user_uuid": inputUserInfoRaw.UserUuid})

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Unblocked user",
		"status": "success",
	})

}

func UpdateUserProjectNotification(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var userNotificationStatus adapter.InputUserProjectNotification

	err := json.NewDecoder(r.Body).Decode(&userNotificationStatus)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserProjectNotification Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"status": "failed",
		})
		return
	}

	_, err = uuid.Parse(userNotificationStatus.ProjectUuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserProjectNotification failed to parse projectId err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "failed to parse projectId",
			"err": err,
		})

		return
	}

	projectDgraphInfo, err := projectBusiness.GetBasicDgraphProjectInfo(ctx, userNotificationStatus.ProjectUuid, userInfo.UserDgraphInfo.Uid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserProjectNotification failed to get project info err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "failed to get project info",
			"status": "failed",
		})
		return
	}

	if !projectDgraphInfo.ReaderIsIn() {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
			"msg": "Not Authorised",
		})
		return
	}

	if userNotificationStatus.NotificationType != postgressStruct.NOTIFICATION_TYPE_ALL && userNotificationStatus.NotificationType != postgressStruct.NOTIFICATION_TYPE_MENTION && userNotificationStatus.NotificationType != postgressStruct.NOTIFICATION_TYPE_BLOCK {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserProjectNotification Invalid notification status err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Invalid notification status",
			"status": "failed",
		})
		return
	}

	err = userProjectNotificationBusiness.UpdateProjectNotificationType(userInfo.UserDgraphInfo.Uuid, userNotificationStatus.ProjectUuid, userNotificationStatus.NotificationType)

	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserProjectNotification Failed to update user's project notification err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to update user's project notification",
			"status": "failed",
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Updated user's project notifiaction",
		"status": "success",
	})
}

func UpdateUserChannelNotification(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var userNotificationStatus adapter.InputUserChannelNotification

	err := json.NewDecoder(r.Body).Decode(&userNotificationStatus)
	if err != nil {

		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChannelNotification Failed to parse the body of the req err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse the body of the req",
			"status": "failed",
		})
		return
	}

	channelUUID, err := uuid.Parse(userNotificationStatus.ChannelUuid)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChannelNotification failed to parse channelId err: %+v",
			err)

		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "failed to parse channelId",
			"err": err,
		})

		return
	}

	// One path with /mute (business/Channel buttons.go): a member's own level.
	_, _, err = channelBusiness.SetLevel(ctx, &userInfo, channelUUID, userNotificationStatus.NotificationType)
	switch {
	case errors.Is(err, channelBusiness.ErrChannelRead):
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChannelNotification Invalid channelId err: %+v",
			channelBusiness.CauseOf(err))
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Invalid channelID",
			"status": "failed",
		})
		return
	case errors.Is(err, channelBusiness.ErrNotMember):
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{
			"msg": "Not Authorised",
		})
		return
	case errors.Is(err, channelBusiness.ErrBadLevel):
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Invalid notification status",
			"status": "failed",
		})
		return
	case err != nil:
		helpers.LogErrorWithContext(ctx,
			"controllers/UpdateUserChannelNotification Failed to update user's channel notification err: %+v",
			channelBusiness.CauseOf(err))
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to update user's channel notification",
			"status": "failed",
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Updated user's channel notifiaction",
		"status": "success",
	})
}

// GetAllInvitations lists every invitation as it stands now: expired once
// its link has run out, joined once used, and, while it can still be used,
// the days its link has left and the link itself to copy.
func GetAllInvitations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	invitations, err := business.ListInvitations(ctx)
	if err != nil {
		// The store's own error, which names it: logged, not shown.
		helpers.LogErrorWithContext(ctx, "controllers/GetAllInvitations err: %+v", err)
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{
			"msg":    "Couldn't load the invitations. Try again.",
			"status": "failed",
		})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"status": "success",
		"data":   invitations,
	})
}

func AddInvitation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var requestBody struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&requestBody); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "invalid request body",
			"status": "failed",
		})
		return
	}

	requestBody.Email = helpers.NormalizeEmail(requestBody.Email)

	if requestBody.Email == "" {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "email is required",
			"status": "failed",
		})
		return
	}
	if refuseNonASCIIInvitation(w, requestBody.Email) {
		return
	}

	// A member an admin let invite people invites at most
	// memberInvitesPerDay a day.
	if refuseOverInviteLimit(w, ctx, userInfo) {
		return
	}

	// A full workspace says so now, not after the person has accepted and
	// chosen a password.
	if helpers.WriteSeatLimit(w, userDomain.EnsureSeatAvailable(ctx)) {
		return
	}

	token, hash, sealed, err := helpers.NewSealedLinkSecret()
	if err != nil {
		helpers.LogErrorWithContext(ctx, "controllers/AddInvitation Failed to generate token err: %+v", err)
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{
			"msg":    "failed to generate invitation token",
			"status": "failed",
		})
		return
	}

	expiresAt := time.Now().Add(business.InvitationTTL)

	// renewed: an expired invitation to this address was given this new link.
	// A member (members can be let invite) is refused in one set of words,
	// and can't renew an expired invitation: AddInvitationWithLink.
	renewed, err := business.AddInvitationWithLink(ctx, requestBody.Email, userInfo.UserPostgresInfo.Id, userInfo.UserPostgresInfo.IsAdmin,
		models.InvitationLink{Hash: hash, Sealed: sealed}, expiresAt)
	if err != nil {
		writeInviteRefusal(w, err)
		return
	}

	recordInvitation(r, renewed, requestBody.Email)
	sendErr := sendInvitation(ctx, requestBody.Email, token, userInfo)
	respondInvitation(w, renewed, business.InvitationLink(token), sendErr)
}

// recordInvitation writes an invitation saved (made, or made again for an
// address already invited) to the admin audit log, before its email goes:
// the address is invited whether or not the email arrives.
func recordInvitation(r *http.Request, again bool, email string) {
	action, summary := "invitation.created", "Invited someone to the workspace"
	if again {
		action, summary = "invitation.resent", "Invited someone again, with a new link"
	}
	adminAuditBusiness.Record(r, action, adminAuditBusiness.CategorySecurity, summary, map[string]interface{}{"email": email})
}

// inviteSendTimeout bounds how long inviting someone waits for the email
// provider. Long enough for a slow answer, short enough that the admin is
// not left watching a spinner: past it they are told so, and have the link.
const inviteSendTimeout = 10 * time.Second

// sendInvitation emails an invitation from the person inviting, and waits
// for the provider's answer, which the admin is then told. It is not cut
// short if the admin's request goes away: the email still goes.
func sendInvitation(ctx context.Context, to, token string, inviter models.UserInfo) error {
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inviteSendTimeout)
	defer cancel()
	return business.SendInvitationEmail(sendCtx, business.InvitationEmail{
		To:           to,
		Token:        token,
		InviterName:  business.NameOnRecord(inviter.UserDgraphInfo),
		InviterEmail: inviter.UserPostgresInfo.EmailID,
	})
}

// memberInvitesPerDay is how many invitations one member (not an admin) can
// make in a day. Inviting sends email in the workspace's name, with the
// member's name in it; without a bound, one person could mail anyone at all,
// as often as they liked, spending the workspace's sending reputation and its
// daily allowance. Admins aren't counted: they invite whole teams at once (an
// import), and the workspace's own daily email limit bounds them.
const memberInvitesPerDay = 50

// refuseOverInviteLimit refuses a member who has made memberInvitesPerDay
// invitations in the last day, and reports whether it did. Counted in Redis,
// or in this process when Redis can't be reached.
func refuseOverInviteLimit(w http.ResponseWriter, ctx context.Context, inviter models.UserInfo) bool {
	if inviter.UserPostgresInfo.IsAdmin {
		return false
	}
	res := redisStore.AllowFixedWindowOrLocal(ctx, registry.InviterDailyInvites,
		[]string{inviter.UserPostgresInfo.Id.String()}, memberInvitesPerDay)
	if res.Allowed {
		return false
	}
	if res.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(res.RetryAfter.Seconds())))
	}
	helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{
		"msg":    fmt.Sprintf("You've made %d invitations today, the most one person can in a day. You can invite more tomorrow, or ask an admin.", memberInvitesPerDay),
		"status": "failed",
	})
	return true
}

// refuseNonASCIIInvitation refuses an invitation to an address with
// characters outside ASCII, which no sign-in is matched to
// (helpers.NormalizeEmail), and reports whether it did.
func refuseNonASCIIInvitation(w http.ResponseWriter, email string) bool {
	if helpers.AddressIsASCII(email) {
		return false
	}
	helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
		"msg":    "That address has characters other than plain letters, digits and symbols. OneCamp can't match those to an account, so it can't be invited.",
		"status": "failed",
	})
	return true
}

// writeInviteRefusal answers a failed invitation: a refusal (a member, an
// invitation still live) in its own words with 409, anything else as the
// failure it is.
func writeInviteRefusal(w http.ResponseWriter, err error) {
	if refusal, ok := business.IsInviteRefusal(err); ok {
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
			"msg":    refusal.Msg,
			"status": "failed",
		})
		return
	}
	helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{
		"msg":    "Couldn't save the invitation. Try again in a moment.",
		"status": "failed",
	})
}

func ResendInvitation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}

	var requestBody struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&requestBody); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "invalid request body",
			"status": "failed",
		})
		return
	}

	requestBody.Email = helpers.NormalizeEmail(requestBody.Email)
	if refuseNonASCIIInvitation(w, requestBody.Email) {
		return
	}

	newToken, hash, sealed, err := helpers.NewSealedLinkSecret()
	if err != nil {
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{
			"msg":    "failed to generate new token",
			"status": "failed",
		})
		return
	}

	expiresAt := time.Now().Add(business.InvitationTTL)

	// A new link and expiry, status back to sent; the old link stops working.
	// Refused for a member, an invitation already used, or none at all.
	if err = business.RenewInvitation(ctx, requestBody.Email, userInfo.UserPostgresInfo.Id, models.InvitationLink{Hash: hash, Sealed: sealed}, expiresAt); err != nil {
		writeInviteRefusal(w, err)
		return
	}

	recordInvitation(r, true, requestBody.Email)
	sendErr := sendInvitation(ctx, requestBody.Email, newToken, userInfo)
	respondInvitation(w, true, business.InvitationLink(newToken), sendErr)
}

func DeleteInvitation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userInfo, signedIn := httpx.MustUser(w, r)
	if !signedIn {
		return
	}
	email := helpers.PathText(r, "email")
	if email == "" {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "email is required",
			"status": "failed",
		})
		return
	}

	// The invitation's rows are kept, marked by the admin who withdrew it
	// (V-184).
	err := business.WithdrawInvitationsByEmail(ctx, email, userInfo.UserPostgresInfo.Id)
	if err != nil {
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{
			"msg":    err.Error(),
			"status": "failed",
		})
		return
	}
	adminAuditBusiness.Record(r, "invitation.deleted", adminAuditBusiness.CategorySecurity,
		"Withdrew an invitation", map[string]interface{}{"email": email})
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"status": "success",
		"msg":    "invitation deleted successfully",
	})
}

// --- Demo Login ---

// demoLogins bounds demo login attempts per IP.
//
// Ten a minute is generous for a person and cheap to refuse for anything else.
// The limiter is the shared one: this was forty lines of sync.Map, a mutex per
// entry and a ticker goroutine that woke every ten minutes for the life of the
// process to sweep a map that is empty on every install that is not the demo.
var demoLogins = helpers.NewRateLimiter(10, time.Minute)

// isDemoRateLimited returns true if the given IP has exceeded the demo login rate limit.
func isDemoRateLimited(ip string) bool {
	return !demoLogins.Allow(ip)
}

// getClientIP extracts the real client IP, respecting X-Forwarded-For from Traefik.
func getClientIP(r *http.Request) string {
	// Traefik sets X-Forwarded-For
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.SplitN(xff, ",", 2)
		ip := strings.TrimSpace(parts[0])
		if ip != "" {
			return ip
		}
	}
	if xff := r.Header.Get("X-Real-Ip"); xff != "" {
		return strings.TrimSpace(xff)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// DemoLogin handles one-click demo access without requiring OAuth.
// It is gated behind the DEMO_MODE=true env var and rate-limited per IP.
// The demo user is auto-created on first call if not present.
func DemoLogin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// 1. Guard: only enabled when DEMO_MODE=true
	if !helpers.DemoMode() {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{
			"msg": "Not found",
		})
		return
	}

	// 2. Rate limit by client IP
	clientIP := getClientIP(r)
	if isDemoRateLimited(clientIP) {
		helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{
			"msg": "Too many demo login attempts. Please try again in a minute.",
		})
		return
	}

	// 3. Resolve demo user credentials from env
	demoEmail := strings.TrimSpace(os.Getenv("DEMO_USER_EMAIL"))
	demoName := strings.TrimSpace(os.Getenv("DEMO_USER_NAME"))
	if demoEmail == "" || demoName == "" {
		helpers.LogErrorWithContext(ctx,
			"controllers/DemoLogin DEMO_USER_EMAIL or DEMO_USER_NAME not configured")
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{
			"msg": "Demo is not configured properly",
		})
		return
	}

	// 4. Auto-create the demo user if they don't exist yet
	//    (mirrors the OAuthCallback new-user flow)
	emailID, uname := demoEmail, demoName
	err := business.EnsureDemoUserExists(ctx, emailID, uname)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/DemoLogin Failed to ensure demo user exists err: %+v", err)
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{
			"msg": "Failed to set up demo account",
		})
		return
	}

	// 5. Generate tokens (same flow as OAuthCallback)
	refreshTokenTTLDuration := registry.UserRefreshToken.TTL
	authExpiryTime := time.Now().Add(time.Minute * 6)
	authCookieExpiryTime := time.Now().Add(time.Minute * 5)
	refreshExpiryTime := time.Now().Add(refreshTokenTTLDuration)

	_, authTokenString, refreshTokenString, deviceId, err := business.LoginUserByEmailID(
		ctx, emailID, uname, authExpiryTime.Unix(), refreshExpiryTime.Unix(),
	)

	if err != nil || len(authTokenString) == 0 {
		helpers.LogErrorWithContext(ctx,
			"controllers/DemoLogin Failed to generate tokens for demo user err: %+v", err)
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{
			"msg": "Failed to create demo session",
		})
		return
	}

	// 6. Set auth cookies (identical to OAuthCallback)
	authcookie.SetSession(w, r, authcookie.Session{
		Access: authTokenString, AccessExpires: authCookieExpiryTime,
		Refresh: refreshTokenString, RefreshExpires: refreshExpiryTime,
		Device: deviceId,
	})

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Demo login successful",
		"status": "success",
	})
}

// --- Email Invitation Helpers ---

// respondInvitation is the one answer both creating and resending give.
//
// It carries the link, so the admin can hand it over themselves, and what
// happened to the email: whether the provider took it (email_sent) and, if
// not, why (email_error, words that follow "Couldn't email it: "). It used to
// say "Invitation sent. The link below is the same one in the email" whenever
// a key was set, while the send ran in the background and its error was
// dropped: a refused domain, the day's cap or an address that bounces all
// read as sent. The link is theirs either way: it is their invitation, and a
// mail client's spam folder is a reason to want it even when sending works.
func respondInvitation(w http.ResponseWriter, resent bool, link string, sendErr error) {
	sent := sendErr == nil
	msg := "Invitation sent. The link below is the same one in the email."
	if resent && sent {
		msg = "Invitation sent again with a new link. The old link no longer works."
	} else if !sent {
		msg = "Invitation created, but it couldn't be emailed: " + emailService.Reason(sendErr) + ". Copy the link and send it yourself."
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"status":      "success",
		"msg":         msg,
		"invite_link": link,
		"email_sent":  sent,
		"email_error": emailService.Reason(sendErr),
	})
}

func GetExternalUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	page := helpers.PageParam(r.URL.Query(), 20, 100)
	pageIndex, pageSize := page.Index, page.Size

	const maxPageSize = 100
	if pageSize > maxPageSize {
		pageSize = maxPageSize
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageIndex < 0 {
		pageIndex = 0
	}

	usersInfo, hasMore, err := business.GetExternalUsers(ctx, pageIndex, pageSize)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/GetExternalUsers Failed to get external users err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to get external users",
			"status": "failed",
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":      "Got external users",
		"data":     usersInfo,
		"has_more": hasMore,
	})
}

func UnlinkExternalUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var input struct {
		UserUUID string `json:"user_uuid"`
	}

	err := json.NewDecoder(r.Body).Decode(&input)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UnlinkExternalUser Failed to parse body err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg":    "Failed to parse request body",
			"status": "failed",
		})
		return
	}

	userUUID, err := uuid.Parse(input.UserUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UnlinkExternalUser Failed to parse userUUID err: %+v",
			err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"msg": "Failed to parse userUUID",
			"err": err,
		})
		return
	}

	ok, err := business.UnlinkExternalUser(ctx, userUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"controllers/UnlinkExternalUser Failed to unlink user err: %+v",
			err)
		statusCode := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			statusCode = http.StatusNotFound
		}
		helpers.WriteJSON(w, statusCode, helpers.Envolope{
			"msg": err.Error(),
		})
		return
	}

	if !ok {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{
			"msg": "User not found or not an external user",
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"msg":    "Unlinked external user",
		"status": "success",
	})
}
