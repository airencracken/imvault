// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"time"

	"imvault/internal/closer"
	"imvault/internal/models"
)

// OnThisDayLimit is the most photos the strip shows.
const OnThisDayLimit = 12

// OnThisDay returns the owner's own photos and clips taken on today's month and
// day in an earlier year, most recent year first. Capture dates are camera wall
// time, so "today" is the owner's calendar date and no timezone is applied to
// the stored value. On 28 February of a year without a 29th, photos taken on
// 29 February are included too, so they still come round.
func (s *Store) OnThisDay(ctx context.Context, owner int64, today time.Time) ([]*models.File, error) {
	days := []string{today.Format("01-02")}
	if today.Month() == time.February && today.Day() == 28 && !leapYear(today.Year()) {
		days = append(days, "02-29")
	}
	placeholders := "?"
	if len(days) == 2 {
		placeholders = "?, ?"
	}
	args := []any{owner, nowUnix()}
	for _, day := range days {
		args = append(args, day)
	}
	args = append(args, fmt.Sprintf("%04d", today.Year()), OnThisDayLimit)
	// The date narrows the most, so the query starts from blobs_month_day
	// and joins each photo taken on the day to the owner's files. CROSS JOIN
	// fixes that order: left to choose, SQLite would read every file the
	// owner has and check each one's date.
	rows, err := s.db.QueryContext(ctx, `SELECT `+fileColumns+`
		FROM blobs b CROSS JOIN files f LEFT JOIN users u ON u.id = f.user_id
		WHERE f.sha256 = b.sha256 AND f.user_id = ? AND `+expiryClause+` AND b.thumb_key <> ''
		  AND length(b.taken_at) >= 10 AND substr(b.taken_at, 6, 5) IN (`+placeholders+`)
		  AND substr(b.taken_at, 1, 4) < ?
		ORDER BY b.taken_at DESC, f.id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("on this day: %w", err)
	}
	defer closer.Discard(rows)
	var files []*models.File
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, rows.Err()
}

func leapYear(year int) bool { return year%4 == 0 && (year%100 != 0 || year%400 == 0) }

// OnThisDayEnabled reports whether the account wants the strip. It is on
// unless the account turned it off.
func (s *Store) OnThisDayEnabled(ctx context.Context, id int64) (bool, error) {
	var on bool
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(p.on_this_day, 1) FROM users u
		LEFT JOIN library_preferences p ON p.user_id = u.id WHERE u.id = ?`, id).Scan(&on)
	return on, mapErr(err)
}

// SetOnThisDay turns the strip on or off for an account.
func (s *Store) SetOnThisDay(ctx context.Context, id int64, on bool) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO library_preferences (user_id, on_this_day)
		SELECT id, ? FROM users WHERE id = ?
		ON CONFLICT (user_id) DO UPDATE SET on_this_day = excluded.on_this_day`, on, id)
	if err != nil {
		return fmt.Errorf("set on this day: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}
