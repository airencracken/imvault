// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"imvault/internal/closer"
	"imvault/internal/models"
	"imvault/internal/picturenet"
	"imvault/internal/pictures"
)

// photoSearchOn is true in SQL unless an administrator turned photo search
// off. Like PhotoSearchEnabled, it takes anything unreadable for off.
const photoSearchOn = `NOT EXISTS (SELECT 1 FROM settings WHERE key='` + models.SettingPhotoSearch + `' AND value<>'true')`

// PhotoSearchEnabled reports the switch for looking at photos. It is on unless
// an administrator turned it off.
func (s *Store) PhotoSearchEnabled(ctx context.Context) (bool, error) {
	var on bool
	if err := s.db.QueryRowContext(ctx, "SELECT "+photoSearchOn).Scan(&on); err != nil {
		return false, fmt.Errorf("read the photo search setting: %w", err)
	}
	return on, nil
}

// SetPhotoSearch stores the switch. Turning it off deletes everything learned
// from photos in the same step, so no state has one without the other.
func (s *Store) SetPhotoSearch(ctx context.Context, on bool) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			models.SettingPhotoSearch, strconv.FormatBool(on), nowUnix()); err != nil {
			return fmt.Errorf("save the photo search setting: %w", err)
		}
		if on {
			return nil
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM photo_sights"); err != nil {
			return fmt.Errorf("delete what was learned from photos: %w", err)
		}
		return nil
	})
}

// unseen selects photos nobody looked at yet, as blobs b. Its values are the
// time and pictures.Version. Clips and animations have no preview, and photos
// only in Trash are left alone.
const unseen = ` FROM blobs b WHERE b.refcount>0 AND b.preview_key<>''
 AND EXISTS (SELECT 1 FROM files f WHERE f.sha256=b.sha256 AND ` + expiryClause + `)
 AND NOT EXISTS (SELECT 1 FROM photo_sights p WHERE p.sha256=b.sha256 AND p.preview_key=b.preview_key AND p.version=?)`

