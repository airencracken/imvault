// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"imvault/internal/closer"
	"imvault/internal/ids"
	"imvault/internal/models"
)

const albumDetails = `a.id, a.user_id, a.title, a.slug, a.description, a.visibility, a.access, a.created_at, COALESCE(u.username, '')`
const albumCount = `, (SELECT COUNT(*) FROM album_files af JOIN files f ON f.id = af.file_id WHERE af.album_id = a.id AND `
const albumColumns = albumDetails + albumCount + `f.trashed_at IS NULL)`

// uncountedAlbumColumns leaves FileCount at zero, for a caller that never
// shows it. Counting reads every file in the album, which on a large album is
// most of what a page costs.
const uncountedAlbumColumns = albumDetails + `, 0`

func visibleAlbumColumns(viewerID int64) (string, []any) {
	visibility, args := visibilityFilter("f", &viewerID)
	return albumDetails + albumCount + visibility + " AND " + expiryClause + ")", append(args, nowUnix())
}

func scanAlbum(sc rowScanner) (*models.Album, error) {
	var (
		a          models.Album
		visibility string
		access     string
		created    int64
	)
	if err := sc.Scan(&a.ID, &a.UserID, &a.Title, &a.Slug, &a.Description,
		&visibility, &access, &created, &a.Username, &a.FileCount); err != nil {
		return nil, err
	}
	a.Visibility = models.ParseVisibility(visibility)
	a.Access = models.ParseAlbumAccess(access)
	a.CreatedAt = toTime(created)
	return &a, nil
}

// AlbumInput is the mutable shape of an album: what it takes to create one, and
// what changing one changes.
//
// It is a struct rather than a parameter list because several of the fields are
// the same type, and a caller who swapped two of them would compile and be
// wrong.
type AlbumInput struct {
	Title       string
	Description string
	Visibility  models.Visibility
	Access      models.AlbumAccess
}

// normalised fills in anything the caller left out with the closed, cautious
// answer rather than the zero value.
func (in AlbumInput) normalised() AlbumInput {
	in.Title = models.Truncate(strings.TrimSpace(in.Title), 120)
	if !in.Visibility.Valid() {
		in.Visibility = models.VisibilityPrivate
	}
	if !in.Access.Valid() {
		in.Access = models.AlbumAccessOwner
	}
	return in
}

// CreateAlbum inserts an album, deriving a unique slug from the title.
func (s *Store) CreateAlbum(ctx context.Context, userID int64, in AlbumInput) (*models.Album, error) {
	return createAlbum(ctx, s.db, userID, in)
}

