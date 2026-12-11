// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"imvault/internal/models"
)

// TokenPurpose distinguishes the flows that use one-time tokens, so a token
// minted for one can never be redeemed for another.
type TokenPurpose string

const (
	// TokenPasswordReset authorises setting a new password.
	TokenPasswordReset TokenPurpose = "password_reset"
	// TokenEmailVerify confirms ownership of an email address.
	TokenEmailVerify TokenPurpose = "email_verify"
	// TokenLoginSecondFactor carries a password check through to the code
	// prompt, so the code step has proof that the password was already given.
	TokenLoginSecondFactor TokenPurpose = "login_second_factor"
)

// CreateAuthToken records a one-time token. The caller passes the digest, never
// the token itself.
func (s *Store) CreateAuthToken(ctx context.Context, userID int64, purpose TokenPurpose, tokenHash string, expiresAt time.Time) error {
	// A pending request to join gets no one-time token of any kind.
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO auth_tokens (token_hash, user_id, purpose, created_at, expires_at)
		SELECT ?, id, ?, ?, ? FROM users WHERE id = ? AND join_nonce IS NULL`,
		tokenHash, string(purpose), nowUnix(), ts(expiresAt), userID,
	)
	if err != nil {
		return fmt.Errorf("insert auth token: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("insert auth token: %w", err)
	} else if n != 1 {
		return ErrNotFound
	}
	return nil
}

// ConsumeAuthToken redeems a token, returning the account it belonged to.
//
// Marking it used and reading the owner happen in one transaction, so a token
// cannot be redeemed twice even if two requests arrive together. Expired,
// already-used and unknown tokens are all reported as ErrNotFound, so a caller
// cannot tell them apart.
func (s *Store) ConsumeAuthToken(ctx context.Context, tokenHash string, purpose TokenPurpose, at time.Time) (*models.User, error) {
	var userID int64

	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		userID, err = consumeAuthToken(ctx, tx, tokenHash, purpose, at)
		return err
	})
	if err != nil {
		return nil, err
	}

	user, err := s.UserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	return user, nil
}

func consumeAuthToken(ctx context.Context, tx *sql.Tx, hash string, purpose TokenPurpose, at time.Time) (int64, error) {
	var userID int64
	err := tx.QueryRowContext(ctx, `UPDATE auth_tokens SET used_at = ?
		WHERE token_hash = ? AND purpose = ? AND used_at IS NULL AND expires_at > ?
		RETURNING user_id`, ts(at), hash, string(purpose), ts(at)).Scan(&userID)
	return userID, mapErr(err)
}

// ResetPassword spends the link, changes the password, and revokes sessions,
// API keys and other reset/pending-login tokens in one transaction. A failure
// spends nothing. A reset means the account may have been lost to someone
// else, who could have made keys that outlive the sessions; the link may be
// one the member asked for or one an administrator issued.
func (s *Store) ResetPassword(ctx context.Context, hash, passwordHash string, at time.Time) (*models.User, error) {
	var userID int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		userID, err = consumeAuthToken(ctx, tx, hash, TokenPasswordReset, at)
		if err != nil {
			return err
		}
		return resetPassword(ctx, tx, userID, passwordHash)
	})
	if err != nil {
		return nil, err
	}
	return s.UserByID(ctx, userID)
}

// AuthTokenValid reports whether a token could still be redeemed, without
// consuming it.
//
// The reset form is reached by a GET, and a user may well load it twice, so
// validity has to be checkable without spending the token.
func (s *Store) AuthTokenValid(ctx context.Context, tokenHash string, purpose TokenPurpose, at time.Time) (*models.User, error) {
	var userID int64
	err := s.db.QueryRowContext(ctx, `
		SELECT user_id FROM auth_tokens
		WHERE token_hash = ? AND purpose = ? AND used_at IS NULL AND expires_at > ?`,
		tokenHash, string(purpose), ts(at),
	).Scan(&userID)
	if err != nil {
		return nil, mapErr(err)
	}

	user, err := s.UserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	return user, nil
}

// DeleteAuthToken removes one token by its digest, whatever its purpose.
func (s *Store) DeleteAuthToken(ctx context.Context, tokenHash string, purpose TokenPurpose) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM auth_tokens WHERE token_hash = ? AND purpose = ?`,
		tokenHash, string(purpose)); err != nil {
		return fmt.Errorf("delete auth token: %w", err)
	}
	return nil
}

// DeleteAuthTokensForUser clears an account's outstanding tokens of one kind,
// which is what issuing a new one should do so only the latest link works.
func (s *Store) DeleteAuthTokensForUser(ctx context.Context, userID int64, purpose TokenPurpose) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM auth_tokens WHERE user_id = ? AND purpose = ?`, userID, string(purpose)); err != nil {
		return fmt.Errorf("delete auth tokens: %w", err)
	}
	return nil
}

// DeleteExpiredAuthTokens prunes tokens that have lapsed or been redeemed.
func (s *Store) DeleteExpiredAuthTokens(ctx context.Context, at time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM auth_tokens WHERE expires_at <= ? OR used_at IS NOT NULL`, ts(at))
	if err != nil {
		return 0, fmt.Errorf("prune auth tokens: %w", err)
	}
	return res.RowsAffected()
}

// SetPassword replaces the password and revokes old sessions and recovery links
// together, so a failed change cannot leave compromised sessions behind. API
// keys and album share links are kept: this is a member changing their own password, having proved
// they know the current one. Resets use ResetPassword or ResetPasswordFor.
func (s *Store) SetPassword(ctx context.Context, userID int64, passwordHash string) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		return setPassword(ctx, tx, userID, passwordHash)
	})
}

// ResetPasswordFor replaces the password as a reset does, without a link: it
// revokes sessions, API keys, recovery links and working album share links in
// the same transaction. The
// set-password command uses it.
func (s *Store) ResetPasswordFor(ctx context.Context, userID int64, passwordHash string) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		return resetPassword(ctx, tx, userID, passwordHash)
	})
}

// resetPassword is setPassword plus revoking every API key and every working
// album share link the account holds. A reset is account recovery: whoever
// had the account before it may have published albums, so their links stop
// with the old password, in the same transaction.
func resetPassword(ctx context.Context, tx *sql.Tx, userID int64, passwordHash string) error {
	if err := setPassword(ctx, tx, userID, passwordHash); err != nil {
		return err
	}
	if _, err := revokeMemberAlbumLinks(ctx, tx, userID, nowUnix()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM api_keys WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("revoke api keys: %w", err)
	}
	return nil
}

func setPassword(ctx context.Context, tx *sql.Tx, userID int64, passwordHash string) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET password_hash = ? WHERE id = ?`, passwordHash, userID); err != nil {
		return fmt.Errorf("set password: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("revoke password sessions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE user_id = ? AND purpose IN (?, ?)`,
		userID, string(TokenPasswordReset), string(TokenLoginSecondFactor)); err != nil {
		return fmt.Errorf("revoke password tokens: %w", err)
	}
	return nil
}

// SetEmail records an address and whether it has been confirmed.
func (s *Store) SetEmail(ctx context.Context, userID int64, email string, verified bool) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET email = ?, email_verified = ? WHERE id = ?`,
		email, boolToInt(verified), userID); err != nil {
		return fmt.Errorf("set email: %w", err)
	}
	return nil
}
