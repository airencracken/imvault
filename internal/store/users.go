// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/airencracken/comfylib/displaytime"
	"strings"

	"imvault/internal/closer"
	"imvault/internal/models"
)

// CountUsers returns the number of accounts, leaving out requests to join
// that are still waiting.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE join_nonce IS NULL`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count users: %w", err)
	}
	return n, nil
}

// NewUser is the set of fields needed to create an account.
type NewUser struct {
	Username     string
	Email        string
	PasswordHash string

	// Role is what the account may do beyond its own content. An invalid or
	// empty role becomes an ordinary member.
	Role models.Role
	// QuotaBytes caps stored original bytes; zero means unlimited.
	QuotaBytes        int64
	CanInvite         bool
	InvitedBy         *int64
	InvitedByUsername string
	InvitationID      *int64
}

// CreateUser inserts a new account. It returns ErrConflict when the username
// or email is already taken.
func (s *Store) CreateUser(ctx context.Context, in NewUser) (*models.User, error) {
	return createUser(ctx, s.db, in)
}

// createUser is CreateUser against a caller-supplied handle, so registration
// with an invitation can create the account and consume the use in one
// transaction.
func createUser(ctx context.Context, ex execer, in NewUser) (*models.User, error) {
	if in.QuotaBytes < 0 {
		in.QuotaBytes = 0
	}
	if !in.Role.Valid() {
		in.Role = models.RoleMember
	}
	created := nowUnix()

	res, err := ex.ExecContext(ctx, `
		INSERT INTO users (username, email, password_hash, role, quota_bytes, storage_used, created_at,
			can_invite, invited_by, invited_by_username, invitation_id)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?)`,
		in.Username, in.Email, in.PasswordHash, string(in.Role), in.QuotaBytes, created,
		in.CanInvite, nullableInt64(in.InvitedBy), in.InvitedByUsername, nullableInt64(in.InvitationID),
	)
	if err != nil {
		if ok, col := isUniqueViolation(err); ok {
			return nil, fmt.Errorf("%w: %s already taken", ErrConflict, col)
		}
		return nil, fmt.Errorf("insert user: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("user id: %w", err)
	}

	return &models.User{
		ID:                id,
		Username:          in.Username,
		Email:             in.Email,
		PasswordHash:      in.PasswordHash,
		Role:              in.Role,
		QuotaBytes:        in.QuotaBytes,
		CreatedAt:         toTime(created),
		CanInvite:         in.CanInvite,
		InvitedBy:         in.InvitedBy,
		InvitedByUsername: in.InvitedByUsername,
		InvitationID:      in.InvitationID,
	}, nil
}

const userColumns = `id, username, email, password_hash, role, disabled,
	email_verified, quota_bytes, storage_used, max_file_bytes, created_at,
	totp_secret, totp_enabled, totp_last_step, can_invite, invited_by,
	invited_by_username, invitation_id, join_nonce IS NOT NULL, join_approved_at IS NOT NULL`

func scanUser(sc rowScanner) (*models.User, error) {
	var (
		u             models.User
		role          string
		disabled      int
		emailVerified int
		totpEnabled   int
		totpLastStep  int64
		created       int64
		invitedBy     sql.NullInt64
		invitationID  sql.NullInt64
		pending       bool
		requested     bool
	)
	if err := sc.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &role,
		&disabled, &emailVerified, &u.QuotaBytes, &u.StorageUsed, &u.MaxFileBytes,
		&created, &u.TOTPSecret, &totpEnabled, &totpLastStep, &u.CanInvite,
		&invitedBy, &u.InvitedByUsername, &invitationID, &pending, &requested); err != nil {
		return nil, err
	}
	u.Role = models.ParseRole(role)
	u.Disabled = disabled != 0
	u.Pending = pending
	u.JoinedByRequest = requested
	u.EmailVerified = emailVerified != 0
	u.TOTPEnabled = totpEnabled != 0
	u.TOTPLastStep = uint64(totpLastStep)
	if invitedBy.Valid {
		u.InvitedBy = &invitedBy.Int64
	}
	if invitationID.Valid {
		u.InvitationID = &invitationID.Int64
	}
	u.CreatedAt = toTime(created)
	return &u, nil
}

