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
	const inSharedAlbum = `FROM album_files af JOIN albums a ON a.id = af.album_id
		WHERE af.file_id = f.id AND a.visibility IN ('public', 'members') ORDER BY af.added_at DESC, a.id DESC LIMIT 1`
	rows, err := s.db.QueryContext(ctx, `WITH shared AS (
		SELECT f.rowid AS pick, f.created_at AS added, f.id AS name,
			row_number() OVER (PARTITION BY f.user_id ORDER BY f.created_at DESC, f.id DESC) AS turn
		FROM files f WHERE f.created_at >= ? AND f.created_at < ? AND f.user_id IS NOT NULL
			AND +f.visibility IN ('public', 'members') AND `+expiryClause+`),
		page AS (SELECT * FROM shared ORDER BY turn, added DESC, name DESC LIMIT ?)
		SELECT f.id, coalesce((SELECT a.title `+inSharedAlbum+`), ''), coalesce((SELECT a.slug `+inSharedAlbum+`), '')
		FROM page JOIN files f ON f.rowid = page.pick ORDER BY page.turn, page.added DESC, page.name DESC`,
		from.Unix(), until.Unix(), nowUnix(), limit)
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
