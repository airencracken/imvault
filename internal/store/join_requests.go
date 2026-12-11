// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/airencracken/comfylib/join"
	"golang.org/x/crypto/bcrypt"

	"imvault/internal/ids"
)

// JoinRequests keeps comfylib join's pending accounts on the users table. An
// account is pending while join_nonce is set; approval clears it and keeps
// the request as the record of how the account joined.
type JoinRequests struct {
	s *Store
	// quota is the storage cap an approved account starts with, the same as
	// any other new account.
	quota int64
}

// JoinRequests returns the join.Store for this database. quotaBytes is what a
// new account's storage cap is; zero means unlimited.
func (s *Store) JoinRequests(quotaBytes int64) *JoinRequests {
	if quotaBytes < 0 {
		quotaBytes = 0
	}
	return &JoinRequests{s: s, quota: quotaBytes}
}

var _ join.Store = (*JoinRequests)(nil)

// joinColumns are what Lookup and List read, in scanJoin's order.
const joinColumns = `id, username, join_nonce, join_requested_at, join_message, join_via,
	join_approved_at, join_approved_by`

func scanJoin(sc rowScanner) (join.Request, error) {
	var (
		r                  join.Request
		nonce              sql.NullString
		requested          sql.NullInt64
		approved, approver sql.NullInt64
	)
	if err := sc.Scan(&r.ID, &r.Username, &nonce, &requested, &r.Message, &r.Via, &approved, &approver); err != nil {
		return join.Request{}, err
	}
	r.State = join.Member
	if nonce.Valid {
		r.State = join.Pending
		r.Nonce = nonce.String
	}
	// A member who did not join by request carries no record, whatever is
	// left in the columns.
	if r.State == join.Member && !approved.Valid {
		r.Message, r.Via = "", ""
		return r, nil
	}
	if requested.Valid {
		r.Requested = time.Unix(requested.Int64, 0).UTC()
	}
	if approved.Valid {
		r.Approved = time.Unix(approved.Int64, 0).UTC()
	}
	if approver.Valid {
		r.Approver = approver.Int64
	}
	return r, nil
}

// placeholderHash is the password a request made through a provider gets: a
// random one nobody knows, as for any account made that way, rather than an
// empty hash a later path could misread as "no password needed".
func placeholderHash() (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(ids.Token(32)), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("placeholder password: %w", err)
	}
	return string(hash), nil
}

// Create makes a pending account in one transaction: the username check, the
// cap and the insert, and the identity link for a provider request. The
// database opens transactions with BEGIN IMMEDIATE (_txlock=immediate), which
// takes SQLite's one write lock before the count, so concurrent requests
// cannot pass the cap or share a username.
func (j *JoinRequests) Create(ctx context.Context, account join.NewAccount, limit int) (join.Request, error) {
	// join always sends a nonce; a caller that leaves it out gets a fresh
	// one, never an account without one.
	if account.Nonce == "" {
		account.Nonce = join.NewNonce()
	}
	if !join.ValidNonce(account.Nonce) || !join.ValidVia(account.Via) || account.Requested.IsZero() {
		return join.Request{}, fmt.Errorf("store: an incomplete request: %w", join.ErrConfig)
	}
	hash := account.PasswordHash
	providerRequest := !account.Identity.IsZero()
	if providerRequest != (hash == "") {
		return join.Request{}, fmt.Errorf("store: a request has a password or an identity, not both: %w", join.ErrConfig)
	}
	if providerRequest {
		var err error
		if hash, err = placeholderHash(); err != nil {
			return join.Request{}, err
		}
	}
	requested := account.Requested.UTC().Truncate(time.Second)
	var created join.Request
	err := j.s.withTx(ctx, func(tx *sql.Tx) error {
		if err := roomFor(ctx, tx, account.Username, requested, limit); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `
			INSERT INTO users (username, email, password_hash, role, quota_bytes, storage_used, created_at,
				join_nonce, join_requested_at, join_message, join_via)
			VALUES (?, '', ?, 'member', ?, 0, ?, ?, ?, ?, ?)`,
			account.Username, hash, j.quota, requested.Unix(),
			account.Nonce, requested.Unix(), account.Message, account.Via)
		if err != nil {
			if ok, _ := isUniqueViolation(err); ok {
				return join.ErrTaken
			}
			return fmt.Errorf("insert request: %w", err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			return fmt.Errorf("request id: %w", err)
		}
		if providerRequest {
			if err := linkPendingIdentity(ctx, tx, id, account.Identity, requested); err != nil {
				return err
			}
		}
		created = join.Request{ID: id, Username: account.Username, Message: account.Message, Via: account.Via,
			Requested: requested, Nonce: account.Nonce, State: join.Pending}
		return nil
	})
	if err != nil {
		return join.Request{}, err
	}
	return created, nil
}

