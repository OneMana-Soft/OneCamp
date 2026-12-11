package models

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/models/taskread"
	"github.com/dgraph-io/dgo/v230/protos/api"
)

func CreateOrUpdateCommentInPost(ctx context.Context, query string, dgraphPost *dgraphStruct.DgraphPost) (commentUID string, err error) {
	pb, err := json.Marshal(dgraphPost)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/CreateCommentInPost failed to marshal dgraphComment struct err: %+v",
			err)
		return
	}

	mu := &api.Mutation{
		SetJson: pb,
	}
	req := &api.Request{
		Query:     query,
		Mutations: []*api.Mutation{mu},
	}

	res, err := dgraphInit.DoCommitNow(ctx, req)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/CreateCommentInPost failed to create dgraph comment err: %+v",
			err)
		return
	}

	for _, v := range res.Uids {
		commentUID = v
	}
	return
}

func CreateOrUpdateCommentInDoc(ctx context.Context, query string, dgraphDoc *dgraphStruct.DgraphDoc) (commentUID string, err error) {
	pb, err := json.Marshal(dgraphDoc)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/CreateOrUpdateCommentInDoc failed to marshal dgraphComment struct err: %+v",
			err)
		return
	}

	mu := &api.Mutation{
		SetJson: pb,
	}
	req := &api.Request{
		Query:     query,
		Mutations: []*api.Mutation{mu},
	}

	res, err := dgraphInit.DoCommitNow(ctx, req)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/CreateOrUpdateCommentInDoc failed to create dgraph comment err: %+v",
			err)
		return
	}

	for _, v := range res.Uids {
		commentUID = v
	}
	return
}

func CreateOrUpdateCommentInTask(ctx context.Context, query string, dgraphTask *dgraphStruct.DgraphTask) (commentUID string, err error) {
	pb, err := json.Marshal(dgraphTask)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/CreateOrUpdateCommentInTask failed to marshal dgraphComment struct err: %+v",
			err)
		return
	}

	mu := &api.Mutation{
		SetJson: pb,
	}
	req := &api.Request{
		Query:     query,
		Mutations: []*api.Mutation{mu},
	}

	res, err := dgraphInit.DoCommitNow(ctx, req)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/CreateOrUpdateCommentInTask failed to create dgraph comment err: %+v",
			err)
		return
	}

	for _, v := range res.Uids {
		commentUID = v
	}
	return
}

func UpdateComment(ctx context.Context, query string, dgraphPost *dgraphStruct.DgraphComment, deleteJson string) (err error) {
	pb, err := json.Marshal(dgraphPost)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/UpdateComment failed to marshal dgraphComment struct err: %+v",
			err)
		return
	}

	mu := &api.Mutation{
		SetJson:    pb,
		DeleteJson: []byte(deleteJson),
	}
	req := &api.Request{
		Query:     query,
		Mutations: []*api.Mutation{mu},
	}

	_, err = dgraphInit.DoCommitNow(ctx, req)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/UpdateComment failed to update dgraph comment err: %+v",
			err)
		return
	}

	return
}

func GetDgraphTaskCommentInfoByUUID(ctx context.Context, query string, variables map[string]string) (dgraphTask *dgraphStruct.DgraphTask, err error) {
	txn := dgraphInit.DgraphClient.NewReadOnlyTxn()
	defer func() { _ = txn.Discard(ctx) }()

	resp, err := txn.QueryWithVars(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetDgraphTaskCommentInfoByUUID failed to get task err: %+v",
			err)
		return
	}

	type Tasks struct {
		TaskInfo []dgraphStruct.DgraphTask `json:"taskInfo"`
	}

	var tasksInfo Tasks
	err = json.Unmarshal(resp.Json, &tasksInfo)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetDgraphTaskCommentInfoByUUID failed to unmarshal response json err: %+v",
			err)
		return
	}

	if len(tasksInfo.TaskInfo) == 0 {
		err = errors.New("failed to get dgraph task")
		helpers.LogErrorWithContext(ctx,
			"models/GetDgraphTaskCommentInfoByUUID failed to get dgraph task")

		return
	}
	dgraphTask = &tasksInfo.TaskInfo[0]
	// A task the reader may not see has no comments for them
	// (models/taskread); of one they may, only what they may see.
	tr, err := taskread.From(ctx)
	if err != nil {
		return nil, err
	}
	if tr.Hides(dgraphTask.Uuid) {
		return nil, errors.New("failed to get dgraph task")
	}
	tr.Keep(dgraphTask)
	return
}

