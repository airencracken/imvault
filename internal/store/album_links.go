// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/airencracken/comfylib/sharelink"

	"imvault/internal/closer"
	"imvault/internal/models"
)

// Album share links are comfylib share links kept in the album_links table.
// The token format, lifetimes, resolution and limits are comfylib's; this
// file is the storage and the album rules.
const (
	// AlbumLinkKind is the sharelink item kind of an album.
	AlbumLinkKind = "album"
	// AlbumLinkDownload is the include value that lets a link's guests
	// download the album as a zip. The only other ones a link can carry are
	// the join choices, sharelink.IncludeAsk and sharelink.IncludeInvite.
	AlbumLinkDownload = "download"
	// MaxAlbumLinkLabel is the longest note a link can keep, in characters.
	MaxAlbumLinkLabel = 80
	// MaxWorkingAlbumLinks caps the links an album can have working at once.
	MaxWorkingAlbumLinks = 10
	// MaxWorkingMemberLinks is the member cap sharelink asks for. Imvault
	// limits links per album only, so this is far beyond any real use.
	MaxWorkingMemberLinks = 1 << 30
	// maxAlbumLinkLifetime is the longest a link may work, checked again
	// here so a bad caller cannot store a link that never ends.
	maxAlbumLinkLifetime = sharelink.MaxLifetimeDays * 24 * time.Hour
)

// AlbumLinkScheme is the token prefix of album share links. Imvault 0.32.0
// minted the same "shr_<prefix>_<secret>" codes, so its links still resolve.
var AlbumLinkScheme = sharelink.MustScheme("shr")

// AlbumLinkItem names an album as a sharelink item.
func AlbumLinkItem(albumID int64) sharelink.Item {
	return sharelink.Item{Kind: AlbumLinkKind, ID: strconv.FormatInt(albumID, 10)}
}

// AlbumLinkAlbum returns the album a sharelink item names, or false for an
// item that is not an album.
func AlbumLinkAlbum(item sharelink.Item) (int64, bool) {
	if item.Kind != AlbumLinkKind || item.ID == "" || item.ID[0] == '0' || item.ID[0] == '+' {
		return 0, false
	}
	id, err := strconv.ParseInt(item.ID, 10, 64)
	return id, err == nil && id > 0
}

// AlbumLinkAllowsDownload reports whether a link lets its guests download
// the album.
func AlbumLinkAllowsDownload(link sharelink.Link) bool {
	return slices.Contains(link.Include, AlbumLinkDownload)
}

// AlbumLinkLimits are the caps for an album's links.
func AlbumLinkLimits(sharelink.Item) sharelink.Limits {
	return sharelink.Limits{PerItem: MaxWorkingAlbumLinks, PerMember: MaxWorkingMemberLinks}
}

// AlbumLinks returns the sharelink.Store kept in album_links.
func (s *Store) AlbumLinks() sharelink.Store { return albumLinkStore{s} }

type albumLinkStore struct{ s *Store }

const albumLinkColumns = `id, album_id, created_by, prefix, code_hash, label, created_at, expires_at, revoked_at, allow_download, ask_to_join, invite_places`

func scanAlbumLink(sc rowScanner) (sharelink.Link, error) {
	var (
		l                sharelink.Link
		albumID          int64
		created, expires int64
		revoked          sql.NullInt64
		download, ask    bool
		places           int
		prefix, digest   string
		label            string
	)
	if err := sc.Scan(&l.ID, &albumID, &l.Member, &prefix, &digest, &label, &created, &expires, &revoked, &download, &ask, &places); err != nil {
		return sharelink.Link{}, err
	}
	l.Item, l.Key, l.Note = AlbumLinkItem(albumID), sharelink.Key{Prefix: prefix, Digest: digest}, label
	l.Created, l.Expires = time.Unix(created, 0).UTC(), time.Unix(expires, 0).UTC()
	if revoked.Valid {
		l.Revoked = time.Unix(revoked.Int64, 0).UTC()
	}
	if download {
		l.Include = append(l.Include, AlbumLinkDownload)
	}
	if ask {
		l.Include = append(l.Include, sharelink.IncludeAsk)
	}
	if places > 0 {
		l.Include = append(l.Include, sharelink.IncludeInvite(places))
	}
	return l, nil
}

// albumLinkInclude reports whether a link carries only what an album link
// can: the download, once, and at most one join choice.
func albumLinkInclude(link sharelink.Link) bool {
	download, joins := 0, 0
	for _, part := range link.Include {
		switch {
		case part == AlbumLinkDownload:
			download++
		case part == sharelink.IncludeAsk, sharelink.IsJoinInclude(part) && link.Places() > 0:
			joins++
		default:
			return false
		}
	}
	return download <= 1 && joins <= 1
}

