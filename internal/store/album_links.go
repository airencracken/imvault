// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"imvault/internal/closer"
	"imvault/internal/models"
	"imvault/internal/sharelinks"
)

// ErrTooManyLinks is returned when an album already has as many working share
// links as it may.
var ErrTooManyLinks = errors.New("album has too many working share links")

// albumLinkHistory caps how many links, working or not, an album page lists.
const albumLinkHistory = 50

const albumLinkColumns = `l.id, l.album_id, l.created_by, l.prefix, l.label, l.created_at, l.expires_at, l.revoked_at, l.allow_download`

func scanAlbumLink(sc rowScanner, extra ...any) (*models.AlbumLink, error) {
	var (
		l       models.AlbumLink
		created int64
		expires int64
		revoked sql.NullInt64
	)
	dest := append([]any{&l.ID, &l.AlbumID, &l.CreatedBy, &l.Prefix, &l.Label, &created, &expires, &revoked, &l.AllowDownload}, extra...)
	if err := sc.Scan(dest...); err != nil {
		return nil, err
	}
	l.CreatedAt, l.ExpiresAt = toTime(created), toTime(expires)
	if revoked.Valid {
		at := toTime(revoked.Int64)
		l.RevokedAt = &at
	}
	return &l, nil
}

// CreateAlbumLink stores a new share link. The count of working links and the
// insert share a transaction, so two owners clicking at once cannot pass the
// cap together. allowDownload lets the link's guests download the album.
func (s *Store) CreateAlbumLink(ctx context.Context, albumID, createdBy int64, label, prefix, hash string, expiresAt time.Time, allowDownload bool) (*models.AlbumLink, error) {
	created := nowUnix()
	expires := ts(expiresAt)
	if expires <= created || expires > created+int64(sharelinks.MaxLifetime/time.Second) {
		return nil, fmt.Errorf("share link lifetime out of range")
	}
	var link *models.AlbumLink
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM album_links
			WHERE album_id = ? AND revoked_at IS NULL AND expires_at > ?`, albumID, created).Scan(&active); err != nil {
			return fmt.Errorf("count share links: %w", err)
		}
		if active >= sharelinks.MaxActivePerAlbum {
			return ErrTooManyLinks
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO album_links
			(album_id, created_by, prefix, code_hash, label, created_at, expires_at, allow_download) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			albumID, createdBy, prefix, hash, label, created, expires, allowDownload)
		if err != nil {
			return fmt.Errorf("insert share link: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		link = &models.AlbumLink{ID: id, AlbumID: albumID, CreatedBy: createdBy, Prefix: prefix, Label: label,
			CreatedAt: toTime(created), ExpiresAt: toTime(expires), AllowDownload: allowDownload}
		return nil
	})
	return link, err
}

// AlbumLinks lists an album's share links, newest first, working or not.
func (s *Store) AlbumLinks(ctx context.Context, albumID int64) ([]*models.AlbumLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+albumLinkColumns+`, COALESCE(u.username, '')
		FROM album_links l LEFT JOIN users u ON u.id = l.created_by
		WHERE l.album_id = ? ORDER BY l.created_at DESC, l.id DESC LIMIT ?`, albumID, albumLinkHistory)
	if err != nil {
		return nil, fmt.Errorf("list share links: %w", err)
	}
	defer closer.Discard(rows)
	var links []*models.AlbumLink
	for rows.Next() {
		var creator string
		link, err := scanAlbumLink(rows, &creator)
		if err != nil {
			return nil, fmt.Errorf("scan share link: %w", err)
		}
		link.Creator = creator
		links = append(links, link)
	}
	return links, rows.Err()
}

// RevokeAlbumLink stops a link working. It only touches a link of the named
// album, so a guessed id from another album is not found. Revoking twice keeps
// the first time.
func (s *Store) RevokeAlbumLink(ctx context.Context, albumID, linkID int64, at time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE album_links SET revoked_at = COALESCE(revoked_at, ?)
		WHERE id = ? AND album_id = ?`, ts(at), linkID, albumID)
	if err != nil {
		return fmt.Errorf("revoke share link: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ResolveAlbumLink finds the working link a presented code names. Anything
// wrong with it, from a malformed code to a revoked link, a lapsed deadline, a
// disabled creator or a creator who may no longer administer the album, reads
// as ErrNotFound: a visitor learns nothing about why.
func (s *Store) ResolveAlbumLink(ctx context.Context, code string, now time.Time) (*models.AlbumLink, error) {
	prefix, ok := sharelinks.Split(code)
	if !ok {
		return nil, ErrNotFound
	}
	var hash string
	link, err := scanAlbumLink(s.db.QueryRowContext(ctx, `SELECT `+albumLinkColumns+`, l.code_hash
		FROM album_links l
		JOIN albums a ON a.id = l.album_id
		JOIN users u ON u.id = l.created_by
		WHERE l.prefix = ? AND u.disabled = 0 AND (a.user_id = l.created_by OR u.role = ?)`,
		prefix, string(models.RoleAdmin)), &hash)
	if err != nil {
		return nil, mapErr(err)
	}
	if !sharelinks.Verify(code, hash) || !link.Active(now) {
		return nil, ErrNotFound
	}
	return link, nil
}

// SharedAlbumFile returns a file a working link may show: one in the link's
// album that is not trashed or expired, and that either belongs to the link's
// creator or is public anyway.
func (s *Store) SharedAlbumFile(ctx context.Context, link *models.AlbumLink, fileID string) (*models.File, error) {
	var member int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM album_files af JOIN files f ON f.id = af.file_id
		WHERE af.album_id = ? AND af.file_id = ? AND `+expiryClause+` AND (f.user_id = ? OR f.visibility = 'public')`,
		link.AlbumID, fileID, nowUnix(), link.CreatedBy).Scan(&member)
	if err != nil {
		return nil, fmt.Errorf("check shared file: %w", err)
	}
	if member == 0 {
		return nil, ErrNotFound
	}
	return s.FileByID(ctx, fileID)
}

// SharedAlbumTiles returns up to four files a working link may show that have
// thumbnails, for the link's cover: the pinned cover first when the link may
// show it, then the most recently added.
func (s *Store) SharedAlbumTiles(ctx context.Context, link *models.AlbumLink) ([]*models.File, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.id, b.thumb_key, f.rotation
		FROM album_files af JOIN albums a ON a.id = af.album_id
		JOIN files f ON f.id = af.file_id JOIN blobs b ON b.sha256 = f.sha256
		WHERE af.album_id = ? AND b.thumb_key <> '' AND `+expiryClause+` AND (f.user_id = ? OR f.visibility = 'public')
		ORDER BY f.id IS a.cover_file_id DESC, af.added_at DESC, f.created_at DESC, f.id DESC LIMIT 4`,
		link.AlbumID, nowUnix(), link.CreatedBy)
	if err != nil {
		return nil, fmt.Errorf("read shared album tiles: %w", err)
	}
	defer closer.Discard(rows)
	var files []*models.File
	for rows.Next() {
		var f models.File
		if err := rows.Scan(&f.ID, &f.ThumbKey, &f.Rotation); err != nil {
			return nil, err
		}
		files = append(files, &f)
	}
	return files, rows.Err()
}