// roomFor checks, inside Create's transaction, that the username is free in
// any case and that fewer than limit requests are waiting.
func roomFor(ctx context.Context, tx *sql.Tx, username string, requested time.Time, limit int) error {
	var taken bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE username = ? COLLATE NOCASE)`,
		username).Scan(&taken); err != nil {
		return fmt.Errorf("check username: %w", err)
	}
	if taken {
		return join.ErrTaken
	}
	var waiting int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE join_nonce IS NOT NULL AND join_requested_at > ?`,
		requested.Add(-join.Lifetime).Unix()).Scan(&waiting); err != nil {
		return fmt.Errorf("count requests: %w", err)
	}
	if waiting >= limit {
		return join.ErrPaused
	}
	return nil
}

// linkPendingIdentity links a provider identity to the new pending account and
// records that nobody knows its password, in the request's transaction.
func linkPendingIdentity(ctx context.Context, tx *sql.Tx, id int64, identity join.Identity, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO user_identities (user_id, issuer, subject, email, created_at, last_login)
		VALUES (?, ?, ?, '', ?, NULL)`, id, identity.Issuer, identity.Subject, at.Unix()); err != nil {
		if ok, _ := isUniqueViolation(err); ok {
			// The identity already belongs to an account, so this person
			// already has one; the caller signs them in instead.
			return ErrConflict
		}
		return fmt.Errorf("link identity: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_set = 0 WHERE id = ?`, id); err != nil {
		return fmt.Errorf("mark password unset: %w", err)
	}
	return nil
}

// Lookup returns the account with the id as join sees it.
func (j *JoinRequests) Lookup(ctx context.Context, id int64) (join.Request, error) {
	r, err := scanJoin(j.s.db.QueryRowContext(ctx, `SELECT `+joinColumns+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return join.Request{}, join.ErrNotFound
	}
	if err != nil {
		return join.Request{}, fmt.Errorf("look up request: %w", err)
	}
	return r, nil
}

// List returns the requests waiting since since, oldest first.
func (j *JoinRequests) List(ctx context.Context, since time.Time) ([]join.Request, error) {
	rows, err := j.s.db.QueryContext(ctx, `SELECT `+joinColumns+` FROM users
		WHERE join_nonce IS NOT NULL AND join_requested_at > ?
		ORDER BY join_requested_at, id`, since.Unix())
	if err != nil {
		return nil, fmt.Errorf("list requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []join.Request
	for rows.Next() {
		r, err := scanJoin(rows)
		if err != nil {
			return nil, fmt.Errorf("scan request: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Count counts the requests waiting since since.
func (j *JoinRequests) Count(ctx context.Context, since time.Time) (int, error) {
	var n int
	if err := j.s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users
		WHERE join_nonce IS NOT NULL AND join_requested_at > ?`, since.Unix()).Scan(&n); err != nil {
		return 0, fmt.Errorf("count requests: %w", err)
	}
	return n, nil
}

// Approve makes the pending account an ordinary member in one statement. It
// never touches the role, which is member for every pending account.
func (j *JoinRequests) Approve(ctx context.Context, key join.Key, approver int64, at, since time.Time) (bool, error) {
	result, err := j.s.db.ExecContext(ctx, `
		UPDATE users SET join_nonce = NULL, join_approved_by = ?, join_approved_at = ?
		WHERE id = ? AND join_nonce = ? AND join_requested_at > ?`,
		approver, at.Unix(), key.ID, key.Nonce, since.Unix())
	return affectedOne(result, err, "approve request")
}

// Remove deletes the pending account with the key. The identity link goes
// with it through its foreign key.
func (j *JoinRequests) Remove(ctx context.Context, key join.Key) (bool, error) {
	result, err := j.s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ? AND join_nonce = ?`, key.ID, key.Nonce)
	return affectedOne(result, err, "remove request")
}

// Expire deletes every request not answered by before.
func (j *JoinRequests) Expire(ctx context.Context, before time.Time) (int, error) {
	result, err := j.s.db.ExecContext(ctx, `DELETE FROM users WHERE join_nonce IS NOT NULL AND join_requested_at <= ?`, before.Unix())
	if err != nil {
		return 0, fmt.Errorf("expire requests: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("expire requests: %w", err)
	}
	return int(n), nil
}

func affectedOne(result sql.Result, err error, what string) (bool, error) {
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	return n == 1, nil
}

// JoinOwnerAddresses lists the confirmed addresses of every enabled
// administrator, for the email about a new request to join.
func (s *Store) JoinOwnerAddresses(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT email FROM users
		WHERE role = 'admin' AND disabled = 0 AND join_nonce IS NULL AND email_verified = 1 AND email <> ''
		ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("administrator addresses: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return nil, fmt.Errorf("administrator addresses: %w", err)
		}
		out = append(out, email)
	}
	return out, rows.Err()
}