// SetUserInvitePermission grants or removes the separately controlled ability
// to issue invitations.
//
// Removing it also revokes every code the member issued that is still open, in
// the same transaction: taking the permission away is how an administrator
// stops a member's invitations, and leaving their codes working would make it
// a gesture.
func (s *Store) SetUserInvitePermission(ctx context.Context, userID int64, allowed bool) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE users SET can_invite = ? WHERE id = ? AND role != 'admin' AND join_nonce IS NULL`, allowed, userID)
		if err != nil {
			return fmt.Errorf("set invite permission: %w", err)
		}
		if affected, err := result.RowsAffected(); err != nil {
			return fmt.Errorf("set invite permission: %w", err)
		} else if affected != 1 {
			return ErrNotFound
		}
		if allowed {
			return nil
		}
		return revokeOpenInvitesByCreator(ctx, tx, userID)
	})
}

// UserByUsername looks up an account by its (case-insensitive) username.
func (s *Store) UserByUsername(ctx context.Context, username string) (*models.User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE username = ? COLLATE NOCASE`, username)
	u, err := scanUser(row)
	if err != nil {
		return nil, mapErr(err)
	}
	return u, nil
}

// UsersByEmail returns every member account using an address. Pending
// requests to join are left out: they are not accounts anybody may sign in
// to or link a provider to yet.
//
// It is a list rather than one row because email is not unique: linking a
// provider assertion by address is only safe when exactly one account matches,
// and "the first row the database felt like returning" is not that.
func (s *Store) UsersByEmail(ctx context.Context, email string) ([]*models.User, error) {
	if strings.TrimSpace(email) == "" {
		return nil, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE email = ? COLLATE NOCASE AND join_nonce IS NULL`, email)
	if err != nil {
		return nil, fmt.Errorf("users by email: %w", err)
	}
	defer closer.Discard(rows)

	var users []*models.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

// UserByEmail looks up a member account by its (case-insensitive) email
// address. Pending requests to join are left out.
func (s *Store) UserByEmail(ctx context.Context, email string) (*models.User, error) {
	if strings.TrimSpace(email) == "" {
		return nil, ErrNotFound
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE email = ? COLLATE NOCASE AND join_nonce IS NULL`, email)
	u, err := scanUser(row)
	if err != nil {
		return nil, mapErr(err)
	}
	return u, nil
}

// UserByID looks up an account by primary key.
func (s *Store) UserByID(ctx context.Context, id int64) (*models.User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = ?`, id)
	u, err := scanUser(row)
	if err != nil {
		return nil, mapErr(err)
	}
	return u, nil
}

// MemberByID looks up an account that is not a request to join still
// waiting. The administrators' account controls use it, so a pending
// account's id gets "no such account" rather than a role, a reset link or
// invitation rights; requests are answered on their own page.
func (s *Store) MemberByID(ctx context.Context, id int64) (*models.User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = ? AND join_nonce IS NULL`, id)
	u, err := scanUser(row)
	if err != nil {
		return nil, mapErr(err)
	}
	return u, nil
}

// ListUsers returns accounts ordered by usage, heaviest first, along with the
// total count for pagination. Requests to join that are still waiting are
// not accounts yet; they are listed on the requests page instead.
func (s *Store) ListUsers(ctx context.Context, limit, offset int) ([]*models.User, int, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE join_nonce IS NULL`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count users: %w", err)
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE join_nonce IS NULL
		 ORDER BY storage_used DESC, username COLLATE NOCASE
		 LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list users: %w", err)
	}
	defer closer.Discard(rows)

	var users []*models.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan user: %w", err)
		}
		users = append(users, u)
	}
	return users, total, rows.Err()
}

// SetUserQuota changes an account's storage cap. Zero means unlimited.
func (s *Store) SetUserQuota(ctx context.Context, userID, quotaBytes int64) error {
	if quotaBytes < 0 {
		quotaBytes = 0
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET quota_bytes = ? WHERE id = ?`, quotaBytes, userID); err != nil {
		return fmt.Errorf("set quota: %w", err)
	}
	return nil
}