func GetDgraphPostCommentsInfoByUUID(ctx context.Context, query string, variables map[string]string) (dgraphUser *dgraphStruct.DgraphPost, err error) {
	txn := dgraphInit.DgraphClient.NewReadOnlyTxn()
	defer func() { _ = txn.Discard(ctx) }()

	resp, err := txn.QueryWithVars(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetDgraphPostCommentsInfoByUUID failed to get post err: %+v",
			err)
		return
	}

	type Posts struct {
		PostInfo []dgraphStruct.DgraphPost `json:"postInfo"`
	}

	var postsInfo Posts
	err = json.Unmarshal(resp.Json, &postsInfo)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetDgraphPostCommentsInfoByUUID failed to unmarshal response json err: %+v",
			err)
		return
	}

	if len(postsInfo.PostInfo) == 0 {
		err = errors.New("failed to get dgraph user")
		helpers.LogErrorWithContext(ctx,
			"models/GetDgraphPostCommentsInfoByUUID failed to get dgraph post")

		return
	}
	dgraphUser = &postsInfo.PostInfo[0]
	if err = taskread.KeepIn(ctx, dgraphUser); err != nil {
		return nil, err
	}
	return
}

func GetDgraphCommentInfoByUUID(ctx context.Context, query string, variables map[string]string) (dgraphUser *dgraphStruct.DgraphComment, err error) {
	txn := dgraphInit.DgraphClient.NewReadOnlyTxn()
	defer func() { _ = txn.Discard(ctx) }()

	resp, err := txn.QueryWithVars(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetDgraphCommentInfoByUUID failed to get post err: %+v",
			err)
		return
	}

	type Comments struct {
		CommentInfo []dgraphStruct.DgraphComment `json:"commentInfo"`
	}

	var commentsInfo Comments
	err = json.Unmarshal(resp.Json, &commentsInfo)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/GetDgraphPostInfoByUUID failed to unmarshal response json err: %+v",
			err)
		return
	}

	if len(commentsInfo.CommentInfo) == 0 {
		// Found nothing: helpers.ErrNotFound, which a caller can answer as
		// a 404 rather than as the graph not answering.
		err = helpers.NotFound("failed to get dgraph user")
		helpers.LogErrorWithContext(ctx,
			"models/GetDgraphCommentInfoByUUID failed to get dgraph post")

		return
	}
	dgraphUser = &commentsInfo.CommentInfo[0]
	// A comment on a task the reader may not see isn't there for them.
	if err = taskread.KeepIn(ctx, dgraphUser); err != nil {
		return nil, err
	}
	if dgraphUser.Task != nil && dgraphUser.Task.Hidden {
		// The same answer as a comment that isn't there (helpers.NotFound,
		// above): a fault's 503 here would tell the reader it exists.
		return nil, helpers.NotFound("failed to get dgraph user")
	}
	return
}

func CreateOrUpdateCommentInChat(ctx context.Context, query string, dgraphChat *dgraphStruct.DgraphChat) (commentUID string, err error) {
	pb, err := json.Marshal(dgraphChat)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/CreateOrUpdateCommentInChat failed to marshal dgraphChat struct err: %+v",
			err)
		return
	}

	mu := &api.Mutation{
		SetJson: pb,
	}
	req := &api.Request{
		Query:     query,
		Mutations: []*api.Mutation{mu},
	}

	res, err := dgraphInit.DoCommitNow(ctx, req)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/CreateOrUpdateCommentInChat failed to create dgraph chat err: %+v",
			err)
		return
	}

	for _, v := range res.Uids {
		commentUID = v
	}
	return
}

// CreateBoardComment persists a Comment node associated with a board (via
// comment_board) plus an inline Mention node. The top-level mutated object is
// the comment itself (boards have no board_comments edge). The upsert query
// must define `board`, `co`, and any `u_N` (mention user) vars.
func CreateBoardComment(ctx context.Context, query string, dgraphComment *dgraphStruct.DgraphComment) (commentUID string, err error) {
	pb, err := json.Marshal(dgraphComment)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CreateBoardComment failed to marshal comment err: %+v", err)
		return
	}

	mu := &api.Mutation{SetJson: pb}
	req := &api.Request{
		Query:     query,
		Mutations: []*api.Mutation{mu},
	}

	res, err := dgraphInit.DoCommitNow(ctx, req)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CreateBoardComment failed to create comment err: %+v", err)
		return
	}

	for _, v := range res.Uids {
		commentUID = v
	}
	return
}