// createAlbum accepts either the database or a transaction so callers can
// create an album and its initial memberships atomically.
func createAlbum(ctx context.Context, writer execer, userID int64, in AlbumInput) (*models.Album, error) {
	in = in.normalised()
	if in.Title == "" {
		return nil, fmt.Errorf("album title is empty")
	}

	title := in.Title
	description := in.Description
	visibility := in.Visibility
	access := in.Access

	base := ids.Slug(title)
	created := nowUnix()

	var album models.Album
	for attempt := 0; attempt < 8; attempt++ {
		slug := base
		if attempt > 0 {
			slug = fmt.Sprintf("%s-%s", base, ids.New(4))
		}

		res, err := writer.ExecContext(ctx, `
			INSERT INTO albums (user_id, title, slug, description, visibility, access, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			userID, title, slug, description, string(visibility), string(access), created,
		)
		if err != nil {
			if ok, col := isUniqueViolation(err); ok && strings.Contains(col, "slug") {
				continue // slug collision, try a suffixed one
			}
			return nil, fmt.Errorf("insert album: %w", err)
		}

		id, err := res.LastInsertId()
		if err != nil {
			return nil, fmt.Errorf("album id: %w", err)
		}
		album = models.Album{
			ID:          id,
			UserID:      userID,
			Title:       title,
			Slug:        slug,
			Description: description,
			Visibility:  visibility,
			Access:      access,
			CreatedAt:   toTime(created),
		}
		return &album, nil
	}

	return nil, fmt.Errorf("could not allocate a unique album slug for %q", title)
}

// AlbumByID loads an album by primary key.
func (s *Store) AlbumByID(ctx context.Context, id int64) (*models.Album, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+albumColumns+` FROM albums a LEFT JOIN users u ON u.id = a.user_id WHERE a.id = ?`, id)
	a, err := scanAlbum(row)
	if err != nil {
		return nil, mapErr(err)
	}
	return a, nil
}

// AlbumBySlug loads an album by its URL slug.
func (s *Store) AlbumBySlug(ctx context.Context, slug string) (*models.Album, error) {
	return s.albumWhere(ctx, albumColumns, `a.slug = ?`, slug)
}

// AlbumByIDVisibleTo loads an album by primary key, counting only the files
// in it that the viewer may see, which is what the viewer's listing of it
// shows.
func (s *Store) AlbumByIDVisibleTo(ctx context.Context, id, viewerID int64) (*models.Album, error) {
	columns, args := visibleAlbumColumns(viewerID)
	row := s.db.QueryRowContext(ctx,
		`SELECT `+columns+` FROM albums a LEFT JOIN users u ON u.id = a.user_id WHERE a.id = ?`, append(args, id)...)
	a, err := scanAlbum(row)
	if err != nil {
		return nil, mapErr(err)
	}
	return a, nil
}

// AlbumBySlugUncounted loads an album by its URL slug without counting its
// files: FileCount is zero.
func (s *Store) AlbumBySlugUncounted(ctx context.Context, slug string) (*models.Album, error) {
	return s.albumWhere(ctx, uncountedAlbumColumns, `a.slug = ?`, slug)
}

// AlbumByIDUncounted loads an album by primary key without counting its
// files: FileCount is zero.
func (s *Store) AlbumByIDUncounted(ctx context.Context, id int64) (*models.Album, error) {
	return s.albumWhere(ctx, uncountedAlbumColumns, `a.id = ?`, id)
}

func (s *Store) albumWhere(ctx context.Context, columns, where string, arg any) (*models.Album, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+columns+` FROM albums a LEFT JOIN users u ON u.id = a.user_id WHERE `+where, arg)
	a, err := scanAlbum(row)
	if err != nil {
		return nil, mapErr(err)
	}
	return a, nil
}

// AlbumChoices lists the albums a member might file photos into, without
// counting their files: their own, newest first, then up to 100 albums other
// people made that they can see. The caller decides which of the second kind
// accept contributions.
func (s *Store) AlbumChoices(ctx context.Context, userID int64) ([]*models.Album, error) {
	own, err := s.albumsByUser(ctx, userID, uncountedAlbumColumns, nil)
	if err != nil {
		return nil, err
	}
	others, err := s.albumsVisibleTo(ctx, userID, uncountedAlbumColumns, nil)
	return append(own, others...), err
}

// AlbumsByUser lists an account's albums, newest first.
func (s *Store) AlbumsByUser(ctx context.Context, userID int64) ([]*models.Album, error) {
	return s.albumsByUser(ctx, userID, albumColumns, nil)
}

// AlbumsByUserWithVisibleCounts counts only the files that the owner can
// currently see in each album.
func (s *Store) AlbumsByUserWithVisibleCounts(ctx context.Context, userID int64) ([]*models.Album, error) {
	columns, args := visibleAlbumColumns(userID)
	return s.albumsByUser(ctx, userID, columns, args)
}

func (s *Store) albumsByUser(ctx context.Context, userID int64, columns string, args []any) ([]*models.Album, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+columns+`
		 FROM albums a LEFT JOIN users u ON u.id = a.user_id
		 WHERE a.user_id = ?
		ORDER BY a.created_at DESC`, append(args, userID)...)
	if err != nil {
		return nil, fmt.Errorf("list albums: %w", err)
	}
	defer closer.Discard(rows)

	var albums []*models.Album
	for rows.Next() {
		a, err := scanAlbum(rows)
		if err != nil {
			return nil, fmt.Errorf("scan album: %w", err)
		}
		albums = append(albums, a)
	}
	return albums, rows.Err()
}

// UpdateAlbum changes an album's mutable fields.
func (s *Store) UpdateAlbum(ctx context.Context, id int64, in AlbumInput) error {
	in = in.normalised()
	if in.Title == "" {
		return fmt.Errorf("album title is empty")
	}

	if _, err := s.db.ExecContext(ctx, `
		UPDATE albums SET title = ?, description = ?, visibility = ?, access = ?
		WHERE id = ?`,
		in.Title, in.Description, string(in.Visibility), string(in.Access), id); err != nil {
		return fmt.Errorf("update album: %w", err)
	}
	return nil
}

// DeleteAlbum removes an album. Files inside it are unaffected.
func (s *Store) DeleteAlbum(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM albums WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete album: %w", err)
	}
	return nil
}

// AddFileToAlbum is idempotent.
func (s *Store) AddFileToAlbum(ctx context.Context, albumID int64, fileID string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO album_files (album_id, file_id, added_at) VALUES (?, ?, ?)
		ON CONFLICT (album_id, file_id) DO NOTHING`,
		albumID, fileID, nowUnix())
	if err != nil {
		return fmt.Errorf("add file to album: %w", err)
	}
	return nil
}

// RemoveFileFromAlbum detaches a file from an album.
func (s *Store) RemoveFileFromAlbum(ctx context.Context, albumID int64, fileID string) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM album_files WHERE album_id = ? AND file_id = ?`, albumID, fileID); err != nil {
		return fmt.Errorf("remove file from album: %w", err)
	}
	return nil
}

// AlbumMembership returns the set of file ids currently in an album.
func (s *Store) AlbumMembership(ctx context.Context, albumID int64) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT file_id FROM album_files WHERE album_id = ?`, albumID)
	if err != nil {
		return nil, fmt.Errorf("album membership: %w", err)
	}
	defer closer.Discard(rows)

	members := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan album member: %w", err)
		}
		members[id] = true
	}
	return members, rows.Err()
}

