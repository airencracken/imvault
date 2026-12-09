// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"imvault/internal/models"
)

type PhotoStack struct {
	ID    int64
	Cover string
	Files []*models.File
}

type PhotoFingerprint struct {
	Difference, Center uint64
	Color              int
}

func (s *Store) PhotoFingerprint(ctx context.Context, sha, thumb string) (PhotoFingerprint, bool, error) {
	var difference, center int64
	var color int
	err := s.db.QueryRowContext(ctx, "SELECT difference,center,color FROM photo_fingerprints WHERE sha256=? AND rendition=?", sha, thumb).Scan(&difference, &center, &color)
	if errors.Is(err, sql.ErrNoRows) {
		return PhotoFingerprint{}, false, nil
	}
	return PhotoFingerprint{uint64(difference), uint64(center), color}, err == nil, err
}

func (s *Store) SavePhotoFingerprint(ctx context.Context, sha, thumb string, hash PhotoFingerprint) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO photo_fingerprints(sha256,rendition,difference,center,color)
 SELECT sha256,thumb_key,?,?,? FROM blobs WHERE sha256=? AND thumb_key=?
 ON CONFLICT(sha256) DO UPDATE SET rendition=excluded.rendition,difference=excluded.difference,
 center=excluded.center,color=excluded.color`, int64(hash.Difference), int64(hash.Center), hash.Color, sha, thumb)
	return err
}

func (s *Store) StackCandidates(ctx context.Context, owner int64, limit, offset int) ([]*models.File, error) {
	return s.stackPhotos(ctx, ` WHERE f.user_id=? AND `+expiryClause+` AND f.kind='image' AND b.thumb_key<>''
 AND NOT EXISTS(SELECT 1 FROM photo_stack_items it WHERE it.file_id=f.id)
 ORDER BY f.created_at DESC,f.id DESC LIMIT ? OFFSET ?`, owner, nowUnix(), limit, offset)
}

func (s *Store) stackPhotos(ctx context.Context, clause string, args ...any) ([]*models.File, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+fileColumns+" "+fileFrom+clause, args...)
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

func (s *Store) PhotoStacks(ctx context.Context, owner int64) ([]PhotoStack, error) {
	now := nowUnix()
	rows, err := s.db.QueryContext(ctx, `SELECT st.id,f.id,f.original_name,f.rotation,coalesce(b.thumb_key,'')
 FROM photo_stacks st JOIN files f ON f.id=(
   SELECT candidate.id FROM photo_stack_items it JOIN files candidate ON candidate.id=it.file_id
   WHERE it.stack_id=st.id AND candidate.user_id=st.user_id AND candidate.trashed_at IS NULL
      AND (candidate.expires_at IS NULL OR candidate.expires_at>?)
   ORDER BY (candidate.id=st.cover_id) DESC,candidate.id LIMIT 1
 )
 LEFT JOIN blobs b ON b.sha256=f.sha256 WHERE st.user_id=? ORDER BY st.id DESC`, now, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stacks []PhotoStack
	for rows.Next() {
		var stack PhotoStack
		var cover models.File
		if err := rows.Scan(&stack.ID, &cover.ID, &cover.OriginalName, &cover.Rotation, &cover.ThumbKey); err != nil {
			return nil, err
		}
		stack.Cover, stack.Files = cover.ID, []*models.File{&cover}
		stacks = append(stacks, stack)
	}
	return stacks, rows.Err()
}

func (s *Store) PhotoStack(ctx context.Context, owner, id int64) (PhotoStack, error) {
	stack := PhotoStack{ID: id}
	err := s.db.QueryRowContext(ctx, "SELECT coalesce(cover_id,'') FROM photo_stacks WHERE id=? AND user_id=?", id, owner).Scan(&stack.Cover)
	if errors.Is(err, sql.ErrNoRows) {
		return PhotoStack{}, ErrNotFound
	}
	if err != nil {
		return PhotoStack{}, err
	}
	stack.Files, err = s.stackPhotos(ctx, ` JOIN photo_stack_items it ON it.file_id=f.id
 WHERE it.stack_id=? AND f.user_id=? AND `+expiryClause+` ORDER BY (f.id=?) DESC,f.created_at DESC,f.id`, id, owner, nowUnix(), stack.Cover)
	if len(stack.Files) != 0 {
		stack.Cover = stack.Files[0].ID
	}
	return stack, err
}

func (s *Store) CreatePhotoStack(ctx context.Context, owner int64, files []string, cover string) (int64, error) {
	if len(files) < 2 || len(files) > 12 || !slices.Contains(files, cover) {
		return 0, ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	if err := tx.QueryRowContext(ctx, "INSERT INTO photo_stacks(user_id) VALUES(?) RETURNING id", owner).Scan(&id); err != nil {
		return 0, err
	}
	for _, file := range files {
		result, err := tx.ExecContext(ctx, `INSERT INTO photo_stack_items(stack_id,file_id)
 SELECT ?,f.id FROM files f WHERE f.id=? AND f.user_id=? AND f.kind='image' AND `+expiryClause+`
 ON CONFLICT(file_id) DO NOTHING`, id, file, owner, nowUnix())
		if err := rowChanged(result, err); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE photo_stacks SET cover_id=? WHERE id=?", cover, id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Store) UpdatePhotoStack(ctx context.Context, owner, id int64, action, file string) error {
	switch action {
	case "cover":
		return rowChanged(s.db.ExecContext(ctx, `UPDATE photo_stacks SET cover_id=?
 WHERE id=? AND user_id=? AND EXISTS(SELECT 1 FROM photo_stack_items it JOIN files f ON f.id=it.file_id
 WHERE it.stack_id=photo_stacks.id AND f.id=? AND f.user_id=photo_stacks.user_id AND `+expiryClause+`)`, file, id, owner, file, nowUnix()))
	case "remove":
		return rowChanged(s.db.ExecContext(ctx, "DELETE FROM photo_stacks WHERE id=? AND user_id=?", id, owner))
	default:
		return ErrConflict
	}
}

func rowChanged(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrNotFound
	}
	return err
}