// SetUserFileLimit changes the largest single file an account may upload. Zero
// clears the override, leaving the instance defaults in force.
func (s *Store) SetUserFileLimit(ctx context.Context, userID, maxBytes int64) error {
	if maxBytes < 0 {
		maxBytes = 0
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET max_file_bytes = ? WHERE id = ?`, maxBytes, userID); err != nil {
		return fmt.Errorf("set file limit: %w", err)
	}
	return nil
}

// SetUserDisabled enables or disables an account. A disabled account cannot
// sign in and its API keys stop working. Disabling also revokes the account's
// working album share links in the same transaction, so they stay stopped if
// the account is enabled again; removing an account deletes them.
func (s *Store) SetUserDisabled(ctx context.Context, userID int64, disabled bool) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if disabled {
			if err := protectEnabledAdmin(ctx, tx, userID); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, `UPDATE users SET disabled = ? WHERE id = ? AND join_nonce IS NULL`, boolToInt(disabled), userID)
		if err != nil {
			return fmt.Errorf("set disabled: %w", err)
		}
		if affected, err := result.RowsAffected(); err != nil {
			return fmt.Errorf("set disabled: %w", err)
		} else if affected != 1 {
			return ErrNotFound
		}
		if disabled {
			if _, err := revokeMemberAlbumLinks(ctx, tx, userID, nowUnix()); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetUserRole changes what an account may do.
//
// Demoting the last administrator is refused: it would leave the instance with
// nobody able to reach the admin UI or grant the role back.
func (s *Store) SetUserRole(ctx context.Context, userID int64, role models.Role) error {
	if !role.Valid() {
		return fmt.Errorf("set role: %q is not a role", role)
	}

	return s.withTx(ctx, func(tx *sql.Tx) error {
		if !role.IsAdmin() {
			if err := protectEnabledAdmin(ctx, tx, userID); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ? AND join_nonce IS NULL`, string(role), userID)
		if err != nil {
			return fmt.Errorf("set role: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("set role rows: %w", err)
		}
		if rows == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// Read and protect the final enabled administrator under the same transaction
// as the write; concurrent removals cannot both count the other account.
func protectEnabledAdmin(ctx context.Context, tx *sql.Tx, userID int64) error {
	var role string
	var disabled bool
	if err := tx.QueryRowContext(ctx, `SELECT role, disabled FROM users WHERE id = ?`, userID).Scan(&role, &disabled); err != nil {
		return mapErr(err)
	}
	if role != "admin" || disabled {
		return nil
	}
	var admins int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'admin' AND disabled = 0 AND join_nonce IS NULL`).Scan(&admins); err != nil {
		return err
	}
	if admins <= 1 {
		return ErrLastAdmin
	}
	return nil
}

// CountAdmins returns how many enabled administrators exist.
func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE role = 'admin' AND disabled = 0 AND join_nonce IS NULL`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count admins: %w", err)
	}
	return n, nil
}

// DeleteUser removes an account. The caller is responsible for deleting the
// account's stored objects first; the database rows cascade.
//
// The account's open invitations are revoked first, in the same transaction.
// The foreign key only clears their issuer, and a code nobody stands behind any
// more should not keep admitting people.
func (s *Store) DeleteUser(ctx context.Context, userID int64) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if err := protectEnabledAdmin(ctx, tx, userID); err != nil {
			return err
		}
		if err := displaytime.ForgetMember(ctx, tx, userID); err != nil {
			return err
		}
		if err := revokeOpenInvitesByCreator(ctx, tx, userID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID)
		if err != nil {
			return fmt.Errorf("delete user: %w", err)
		}
		return nil
	})
}

// ReserveStorage atomically claims size bytes for an account, refusing when the
// claim would exceed its quota or the instance's ceiling.
//
// Doing this in a single UPDATE is what makes the check safe under concurrent
// uploads: two requests cannot both observe room that only exists once.
//
// totalLimit of zero means the instance has no ceiling, and then the statement
// is the plain per-account one. The extra condition costs a scan of the files
// table, which an instance that does not want a ceiling should not pay for on
// every upload.
func (s *Store) ReserveStorage(ctx context.Context, userID, size, totalLimit int64) error {
	if size <= 0 {
		return nil
	}

	query := `
		UPDATE users SET storage_used = storage_used + ?
		WHERE id = ? AND (quota_bytes = 0 OR storage_used + ? <= quota_bytes)`
	args := []any{size, userID, size}

	if totalLimit > 0 {
		query += `
		  AND (SELECT COALESCE(SUM(size), 0) FROM files) + ? <= ?`
		args = append(args, size, totalLimit)
	}

	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("reserve storage: %w", err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("reserve storage rows: %w", err)
	}
	if affected == 0 {
		return s.refusalReason(ctx, size, totalLimit)
	}
	return nil
}

