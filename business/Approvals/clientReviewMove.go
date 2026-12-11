package business

// The move of clients' verdicts into the one ledger (store audit F3). Until
// then a verdict was a client_reviews row, and a decision only when an open
// request named the link. Every client_reviews verdict with no decision
// becomes a request of its own, settled by it, as a new verdict is now
// (clientVerdict). Nothing writes client_reviews any more; a later
// migration drops it once this move has shipped.

import (
	"context"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/Approvals"
)

// moveClientReviews is the move, one statement, safe to run again. A seam.
var moveClientReviews = model.MoveClientReviews

// StartClientReviewMove runs the move once the server is up, retrying until
// it has run.
func StartClientReviewMove(ctx context.Context) {
	helpers.RetryInBackground(ctx, "approvals.client-review-move",
		helpers.Retries{First: 10 * time.Second, Cap: 10 * time.Minute, Tries: 20},
		func(ctx context.Context) error {
			moved, err := moveClientReviews(ctx)
			if moved > 0 || err != nil {
				helpers.MessageLogs.InfoLog.Printf("approvals: moved %d client verdicts into approval decisions (err: %v)", moved, err)
			}
			return err
		})
}