// AlbumsForFile lists the albums a file belongs to.
func (s *Store) AlbumsForFile(ctx context.Context, fileID string) ([]*models.Album, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+albumColumns+`
		 FROM albums a
		 LEFT JOIN users u ON u.id = a.user_id
		 JOIN album_files af ON af.album_id = a.id
		 WHERE af.file_id = ?
		 ORDER BY a.title COLLATE NOCASE`, fileID)
	if err != nil {
		return nil, fmt.Errorf("albums for file: %w", err)
	}
	defer closer.Discard(rows)

	var albums []*models.Album
	for rows.Next() {
		a, err := scanAlbum(rows)
		if err != nil {
			return nil, fmt.Errorf("scan album: %w", err)
		}
		albums = append(albums, a)
	}
	return albums, rows.Err()
}

// AlbumsVisibleTo lists albums the viewer may see but does not own, newest
// first.
//
// This is how a shared album is discovered. Without it the only way to reach
// somebody else's album would be to be handed its link, which is not a
// collection a group can actually use.
func (s *Store) AlbumsVisibleTo(ctx context.Context, viewerID int64) ([]*models.Album, error) {
	columns, args := visibleAlbumColumns(viewerID)
	return s.albumsVisibleTo(ctx, viewerID, columns, args)
}

func (s *Store) albumsVisibleTo(ctx context.Context, viewerID int64, columns string, args []any) ([]*models.Album, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+columns+`
		 FROM albums a
		 LEFT JOIN users u ON u.id = a.user_id
		 WHERE a.user_id <> ?
		   AND a.visibility IN ('public', 'members')
		 ORDER BY a.created_at DESC, a.id DESC
		LIMIT 100`, append(args, viewerID)...)
	if err != nil {
		return nil, fmt.Errorf("albums visible to: %w", err)
	}
	defer closer.Discard(rows)

	var albums []*models.Album
	for rows.Next() {
		a, err := scanAlbum(rows)
		if err != nil {
			return nil, fmt.Errorf("scan album: %w", err)
		}
		albums = append(albums, a)
	}
	return albums, rows.Err()
}

// AlbumCoverID returns the file pinned as an album's cover, or "" for none.
func (s *Store) AlbumCoverID(ctx context.Context, albumID int64) (string, error) {
	var cover sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT cover_file_id FROM albums WHERE id = ?`, albumID).Scan(&cover); err != nil {
		return "", mapErr(err)
	}
	return cover.String, nil
}

// SetAlbumCover pins a file in the album as its cover, or clears the pin for
// an empty id. A file outside the album, or one without a thumbnail, is
// ErrNotFound: the check and the update are one statement, so the file cannot
// leave the album in between.
func (s *Store) SetAlbumCover(ctx context.Context, albumID int64, fileID string) error {
	if fileID == "" {
		_, err := s.db.ExecContext(ctx, `UPDATE albums SET cover_file_id = NULL WHERE id = ?`, albumID)
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE albums SET cover_file_id = ?
		WHERE id = ? AND EXISTS (SELECT 1 FROM album_files af JOIN files f ON f.id = af.file_id
			JOIN blobs b ON b.sha256 = f.sha256
			WHERE af.album_id = ? AND af.file_id = ? AND b.thumb_key <> '' AND f.trashed_at IS NULL)`,
		fileID, albumID, albumID, fileID)
	if err != nil {
		return fmt.Errorf("set album cover: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}
