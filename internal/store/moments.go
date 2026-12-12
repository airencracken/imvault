// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"imvault/internal/models"
)

type MomentPhoto struct {
	ID, Name, Thumb string
	Favorite, Pick  bool
	When            time.Time
	hash            string
	stack, area     int64
	cover           bool
}

type Moment struct {
	Title, Span string
	Photos      []MomentPhoto
	Highlights  []MomentPhoto
}

type MomentOptions struct {
	Mode, Year string
	Page       int
	Unfiled    bool
	Zone       *time.Location
}

const momentsPerPage = 8

func startsMoment(newer, older time.Time, mode string) bool {
	switch mode {
	case "day":
		return newer.Year() != older.Year() || newer.YearDay() != older.YearDay()
	case "trip":
		return newer.Sub(older) > 36*time.Hour
	case "uploads":
		return newer.Sub(older) > 30*time.Minute
	default:
		return newer.Sub(older) > 3*time.Hour
	}
}

func momentPriority(p MomentPhoto) int {
	if p.Favorite {
		return 2
	}
	if p.cover {
		return 1
	}
	return 0
}

// Prefer favorites, then stack covers, then the larger image. Keep the
// original chronological order for ties.
func compareMomentPhotos(a, b MomentPhoto) int {
	return cmp.Or(cmp.Compare(momentPriority(b), momentPriority(a)), cmp.Compare(b.area, a.area))
}

func distinctMomentPhotos(photos []MomentPhoto) []int {
	best := make([]int, len(photos))
	for i := range best {
		best[i] = i
	}
	slices.SortStableFunc(best, func(i, j int) int {
		return compareMomentPhotos(photos[i], photos[j])
	})
	hashes := map[string]bool{}
	stacks := map[int64]bool{}
	var candidates []int
	for _, idx := range best {
		p := photos[idx]
		if hashes[p.hash] || p.stack != 0 && stacks[p.stack] {
			continue
		}
		hashes[p.hash] = true
		stacks[p.stack] = true
		candidates = append(candidates, idx)
	}
	slices.Sort(candidates)
	return candidates
}

// Spread the remaining picks through the sequence to avoid filling the
// album with the first burst. Keep every candidate available for review.
func curateMoment(photos []MomentPhoto) Moment {
	slices.Reverse(photos)
	candidates := distinctMomentPhotos(photos)
	// Include every distinct favorite, even if this means more than eight.
	slots := min(8, len(candidates))
	for i := 0; i < slots; i++ {
		group := candidates[i*len(candidates)/slots : (i+1)*len(candidates)/slots]
		pick := group[0]
		for _, idx := range group {
			a, b := photos[idx], photos[pick]
			if a.Favorite {
				photos[idx].Pick = true
			}
			if compareMomentPhotos(a, b) < 0 {
				pick = idx
			}
		}
		photos[pick].Pick = true
	}
	start, end := photos[0].When, photos[len(photos)-1].When
	m := Moment{Photos: photos, Title: start.Format("Monday, 2 Jan 2006"), Span: start.Format("15:04") + " – " + end.Format("15:04")}
	if startsMoment(end, start, "day") {
		m.Title = start.Format("2 Jan 2006") + " – " + end.Format("2 Jan 2006")
		m.Span = start.Format("Mon 15:04") + " – " + end.Format("Mon 15:04")
	}
	for _, p := range photos {
		if p.Pick {
			m.Highlights = append(m.Highlights, p)
		}
	}
	return m
}

// Stream only the owner's live thumbnails, without decoding metadata or
// opening original files. Camera times and upload times never mix.
func (s *Store) Moments(ctx context.Context, owner int64, o MomentOptions) ([]Moment, bool, error) {
	order, filter, args := momentQuery(owner, o)
	rows, err := s.db.QueryContext(ctx, `SELECT f.id,f.original_name,f.sha256,b.thumb_key,f.rotation,f.width*f.height,b.taken_at,f.created_at,
 EXISTS(SELECT 1 FROM favorites fav WHERE fav.user_id=f.user_id AND fav.file_id=f.id),coalesce(ps.id,0),coalesce(ps.cover_id=f.id,0)
 FROM files f JOIN blobs b ON b.sha256=f.sha256
 LEFT JOIN photo_stack_items si ON si.file_id=f.id LEFT JOIN photo_stacks ps ON ps.id=si.stack_id AND ps.user_id=f.user_id
 WHERE f.user_id=? AND `+expiryClause+` AND b.thumb_key<>''`+filter+" ORDER BY "+order, args...)
	if err != nil {
		return nil, false, fmt.Errorf("moments: %w", err)
	}
	defer rows.Close()
	var result []Moment
	var batch []MomentPhoto
	skip := (o.Page - 1) * momentsPerPage
	finish := func(batch []MomentPhoto) bool {
		if len(batch) < 2 {
			return false
		}
		if skip > 0 {
			skip--
			return false
		}
		if len(result) == momentsPerPage {
			return true
		}
		result = append(result, curateMoment(batch))
		return false
	}
	for rows.Next() {
		var p MomentPhoto
		var f models.File
		var raw string
		var created int64
		if err := rows.Scan(&p.ID, &p.Name, &p.hash, &f.ThumbKey, &f.Rotation, &p.area, &raw, &created, &p.Favorite, &p.stack, &p.cover); err != nil {
			return nil, false, err
		}
		when, valid := momentTime(o, raw, created)
		if !valid {
			continue
		}
		p.When = when
		if len(batch) > 0 && startsMoment(batch[len(batch)-1].When, p.When, o.Mode) {
			if finish(batch) {
				return result, true, nil
			}
			batch = nil
		}
		// A long trip may exceed the album selection limit. Carry one
		// photo into the next batch so 501 photos become 499 + 2.
		if len(batch) == MaxBulkTagFiles {
			if finish(batch[:len(batch)-1]) {
				return result, true, nil
			}
			batch = []MomentPhoto{batch[len(batch)-1]}
		}
		f.ID = p.ID
		p.Thumb = f.ThumbURL()
		batch = append(batch, p)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := finish(batch)
	return result, more, nil
}

func momentQuery(owner int64, o MomentOptions) (order, filter string, args []any) {
	order = "b.taken_at DESC,f.id DESC"
	filter = " AND b.taken_at<>''"
	args = []any{owner, nowUnix()}
	if o.Mode == "uploads" {
		order = "f.created_at DESC,f.id DESC"
		filter = ""
	} else if o.Year != "" {
		filter += " AND b.taken_at>=? AND b.taken_at<?"
		args = append(args, o.Year+"-01-01", o.Year+"-13-01")
	}
	if o.Unfiled {
		filter += " AND NOT EXISTS (SELECT 1 FROM album_files af JOIN albums a ON a.id=af.album_id WHERE af.file_id=f.id AND a.user_id=f.user_id)"
	}
	return order, filter, args
}

// Camera timestamps are local wall times. Only upload timestamps are UTC instants.
func momentTime(o MomentOptions, raw string, created int64) (time.Time, bool) {
	if o.Mode == "uploads" {
		if o.Zone == nil {
			o.Zone = time.UTC
		}
		return time.Unix(created, 0).In(o.Zone), true
	}
	when, err := time.Parse("2006-01-02T15:04:05", raw)
	return when, err == nil
}