// Create counts the album's and the member's working links and inserts in
// one transaction, so concurrent creates cannot pass a cap together.
func (a albumLinkStore) Create(ctx context.Context, link sharelink.Link, limits sharelink.Limits) (sharelink.Link, error) {
	albumID, ok := AlbumLinkAlbum(link.Item)
	if !ok {
		return sharelink.Link{}, sharelink.ErrItem
	}
	if !albumLinkInclude(link) {
		return sharelink.Link{}, sharelink.ErrInclude
	}
	created, expires := link.Created.Unix(), link.Expires.Unix()
	if expires <= created || expires > created+int64(maxAlbumLinkLifetime/time.Second) {
		return sharelink.Link{}, fmt.Errorf("share link lifetime out of range")
	}
	err := a.s.withTx(ctx, func(tx *sql.Tx) error {
		var album, member int
		if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM album_links WHERE album_id = ?1 AND revoked_at IS NULL AND expires_at > ?3),
			(SELECT COUNT(*) FROM album_links WHERE created_by = ?2 AND revoked_at IS NULL AND expires_at > ?3)`,
			albumID, link.Member, created).Scan(&album, &member); err != nil {
			return fmt.Errorf("count share links: %w", err)
		}
		switch {
		case album >= limits.PerItem:
			return sharelink.ErrItemLimit
		case member >= limits.PerMember:
			return sharelink.ErrMemberLimit
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO album_links
			(album_id, created_by, prefix, code_hash, label, created_at, expires_at, allow_download, ask_to_join, invite_places) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			albumID, link.Member, link.Prefix, link.Digest, link.Note, created, expires, AlbumLinkAllowsDownload(link), link.Asks(), link.Places())
		if err != nil {
			return fmt.Errorf("insert share link: %w", err)
		}
		if link.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		return inviteByLink(ctx, tx, link, albumID)
	})
	if err != nil {
		return sharelink.Link{}, err
	}
	return link, nil
}

// Lookup finds a link by its unique clear prefix. sharelink compares the
// stored digest with the presented one in constant time.
func (a albumLinkStore) Lookup(ctx context.Context, key sharelink.Key) (sharelink.Link, error) {
	link, err := scanAlbumLink(a.s.db.QueryRowContext(ctx, `SELECT `+albumLinkColumns+` FROM album_links WHERE prefix = ?`, key.Prefix))
	if errors.Is(err, sql.ErrNoRows) {
		return sharelink.Link{}, sharelink.ErrNotFound
	}
	if err != nil {
		return sharelink.Link{}, fmt.Errorf("look up share link: %w", err)
	}
	return link, nil
}

// AlbumLinkByPrefix returns the link whose token has this public prefix, in
// any state, or ErrNotFound.
func (s *Store) AlbumLinkByPrefix(ctx context.Context, prefix string) (sharelink.Link, error) {
	link, err := scanAlbumLink(s.db.QueryRowContext(ctx, `SELECT `+albumLinkColumns+` FROM album_links WHERE prefix = ?`, prefix))
	if errors.Is(err, sql.ErrNoRows) {
		return sharelink.Link{}, ErrNotFound
	}
	if err != nil {
		return sharelink.Link{}, fmt.Errorf("share link by prefix: %w", err)
	}
	return link, nil
}

// List returns the links a filter selects, newest first.
func (a albumLinkStore) List(ctx context.Context, filter sharelink.Filter) ([]sharelink.Link, error) {
	var (
		where []string
		args  []any
	)
	if filter.Member > 0 {
		where, args = append(where, "created_by = ?"), append(args, filter.Member)
	}
	if filter.Item.Kind != "" {
		albumID, ok := AlbumLinkAlbum(filter.Item)
		if !ok {
			return nil, nil
		}
		where, args = append(where, "album_id = ?"), append(args, albumID)
	}
	if !filter.WorkingAt.IsZero() {
		where, args = append(where, "revoked_at IS NULL AND expires_at > ?"), append(args, filter.WorkingAt.Unix())
	}
	query := `SELECT ` + albumLinkColumns + ` FROM album_links`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY created_at DESC, id DESC`
	if filter.Limit > 0 {
		query, args = query+` LIMIT ?`, append(args, filter.Limit)
	}
	rows, err := a.s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list share links: %w", err)
	}
	defer closer.Discard(rows)
	var links []sharelink.Link
	for rows.Next() {
		link, err := scanAlbumLink(rows)
		if err != nil {
			return nil, fmt.Errorf("scan share link: %w", err)
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

func revoked(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, fmt.Errorf("revoke share link: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Revoke stops a link working, only if member made it. Revoking twice keeps
// the first time.
func (a albumLinkStore) Revoke(ctx context.Context, id, member int64, at time.Time) (bool, error) {
	return revoked(a.s.db.ExecContext(ctx, `UPDATE album_links SET revoked_at = COALESCE(revoked_at, ?)
		WHERE id = ? AND created_by = ?`, at.Unix(), id, member))
}

// RevokeAny stops any member's link working.
func (a albumLinkStore) RevokeAny(ctx context.Context, id int64, at time.Time) (bool, error) {
	return revoked(a.s.db.ExecContext(ctx, `UPDATE album_links SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, at.Unix(), id))
}

// RevokeMember stops every working link a member made.
func (a albumLinkStore) RevokeMember(ctx context.Context, member int64, at time.Time) (int, error) {
	n, err := revokeMemberAlbumLinks(ctx, a.s.db, member, at.Unix())
	return int(n), err
}

// revokeMemberAlbumLinks revokes a member's working links, in whatever
// transaction the caller is in.
func revokeMemberAlbumLinks(ctx context.Context, db execer, member, at int64) (int64, error) {
	res, err := db.ExecContext(ctx, `UPDATE album_links SET revoked_at = ?
		WHERE created_by = ? AND revoked_at IS NULL AND expires_at > ?`, at, member, at)
	if err != nil {
		return 0, fmt.Errorf("revoke member's share links: %w", err)
	}
	return res.RowsAffected()
}

// AlbumLinkAvailable reports whether a working link may still show its
// album: the album exists, its creator's account is not disabled, and the
// creator still administers the album, as its owner or an administrator.
func (s *Store) AlbumLinkAvailable(ctx context.Context, link sharelink.Link) (bool, error) {
	albumID, ok := AlbumLinkAlbum(link.Item)
	if !ok {
		return false, nil
	}
	var available bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM albums a JOIN users u ON u.id = ?
		WHERE a.id = ? AND u.disabled = 0 AND (a.user_id = u.id OR u.role = ?))`,
		link.Member, albumID, string(models.RoleAdmin)).Scan(&available)
	if err != nil {
		return false, fmt.Errorf("check share link album: %w", err)
	}
	return available, nil
}

// AlbumLinkContext is what the management pages show beside each link.
type AlbumLinkContext struct {
	// Creators maps account ids to usernames. A removed account is absent.
	Creators map[int64]string
	// Albums maps album ids to the albums still there.
	Albums map[int64]*models.Album
}

// AlbumLinkContextFor reads the creators and albums of links.
func (s *Store) AlbumLinkContextFor(ctx context.Context, links []sharelink.Link) (AlbumLinkContext, error) {
	out := AlbumLinkContext{Creators: map[int64]string{}, Albums: map[int64]*models.Album{}}
	for _, link := range links {
		if _, seen := out.Creators[link.Member]; !seen {
			var name string
			err := s.db.QueryRowContext(ctx, `SELECT username FROM users WHERE id = ?`, link.Member).Scan(&name)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return out, fmt.Errorf("share link creator: %w", err)
			}
			if err == nil {
				out.Creators[link.Member] = name
			}
		}
		albumID, ok := AlbumLinkAlbum(link.Item)
		if _, seen := out.Albums[albumID]; !ok || seen {
			continue
		}
		album, err := s.AlbumByIDUncounted(ctx, albumID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return out, err
		}
		out.Albums[albumID] = album
	}
	return out, nil
}

// SharedAlbumFile returns a file a working link may show: one in the link's
// album that is not trashed or expired, and that either belongs to the link's
// creator or is public anyway.
func (s *Store) SharedAlbumFile(ctx context.Context, albumID, creatorID int64, fileID string) (*models.File, error) {
	var member int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM album_files af JOIN files f ON f.id = af.file_id
		WHERE af.album_id = ? AND af.file_id = ? AND `+expiryClause+` AND (f.user_id = ? OR f.visibility = 'public')`,
		albumID, fileID, nowUnix(), creatorID).Scan(&member)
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
func (s *Store) SharedAlbumTiles(ctx context.Context, albumID, creatorID int64) ([]*models.File, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.id, b.thumb_key, f.rotation
		FROM album_files af JOIN albums a ON a.id = af.album_id
		JOIN files f ON f.id = af.file_id JOIN blobs b ON b.sha256 = f.sha256
		WHERE af.album_id = ? AND b.thumb_key <> '' AND `+expiryClause+` AND (f.user_id = ? OR f.visibility = 'public')
		ORDER BY f.id IS a.cover_file_id DESC, af.added_at DESC, f.created_at DESC, f.id DESC LIMIT 4`,
		albumID, nowUnix(), creatorID)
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
