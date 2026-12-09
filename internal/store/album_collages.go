// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"
	"fmt"

	"imvault/internal/models"
)

// AlbumCollages returns up to four authorized thumbnail URLs per album: the
// pinned cover first when the viewer may see it, then the newest additions.
// The thumbnail route checks permissions again when the browser requests it.
func (s *Store) AlbumCollages(ctx context.Context, viewer int64, ids []int64) (map[int64][]string, error) {
	previews := make(map[int64][]string, len(ids))
	if len(ids) == 0 {
		return previews, nil
	}
	requested, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	visibility, args := visibilityFilter("f", &viewer)
	args = append(args, nowUnix(), string(requested), viewer)
	rows, err := s.db.QueryContext(ctx, `
 SELECT a.id, (SELECT json_group_array(json_object('id',id,'key',thumb_key,'rotation',rotation))
 FROM (
   SELECT f.id,b.thumb_key,f.rotation FROM album_files af
   JOIN files f ON f.id=af.file_id JOIN blobs b ON b.sha256=f.sha256
   WHERE af.album_id=a.id AND b.thumb_key<>'' AND `+visibility+` AND `+expiryClause+`
   ORDER BY f.id IS a.cover_file_id DESC,af.added_at DESC,f.created_at DESC,f.id DESC LIMIT 4
 ))
 FROM json_each(?) requested JOIN albums a ON a.id=requested.value
 WHERE a.user_id=? OR a.visibility IN ('public','members')`, args...)
	if err != nil {
		return nil, fmt.Errorf("read album previews: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var album int64
		var raw string
		if err := rows.Scan(&album, &raw); err != nil {
			return nil, err
		}
		var thumbnails []struct {
			ID       string `json:"id"`
			Key      string `json:"key"`
			Rotation int    `json:"rotation"`
		}
		if err := json.Unmarshal([]byte(raw), &thumbnails); err != nil {
			return nil, err
		}
		for _, thumbnail := range thumbnails {
			file := models.File{ID: thumbnail.ID, ThumbKey: thumbnail.Key, Rotation: thumbnail.Rotation}
			previews[album] = append(previews[album], file.ThumbURL())
		}
	}
	return previews, rows.Err()
}

// OwnAlbumWithVisibleCount loads one of owner's albums with FileCount limited
// to the files owner can currently see, which is what a cover's "+N" badge may
// count. Somebody else's album is reported as missing.
func (s *Store) OwnAlbumWithVisibleCount(ctx context.Context, owner, albumID int64) (*models.Album, error) {
	columns, args := visibleAlbumColumns(owner)
	row := s.db.QueryRowContext(ctx, `SELECT `+columns+`
		FROM albums a LEFT JOIN users u ON u.id = a.user_id
		WHERE a.id = ? AND a.user_id = ?`, append(args, albumID, owner)...)
	album, err := scanAlbum(row)
	if err != nil {
		return nil, mapErr(err)
	}
	return album, nil
}
