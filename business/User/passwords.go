package business

import (
	"context"
	"errors"
	"fmt"

	domain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/models/pgexec"
	passwordResetModels "github.com/akashc777/OneCamp/models/postgres/PasswordReset"
	"github.com/google/uuid"
)

// ErrResetLinkUsed is a reset link that was used or has expired.
var ErrResetLinkUsed = errors.New("reset link used or expired")

// SignOut ends the sessions of the account userID that a new password makes
// stale: EndAllSessions after a reset, EndOtherSessions keeping the device a
// change was made on.
type SignOut func(ctx context.Context, userID string) error

// SetNewPassword gives the account userID the password passwordHash and signs
// it out with signOut, all or nothing. The sign-out runs before the new
// password commits: when it fails nothing is written and the error says so,
// and when the commit fails the devices were only signed out, which is
// harmless. Once the password has committed, signOut runs again for a sign-in
// with the old password that landed between the two; that pass only logs a
// failure, as the first one ended every session before it.
func SetNewPassword(ctx context.Context, userID uuid.UUID, passwordHash string, signOut SignOut) error {
	return pgexec.InTx(ctx, func(ctx context.Context) error {
		if err := domain.UpdatePasswordByUserID(ctx, userID, &passwordHash); err != nil {
			return err
		}
		if err := signOut(ctx, userID.String()); err != nil {
			return fmt.Errorf("sign out: %w", err)
		}
		pgexec.AfterCommit(ctx, func(ctx context.Context) {
			if err := signOut(ctx, userID.String()); err != nil {
				helpers.LogErrorWithContext(ctx, "business/SetNewPassword Failed to sign out again after the commit user=%s err: %+v", userID, err)
			}
		})
		return nil
	})
}

// ResetPasswordWithLink is SetNewPassword for the account the reset link
// tokenID belongs to, in one transaction with using that link and every other
// link of the account up. A link resets a password once (ErrResetLinkUsed
// after that, or once it has expired), and a reset that fails leaves the link
// as it was, so the same request can be tried again.
func ResetPasswordWithLink(ctx context.Context, tokenID uuid.UUID, passwordHash string, signOut SignOut) error {
	return pgexec.InTx(ctx, func(ctx context.Context) error {
		userID, claimed, err := passwordResetModels.ClaimResetToken(ctx, tokenID)
		if err != nil {
			return err
		}
		if !claimed {
			return ErrResetLinkUsed
		}
		if err := passwordResetModels.InvalidateAllTokensForUser(ctx, userID); err != nil {
			return err
		}
		return SetNewPassword(ctx, userID, passwordHash, signOut)
	})
}