// PhotosToLookAt lists such photos, the latest upload first.
func (s *Store) PhotosToLookAt(ctx context.Context, limit int) ([]PreviewToMeasure, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT b.sha256,b.preview_key"+unseen+" AND "+photoSearchOn+" ORDER BY b.rowid DESC LIMIT ?",
		nowUnix(), pictures.Version, limit)
	if err != nil {
		return nil, fmt.Errorf("list photos to look at: %w", err)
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

// PhotosUnseen reports whether some photos among the files q selects still
// wait to be looked at.
func (s *Store) PhotosUnseen(ctx context.Context, q FileQuery) (bool, error) {
	where, args := q.where()
	var waiting bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM files f JOIN blobs b ON b.sha256=f.sha256`+where+`
 AND b.preview_key<>'' AND NOT EXISTS (
   SELECT 1 FROM photo_sights p WHERE p.sha256=b.sha256 AND p.preview_key=b.preview_key AND p.version=?))`,
		append(args, pictures.Version)...).Scan(&waiting)
	return waiting, err
}

// PhotoSearchProgress counts the photos looked at and those still waiting.
func (s *Store) PhotoSearchProgress(ctx context.Context) (seen, waiting int, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM photo_sights WHERE version=?),(SELECT count(*)"+unseen+")",
		pictures.Version, nowUnix(), pictures.Version).Scan(&seen, &waiting)
	return seen, waiting, err
}

// SavePhotoSight records what was seen on a preview, or with an empty sight
// that it cannot be read. It writes nothing when photo search is off, or the
// photo is gone or has another preview by now.
func (s *Store) SavePhotoSight(ctx context.Context, p PreviewToMeasure, sight pictures.Sight) error {
	var meaning any
	if len(sight.Meaning) != 0 {
		meaning = sight.Meaning.Bytes()
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
		saved, err := tx.ExecContext(ctx, `INSERT INTO photo_sights(sha256,preview_key,version,meaning)
 SELECT sha256,preview_key,?,? FROM blobs WHERE sha256=? AND preview_key=? AND refcount>0 AND `+photoSearchOn+`
 ON CONFLICT(sha256) DO UPDATE SET preview_key=excluded.preview_key,version=excluded.version,meaning=excluded.meaning`,
			pictures.Version, meaning, p.SHA256, p.PreviewKey)
		if err != nil {
			return fmt.Errorf("save what was seen: %w", err)
		}
		if n, err := saved.RowsAffected(); err != nil || n == 0 {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM photo_faces WHERE sha256=?", p.SHA256); err != nil {
			return fmt.Errorf("replace where faces are: %w", err)
		}
		for i, f := range sight.Faces {
			if _, err := tx.ExecContext(ctx, "INSERT INTO photo_faces(sha256,place,x,y,width,height,sure) VALUES(?,?,?,?,?,?,?)",
				p.SHA256, i, f.X, f.Y, f.Width, f.Height, f.Sure); err != nil {
				return fmt.Errorf("save where faces are: %w", err)
			}
		}
		return nil
	})
}

// PhotoMeaning is what a photo shows, or ErrNotFound when it was not looked at
// or could not be read. The caller checks who may see the photo.
func (s *Store) PhotoMeaning(ctx context.Context, sha string) (picturenet.Meaning, error) {
	var stored []byte
	err := s.db.QueryRowContext(ctx, "SELECT meaning FROM photo_sights WHERE sha256=? AND version=? AND meaning IS NOT NULL",
		sha, pictures.Version).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load what a photo shows: %w", err)
	}
	if meaning, ok := picturenet.MeaningOf(stored); ok {
		return meaning, nil
	}
	return nil, ErrNotFound
}

// Found is the content a search in photos found, the best first.
type Found struct {
	Contents []string
	// Fitting is how many fit well. The others only came closest.
	Fitting int
}

type scored struct {
	sha   string
	score float64
	fits  bool
}

// best sorts photos, keeps at most this many and drops the rest.
func best(photos []scored, most int) []scored {
	slices.SortFunc(photos, func(a, b scored) int { return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.sha, b.sha)) })
	return photos[:min(len(photos), most)]
}

// PhotosLike finds the content wanted among the files q selects, the best
// first and at most this many. Who may see a file is decided by q alone, so it
// must say so. Files q leaves out change nothing about the result.
func (s *Store) PhotosLike(ctx context.Context, q FileQuery, want pictures.Wanted, most int) (Found, error) {
	where, args := q.where()
	faces := "0"
	if want.FaceHelp > 0 {
		faces = "(SELECT count(*) FROM photo_faces WHERE sha256=p.sha256)"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.sha256,p.meaning,`+faces+` FROM photo_sights p
 WHERE p.version=? AND p.meaning IS NOT NULL AND p.sha256 IN (SELECT f.sha256 FROM files f`+where+`)`,
		append([]any{pictures.Version}, args...)...)
	if err != nil {
		return Found{}, fmt.Errorf("compare photos: %w", err)
	}
	defer closer.Discard(rows)
	var fitting, closest []scored
	for rows.Next() {
		var sha string
		var stored sql.RawBytes
		var faces int
		if err := rows.Scan(&sha, &stored, &faces); err != nil {
			return Found{}, err
		}
		meaning, ok := picturenet.MeaningOf(stored)
		if !ok {
			continue
		}
		// Memory stays small however many match.
		if score := want.Score(meaning); want.Fits(score, faces) {
			if fitting = append(fitting, scored{sha, score, true}); len(fitting) >= 4*most {
				fitting = best(fitting, most)
			}
		} else if want.Close(score) {
			if closest = append(closest, scored{sha, score, false}); len(closest) >= 4*want.Few {
				closest = best(closest, want.Few)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return Found{}, fmt.Errorf("compare photos: %w", err)
	}
	found := Found{Contents: []string{}}
	for i, photo := range best(append(fitting, closest...), len(fitting)+len(closest)) {
		if len(found.Contents) == most {
			break
		}
		if photo.fits {
			found.Fitting++
		} else if i >= want.Few {
			continue
		}
		found.Contents = append(found.Contents, photo.sha)
	}
	return found, nil
}