// refusalReason works out which ceiling a refused reservation hit, so the
// message can say something useful. It only runs on the refusal path.
func (s *Store) refusalReason(ctx context.Context, size, totalLimit int64) error {
	if totalLimit > 0 {
		if total, err := s.TotalStoredBytes(ctx); err == nil && total+size > totalLimit {
			return ErrInstanceFull
		}
	}
	return ErrQuotaExceeded
}

// TotalStoredBytes is every stored original, which is what the instance ceiling
// is measured against, and what the dashboard reports as "stored".
//
// It is derived from the files table rather than kept as a counter, so it
// cannot drift: there is no second source of truth to fall out of step with,
// and no path — a cascade delete, say — that could forget to decrement it.
func (s *Store) TotalStoredBytes(ctx context.Context) (int64, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(size), 0) FROM files`).Scan(&total); err != nil {
		return 0, fmt.Errorf("total stored bytes: %w", err)
	}
	return total, nil
}

// ReleaseStorage gives size bytes back to an account.
//
// The total is clamped at zero so that a double release, or a delete whose
// reserve never happened, cannot drive usage negative.
func (s *Store) ReleaseStorage(ctx context.Context, userID, size int64) error {
	if size <= 0 {
		return nil
	}

	_, err := s.db.ExecContext(ctx, `
		UPDATE users SET storage_used = MAX(0, storage_used - ?) WHERE id = ?`,
		size, userID)
	if err != nil {
		return fmt.Errorf("release storage: %w", err)
	}
	return nil
}

// CheckQuota reports whether an account could store size more bytes, without
// claiming anything. It is a cheap pre-flight so an oversized upload is
// rejected before the work of decoding and writing it.
func (s *Store) CheckQuota(ctx context.Context, userID, size, totalLimit int64) error {
	if size <= 0 {
		return nil
	}

	var (
		quota  int64
		used   int64
		exists bool
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT quota_bytes, storage_used, 1 FROM users WHERE id = ?`, userID).
		Scan(&quota, &used, &exists)
	if err != nil {
		return mapErr(err)
	}
	if quota > 0 && used+size > quota {
		return ErrQuotaExceeded
	}

	if totalLimit > 0 {
		total, err := s.TotalStoredBytes(ctx)
		if err != nil {
			return err
		}
		if total+size > totalLimit {
			return ErrInstanceFull
		}
	}
	return nil
}

// RecomputeStorageUsage recalculates every account's running total from the
// files table and reports how many rows it corrected. It exists so an operator
// can repair drift caused by a crash mid-upload.
func (s *Store) RecomputeStorageUsage(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE users SET storage_used = (
			SELECT COALESCE(SUM(f.size), 0) FROM files f WHERE f.user_id = users.id
		)
		WHERE storage_used <> (
			SELECT COALESCE(SUM(f.size), 0) FROM files f WHERE f.user_id = users.id
		)`)
	if err != nil {
		return 0, fmt.Errorf("recompute storage usage: %w", err)
	}
	return res.RowsAffected()
}

// InstanceStats summarises the whole instance for the admin dashboard.
type InstanceStats struct {
	Users       int
	Admins      int
	Moderators  int
	Disabled    int
	Files       int
	PublicFiles int
	TotalBytes  int64
	ActiveKeys  int
}

// Stats gathers the instance-wide counts shown on the admin dashboard.
func (s *Store) Stats(ctx context.Context) (InstanceStats, error) {
	var stats InstanceStats

	err := s.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM users WHERE join_nonce IS NULL),
			(SELECT COUNT(*) FROM users WHERE role = 'admin' AND join_nonce IS NULL),
			(SELECT COUNT(*) FROM users WHERE role = 'moderator' AND join_nonce IS NULL),
			(SELECT COUNT(*) FROM users WHERE disabled = 1 AND join_nonce IS NULL),
			(SELECT COUNT(*) FROM files),
			(SELECT COUNT(*) FROM files WHERE visibility = 'public' AND trashed_at IS NULL),
			(SELECT COALESCE(SUM(size), 0) FROM files),
			(SELECT COUNT(*) FROM api_keys WHERE expires_at IS NULL OR expires_at > ?)`,
		nowUnix(),
	).Scan(&stats.Users, &stats.Admins, &stats.Moderators, &stats.Disabled, &stats.Files,
		&stats.PublicFiles, &stats.TotalBytes, &stats.ActiveKeys)
	if err != nil {
		return InstanceStats{}, fmt.Errorf("instance stats: %w", err)
	}
	return stats, nil
}
