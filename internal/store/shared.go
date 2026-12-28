// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"time"

	"imvault/internal/closer"
	"imvault/internal/models"
)

// SharedFile is a file its owner shared with every member, and the newest
// shared album it is in, if any.
type SharedFile struct {
	*models.File
	Album, AlbumSlug string
}

// SharedBetween lists the files uploaded from from up to until that every
// member may see. It takes turns between the people who added them, so one
// person's two hundred holiday photos do not hide everybody else's three.
func (s *Store) SharedBetween(ctx context.Context, from, until time.Time, limit int) ([]SharedFile, error) {
	return s.sharedFiles(ctx, `SELECT f.rowid AS pick, f.user_id AS owner, f.created_at AS moment, f.id AS name FROM files f
		WHERE f.created_at >= ? AND f.created_at < ?`, limit, from.Unix(), until.Unix())
}

// SharedTaken lists, in the same way, the files their cameras say were taken
// from from up to until. Cameras record what their clock showed and no zone,
// so only the date and time of day of from and until count. A file whose
// camera details are hidden is left out: being listed would tell its date.
func (s *Store) SharedTaken(ctx context.Context, from, until time.Time, limit int) ([]SharedFile, error) {
	const wall = "2006-01-02T15:04:05"
	return s.sharedFiles(ctx, `SELECT f.rowid AS pick, f.user_id AS owner, b.taken_at AS moment, f.id AS name FROM blobs b JOIN files f ON f.sha256 = b.sha256
		WHERE b.taken_at >= ? AND b.taken_at < ? AND f.show_camera = 1`, limit, from.Format(wall), until.Format(wall))
}

// sharedFiles completes a choice of files with what every member may see.
func (s *Store) sharedFiles(ctx context.Context, choice string, limit int, args ...any) ([]SharedFile, error) {
	const inSharedAlbum = `FROM album_files af JOIN albums a ON a.id = af.album_id
		WHERE af.file_id = f.id AND a.visibility IN ('public', 'members') ORDER BY af.added_at DESC, a.id DESC LIMIT 1`
	rows, err := s.db.QueryContext(ctx, `WITH chosen AS (`+choice+` AND f.user_id IS NOT NULL AND +f.visibility IN ('public', 'members') AND `+expiryClause+`),
		shared AS (SELECT *, row_number() OVER (PARTITION BY owner ORDER BY moment DESC, name DESC) AS turn FROM chosen),
		page AS (SELECT * FROM shared ORDER BY turn, moment DESC, name DESC LIMIT ?)
		SELECT f.id, coalesce((SELECT a.title `+inSharedAlbum+`), ''), coalesce((SELECT a.slug `+inSharedAlbum+`), '')
		FROM page JOIN files f ON f.rowid = page.pick ORDER BY page.turn, page.moment DESC, page.name DESC`,
		append(args, nowUnix(), limit)...)
	if err != nil {
		return nil, fmt.Errorf("list shared files: %w", err)
	}
	defer closer.Discard(rows)
	var list []SharedFile
	for rows.Next() {
		item := SharedFile{File: &models.File{}}
		if err := rows.Scan(&item.ID, &item.Album, &item.AlbumSlug); err != nil {
			return nil, fmt.Errorf("scan shared file: %w", err)
		}
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate shared files: %w", err)
	}
	for i := range list {
		if list[i].File, err = s.FileByID(ctx, list[i].ID); err != nil {
			return nil, err
		}
	}
	return list, nil
}
