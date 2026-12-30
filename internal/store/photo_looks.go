// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"imvault/internal/closer"
	"imvault/internal/models"
	"imvault/internal/photolook"
)

// MaxLookalikes is the most photos shown together. Further copies form their
// own sets, or show up once some are gone.
const MaxLookalikes = 12

// PreviewToMeasure is a photo whose look is missing or out of date.
type PreviewToMeasure struct{ SHA256, PreviewKey string }

// PreviewsToMeasure lists such photos in order of their content, after sha.
// Clips and animations have no preview and are left out.
func (s *Store) PreviewsToMeasure(ctx context.Context, sha string, limit int) ([]PreviewToMeasure, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT b.sha256,b.preview_key FROM blobs b
 WHERE b.sha256>? AND b.refcount>0 AND b.preview_key<>'' AND NOT EXISTS (
   SELECT 1 FROM photo_looks l WHERE l.sha256=b.sha256 AND l.preview_key=b.preview_key AND l.version=?)
 ORDER BY b.sha256 LIMIT ?`, sha, photolook.Version, limit)
	if err != nil {
		return nil, fmt.Errorf("list previews to measure: %w", err)
	}
	defer closer.Discard(rows)
	var out []PreviewToMeasure
	for rows.Next() {
		var p PreviewToMeasure
		if err := rows.Scan(&p.SHA256, &p.PreviewKey); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SavePhotoLook records what was measured on a preview. It writes nothing when
// the photo is gone or has another preview by now.
func (s *Store) SavePhotoLook(ctx context.Context, p PreviewToMeasure, look photolook.Look) error {
	var hash, grid, sharp any
	if look.Comparable {
		hash, grid = int64(look.Hash), look.Grid
	}
	if look.Judged {
		sharp = look.Sharp
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO photo_looks(sha256,preview_key,version,hash,grid,sharp)
 SELECT sha256,preview_key,?,?,?,? FROM blobs WHERE sha256=? AND preview_key=?
 ON CONFLICT(sha256) DO UPDATE SET preview_key=excluded.preview_key,version=excluded.version,
 hash=excluded.hash,grid=excluded.grid,sharp=excluded.sharp`, photolook.Version, hash, grid, sharp, p.SHA256, p.PreviewKey)
	if err != nil {
		return fmt.Errorf("save photo look: %w", err)
	}
	return nil
}

// PhotosUnmeasured reports whether some of a member's photos still wait.
func (s *Store) PhotosUnmeasured(ctx context.Context, owner int64) (bool, error) {
	var waiting bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM files f JOIN blobs b ON b.sha256=f.sha256
 WHERE f.user_id=? AND `+expiryClause+` AND b.preview_key<>'' AND NOT EXISTS (
   SELECT 1 FROM photo_looks l WHERE l.sha256=f.sha256 AND l.version=?))`, owner, nowUnix(), photolook.Version).Scan(&waiting)
	return waiting, err
}

// Lookalike is one photo in a set of photos that look like copies.
type Lookalike struct {
	*models.File
	Look photolook.Look
	// Largest, LargestFile and Sharpest are set where one photo clearly
	// stands out from the rest of its set.
	Largest, LargestFile, Sharpest bool

	stack int64
}

func (l *Lookalike) shape() float64 {
	if l.Width < 1 || l.Height < 1 {
		return 0
	}
	return float64(l.Width) / float64(l.Height)
}

func (l *Lookalike) pixels() int { return l.Width * l.Height }

// Lookalikes groups a member's photos that look like copies of one picture,
// newest first. Identical uploads count once; the photos of one stack, and
// photos the member said are different, are never put together.
func (s *Store) Lookalikes(ctx context.Context, owner int64) ([][]*Lookalike, error) {
	contents, hashes, err := s.ownerHashes(ctx, owner)
	if err != nil {
		return nil, err
	}
	nearby := photolook.Nearby(hashes)
	var wanted []string
	for i, near := range nearby {
		if len(near) != 0 {
			wanted = append(wanted, contents[i])
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	photos, err := s.lookalikePhotos(ctx, owner, wanted)
	if err != nil {
		return nil, err
	}
	different, err := s.photosDifferent(ctx, owner)
	if err != nil {
		return nil, err
	}
	return lookalikeSets(contents, nearby, photos, different), nil
}

func (s *Store) ownerHashes(ctx context.Context, owner int64) (contents []string, hashes []uint64, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT f.sha256,l.hash FROM files f
 JOIN photo_looks l ON l.sha256=f.sha256 AND l.version=? AND l.hash IS NOT NULL
 WHERE f.user_id=? AND `+expiryClause+` ORDER BY f.sha256`, photolook.Version, owner, nowUnix())
	if err != nil {
		return nil, nil, fmt.Errorf("list photo hashes: %w", err)
	}
	defer closer.Discard(rows)
	for rows.Next() {
		var sha string
		var hash int64
		if err := rows.Scan(&sha, &hash); err != nil {
			return nil, nil, err
		}
		contents, hashes = append(contents, sha), append(hashes, uint64(hash))
	}
	return contents, hashes, rows.Err()
}

