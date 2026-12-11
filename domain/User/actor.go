package domain

import (
	"context"
	"database/sql"
	"errors"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	models "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// ErrNoActor is a person who can't act: not found, or no longer active.
var ErrNoActor = errors.New("that person can't act any more")

// ActorByUUID is a person as the business layer takes an actor: their
// Postgres row (with the admin flag) and their graph node. Work that runs on
// someone's behalf without a request (a rule, a scheduled message, a
// reminder, an agent's executor) loads its actor here, so a departed person
// never acts.
func ActorByUUID(ctx context.Context, id uuid.UUID) (*models.UserInfo, error) {
	return actorWith(ctx, id, GetDgraphUserInfoByUUID)
}

// ActorAsSignedIn is ActorByUUID with the graph profile a signed-in request
// carries: GetActiveDgraphUserInfoByUUID's (channels, projects, teams and
// conversations; cached, and forgotten by every write that changes the
// person's access), with the admin flag from their account row as the auth
// middleware sets it. Work done on someone's behalf that must answer with
// exactly what they see in the app (the assistant's workspace search, which
// /ai/search answers from that profile) loads its actor here.
func ActorAsSignedIn(ctx context.Context, id uuid.UUID) (*models.UserInfo, error) {
	u, err := actorWith(ctx, id, GetActiveDgraphUserInfoByUUID)
	if err != nil {
		return nil, err
	}
	u.UserDgraphInfo.IsAdmin = u.UserPostgresInfo.IsAdmin
	return u, nil
}

// actorWith is an actor whose graph node is read by graph.
func actorWith(ctx context.Context, id uuid.UUID, graph func(context.Context, string) (*dgraphStruct.DgraphUser, error)) (*models.UserInfo, error) {
	pg, err := GetActiveUserWithAdminFlagByUserUUID(ctx, id)
	// The read keeps active people only, so no row is someone who has left.
	if pg == nil && (err == nil || errors.Is(err, sql.ErrNoRows)) {
		return nil, ErrNoActor
	}
	if err != nil {
		return nil, err
	}
	dg, err := graph(ctx, id.String())
	if err != nil {
		return nil, err
	}
	if dg == nil {
		return nil, ErrNoActor
	}
	return &models.UserInfo{UserPostgresInfo: *pg, UserDgraphInfo: *dg}, nil
}
