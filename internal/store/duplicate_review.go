// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"

	"imvault/internal/models"
)

const duplicateGroups = `WITH groups AS (
 SELECT min(f.id) AS example, count(*) AS copies, max(f.created_at) AS latest
 FROM files f WHERE f.user_id=? AND ` + expiryClause + ` AND f.sha256<>''
 GROUP BY f.sha256 HAVING count(*)>1
) `

type DuplicateGroup struct {
	Example models.File
	Copies  int
}

func (s *Store) CountDuplicateGroups(ctx context.Context, owner int64) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, duplicateGroups+"SELECT count(*) FROM groups", owner, nowUnix()).Scan(&count)
	return count, err
}

func (s *Store) DuplicateGroups(ctx context.Context, owner int64, limit, offset int) ([]DuplicateGroup, error) {
	rows, err := s.db.QueryContext(ctx, duplicateGroups+`
 SELECT f.id,f.original_name,f.rotation,coalesce(b.thumb_key,''),g.copies
 FROM groups g JOIN files f ON f.id=g.example LEFT JOIN blobs b ON b.sha256=f.sha256
 ORDER BY g.latest DESC,g.example LIMIT ? OFFSET ?`, owner, nowUnix(), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var groups []DuplicateGroup
	for rows.Next() {
		var group DuplicateGroup
		file := &group.Example
		if err := rows.Scan(&file.ID, &file.OriginalName, &file.Rotation, &file.ThumbKey, &group.Copies); err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, rows.Err()
}

const matchingCopies = `WITH source AS (
 SELECT f.sha256 FROM files f WHERE f.id=? AND f.user_id=? AND ` + expiryClause + ` AND f.sha256<>''
) `

func (s *Store) CountDuplicateCopies(ctx context.Context, owner int64, id string) (int, error) {
	now := nowUnix()
	var count int
	err := s.db.QueryRowContext(ctx, matchingCopies+`
 SELECT count(*) FROM files f JOIN source ON source.sha256=f.sha256
 WHERE f.user_id=? AND `+expiryClause, id, owner, now, owner, now).Scan(&count)
	return count, err
}

func (s *Store) DuplicateCopies(ctx context.Context, owner int64, id string, limit, offset int) ([]*models.File, error) {
	now := nowUnix()
	rows, err := s.db.QueryContext(ctx, matchingCopies+`SELECT `+fileColumns+` `+fileFrom+`
 JOIN source ON source.sha256=f.sha256 WHERE f.user_id=? AND `+expiryClause+`
 ORDER BY f.created_at DESC,f.id DESC LIMIT ? OFFSET ?`, id, owner, now, owner, now, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var files []*models.File
	for rows.Next() {
		file, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, rows.Err()
}