// withExtra scans a file followed by further columns.
type withExtra struct {
	rowScanner
	extra []any
}

func (w withExtra) Scan(dest ...any) error { return w.rowScanner.Scan(append(dest, w.extra...)...) }

// lookalikePhotos loads the first upload of each content.
func (s *Store) lookalikePhotos(ctx context.Context, owner int64, contents []string) (map[string]*Lookalike, error) {
	list, err := json.Marshal(contents)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+fileColumns+`,l.hash,l.grid,l.sharp,coalesce(it.stack_id,0) `+fileFrom+`
 JOIN photo_looks l ON l.sha256=f.sha256 AND l.version=? AND l.hash IS NOT NULL
 LEFT JOIN photo_stack_items it ON it.file_id=f.id
 WHERE f.user_id=? AND `+expiryClause+` AND f.sha256 IN (SELECT value FROM json_each(?))
 ORDER BY f.created_at,f.id`, photolook.Version, owner, nowUnix(), string(list))
	if err != nil {
		return nil, fmt.Errorf("load lookalikes: %w", err)
	}
	defer closer.Discard(rows)
	out := map[string]*Lookalike{}
	for rows.Next() {
		var photo Lookalike
		var hash int64
		var sharp sql.NullFloat64
		photo.File, err = scanFile(withExtra{rows, []any{&hash, &photo.Look.Grid, &sharp, &photo.stack}})
		if err != nil {
			return nil, err
		}
		photo.Look.Comparable, photo.Look.Hash = true, uint64(hash)
		photo.Look.Judged, photo.Look.Sharp = sharp.Valid, sharp.Float64
		if out[photo.SHA256] == nil {
			out[photo.SHA256] = &photo
		}
	}
	return out, rows.Err()
}

type contentPair struct{ first, second string }

func newContentPair(a, b string) contentPair { return contentPair{min(a, b), max(a, b)} }

func (s *Store) photosDifferent(ctx context.Context, owner int64) (map[contentPair]bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT first,second FROM photos_different WHERE user_id=?", owner)
	if err != nil {
		return nil, err
	}
	defer closer.Discard(rows)
	out := map[contentPair]bool{}
	for rows.Next() {
		var p contentPair
		if err := rows.Scan(&p.first, &p.second); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, rows.Err()
}

// lookalikeSets starts from the largest photo and gathers what looks like it,
// so every photo in a set was compared with the one it starts from.
func lookalikeSets(contents []string, nearby [][]int32, photos map[string]*Lookalike, different map[contentPair]bool) [][]*Lookalike {
	var order []int32
	for i := range contents {
		if photos[contents[i]] != nil {
			order = append(order, int32(i))
		}
	}
	larger := func(a, b int32) int {
		x, y := photos[contents[a]], photos[contents[b]]
		return cmp.Or(cmp.Compare(y.pixels(), x.pixels()), cmp.Compare(y.Size, x.Size), cmp.Compare(x.ID, y.ID))
	}
	slices.SortFunc(order, larger)
	taken := make([]bool, len(contents))
	var sets [][]*Lookalike
	for _, i := range order {
		if taken[i] {
			continue
		}
		set := []*Lookalike{photos[contents[i]]}
		near := slices.Clone(nearby[i])
		near = slices.DeleteFunc(near, func(j int32) bool { return taken[j] || photos[contents[j]] == nil })
		slices.SortFunc(near, larger)
		for _, j := range near {
			if photo := photos[contents[j]]; len(set) < MaxLookalikes && belongs(set, photo, different) {
				set = append(set, photo)
				taken[j] = true
			}
		}
		taken[i] = true
		if len(set) > 1 {
			mark(set)
			sets = append(sets, set)
		}
	}
	slices.SortStableFunc(sets, func(a, b []*Lookalike) int { return newest(b).Compare(newest(a)) })
	return sets
}

func belongs(set []*Lookalike, photo *Lookalike, different map[contentPair]bool) bool {
	if !photolook.Same(set[0].Look, photo.Look, set[0].shape(), photo.shape()) {
		return false
	}
	for _, other := range set {
		if different[newContentPair(other.SHA256, photo.SHA256)] || photo.stack != 0 && photo.stack == other.stack {
			return false
		}
	}
	return true
}

// mark says what stands out, when it clearly does. set is largest first.
func mark(set []*Lookalike) {
	if float64(set[0].pixels()) > 1.05*float64(set[1].pixels()) {
		set[0].Largest = true
	} else {
		bySize := slices.Clone(set)
		slices.SortStableFunc(bySize, func(a, b *Lookalike) int { return cmp.Compare(b.Size, a.Size) })
		bySize[0].LargestFile = float64(bySize[0].Size) > 1.1*float64(bySize[1].Size)
	}
	// Smaller copies are left out: they always measure sharper.
	var bySharp []*Lookalike
	for _, photo := range set {
		if photo.Look.Judged && sameScale(photo, set[0]) {
			bySharp = append(bySharp, photo)
		}
	}
	slices.SortStableFunc(bySharp, func(a, b *Lookalike) int { return cmp.Compare(b.Look.Sharp, a.Look.Sharp) })
	if len(bySharp) > 1 {
		bySharp[0].Sharpest = bySharp[0].Look.Sharp >= bySharp[1].Look.Sharp+0.05
	}
}

// sameScale reports whether two photos were measured at about the same size.
// Making a photo smaller makes it look sharper, so others cannot be ranked.
func sameScale(a, b *Lookalike) bool {
	x := float64(min(photolook.MaxSide, max(a.Width, a.Height)))
	y := float64(min(photolook.MaxSide, max(b.Width, b.Height)))
	return max(x, y) <= 1.05*min(x, y)
}

func newest(set []*Lookalike) time.Time {
	at := set[0].CreatedAt
	for _, photo := range set[1:] {
		if photo.CreatedAt.After(at) {
			at = photo.CreatedAt
		}
	}
	return at
}

// blurry selects a member's blurry photos, starting from the few such photos
// on the server. Its values are photolook.Version, photolook.BlurryBelow, the
// member, the time and the member again.
const blurry = ` FROM photo_looks l CROSS JOIN files f ON f.sha256=l.sha256
 LEFT JOIN users u ON u.id=f.user_id LEFT JOIN blobs b ON b.sha256=f.sha256
 WHERE l.version=? AND l.sharp<? AND f.user_id=? AND ` + expiryClause + `
 AND NOT EXISTS (SELECT 1 FROM photos_fine ok WHERE ok.user_id=? AND ok.sha256=f.sha256)`

func (s *Store) CountBlurry(ctx context.Context, owner int64) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, "SELECT count(*)"+blurry, photolook.Version, photolook.BlurryBelow, owner, nowUnix(), owner).Scan(&count)
	return count, err
}

