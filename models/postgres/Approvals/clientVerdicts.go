package models

// A client's verdict is a decision on one of the item's requests: the one
// ledger (store audit F3). The query text is in domain/Approvals.

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	approvalsDomain "github.com/akashc777/OneCamp/domain/Approvals"
	"github.com/akashc777/OneCamp/models/pgexec"
)

// grantDecisionSQL is a link's answer on a request (DecideAs shares it).
const grantDecisionSQL = approvalsDomain.GrantDecisionSQL

// ClientVerdict is a client's answer on an item, through their link.
type ClientVerdict struct {
	ResourceID string    `json:"resource_id"`
	Verdict    string    `json:"verdict"`
	Name       string    `json:"name"`
	Comment    string    `json:"comment"`
	DecidedAt  time.Time `json:"decided_at"`
}

// OpenDecided makes a request that the client's answer settles as it opens:
// a verdict that no open request names the link for (a.State the outcome).
// The request and its decision are written together, in one transaction, so
// one DB timestamp, its NOW(), is the request's created_at and decided_at and
// the decision's decided_at: the marker of a request nobody asked
// (approvalsDomain.AskedSQL).
func OpenDecided(ctx context.Context, a *Approval, by Decider, verdict, comment string) (*ClientVerdict, error) {
	a.ID = uuid.New()
	v := &ClientVerdict{ResourceID: a.ResourceID, Verdict: verdict, Name: by.Name, Comment: comment}
	err := pgexec.InTx(ctx, func(ctx context.Context) error {
		if _, err := insertApproval(ctx, a); err != nil {
			return err
		}
		at, err := pgexec.Scalar[time.Time](ctx, grantDecisionSQL+` RETURNING decided_at`, a.ID, by.Grant, by.Name, verdict, comment, by.BodyHash, by.Version)
		v.DecidedAt, a.DecidedAt = at, &at
		return err
	})
	if err != nil {
		return nil, err
	}
	return v, nil
}

func scanClientVerdict(r pgexec.Row) (ClientVerdict, error) {
	var v ClientVerdict
	err := r.Scan(&v.ResourceID, &v.Verdict, &v.Name, &v.Comment, &v.DecidedAt)
	return v, err
}

// LatestClientVerdicts is each item's newest client verdict, by item id, in
// one statement.
func LatestClientVerdicts(ctx context.Context, kind string, ids []string) (map[string]ClientVerdict, error) {
	out := map[string]ClientVerdict{}
	if len(ids) == 0 {
		return out, nil
	}
	got, err := pgexec.Query(ctx, approvalsDomain.LatestClientVerdictsSQL, scanClientVerdict, kind, pq.Array(ids))
	for _, v := range got {
		out[v.ResourceID] = v
	}
	return out, err
}

// LatestClientVerdict is an item's newest client verdict, or nil.
func LatestClientVerdict(ctx context.Context, kind, id string) (*ClientVerdict, error) {
	got, err := LatestClientVerdicts(ctx, kind, []string{id})
	if v, ok := got[id]; ok {
		return &v, nil
	}
	if err == sql.ErrNoRows {
		err = nil
	}
	return nil, err
}

// MoveClientReviews copies every verdict kept only in client_reviews into
// the decisions, in one statement; safe to run again (it adds nothing then).
func MoveClientReviews(ctx context.Context) (int64, error) {
	return pgexec.Exec(ctx, approvalsDomain.MoveClientReviewsSQL)
}