// Blurry lists a member's blurry photos, newest first.
func (s *Store) Blurry(ctx context.Context, owner int64, limit, offset int) ([]*models.File, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+fileColumns+blurry+" ORDER BY f.created_at DESC,f.id DESC LIMIT ? OFFSET ?",
		photolook.Version, photolook.BlurryBelow, owner, nowUnix(), owner, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list blurry photos: %w", err)
	}
	defer closer.Discard(rows)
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

// ownContent is the content of a photo the member has, outside Trash.
func ownContent(ctx context.Context, tx *sql.Tx, owner int64, id string) (string, error) {
	var sha string
	err := tx.QueryRowContext(ctx, "SELECT f.sha256 FROM files f WHERE f.id=? AND f.user_id=? AND f.kind='image' AND f.sha256<>'' AND "+expiryClause,
		id, owner, nowUnix()).Scan(&sha)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return sha, err
}

// MarkDifferent remembers that a photo is not a copy of any of the others. It
// keeps every answer or none.
func (s *Store) MarkDifferent(ctx context.Context, owner int64, id string, others []string) error {
	if len(others) < 1 || len(others) >= MaxLookalikes {
		return ErrConflict
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		sha, err := ownContent(ctx, tx, owner, id)
		if err != nil {
			return err
		}
		for _, other := range others {
			content, err := ownContent(ctx, tx, owner, other)
			if err != nil {
				return err
			}
			if content == sha {
				return ErrConflict
			}
			p := newContentPair(sha, content)
			if _, err := tx.ExecContext(ctx, "INSERT INTO photos_different(user_id,first,second) VALUES(?,?,?) ON CONFLICT DO NOTHING", owner, p.first, p.second); err != nil {
				return fmt.Errorf("mark photos different: %w", err)
			}
		}
		return nil
	})
}

// MarkFine remembers not to list a photo as blurry.
func (s *Store) MarkFine(ctx context.Context, owner int64, id string) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		sha, err := ownContent(ctx, tx, owner, id)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO photos_fine(user_id,sha256) VALUES(?,?) ON CONFLICT DO NOTHING", owner, sha)
		return err
	})
}

// PhotoAnswers reports whether a member marked any photos different or fine.
func (s *Store) PhotoAnswers(ctx context.Context, owner int64) (different, fine bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM photos_different WHERE user_id=?),
 EXISTS (SELECT 1 FROM photos_fine WHERE user_id=?)`, owner, owner).Scan(&different, &fine)
	return different, fine, err
}

// ForgetDifferent and ForgetFine take back every such answer of a member.
func (s *Store) ForgetDifferent(ctx context.Context, owner int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM photos_different WHERE user_id=?", owner)
	return err
}

func (s *Store) ForgetFine(ctx context.Context, owner int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM photos_fine WHERE user_id=?", owner)
	return err
}
