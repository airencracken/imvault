// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"fmt"
	"testing"
	"time"

	"imvault/internal/models"
)

func TestMomentHighlights(t *testing.T) {
	for size := 2; size <= 500; size += 3 {
		var photos []MomentPhoto
		for i := 0; i < size; i++ {
			photos = append(photos, MomentPhoto{ID: fmt.Sprint(i), hash: fmt.Sprint(i), Favorite: i == 1, When: time.Unix(int64(size-i), 0)})
		}
		m := curateMoment(photos)
		if len(m.Highlights) != min(size, 8) || !m.Photos[size-2].Pick {
			t.Fatal("highlight count or favorite", size)
		}
		for i := 1; i < len(m.Highlights); i++ {
			if !m.Highlights[i].When.After(m.Highlights[i-1].When) {
				t.Fatal("unordered highlights")
			}
		}
	}
	m := curateMoment([]MomentPhoto{{hash: "one", stack: 4, area: 2048}, {hash: "two", stack: 4, cover: true}, {hash: "same"}, {hash: "same", Favorite: true}})
	if len(m.Highlights) != 2 || !m.Highlights[0].Favorite || !m.Highlights[1].cover {
		t.Fatal("duplicate pick", m)
	}
}

func TestMomentBoundaries(t *testing.T) {
	now := time.Now()
	for mode, gap := range map[string]time.Duration{"outing": 3 * time.Hour, "trip": 36 * time.Hour, "uploads": 30 * time.Minute} {
		if startsMoment(now, now.Add(-gap), mode) || !startsMoment(now, now.Add(-gap-time.Second), mode) {
			t.Fatal(mode)
		}
	}
	s, ctx := newTestStore(t)
	u := mustUser(t, s, ctx, "one")
	for i := 0; i < 18; i++ {
		f := mustFile(t, s, ctx, fmt.Sprint(i), &u.ID, models.VisibilityPrivate, nil)
		if _, err := s.db.Exec("UPDATE blobs SET taken_at=? WHERE sha256=?", fmt.Sprintf("2025-03-%02dT10:00:00", 1+i/2), f.SHA256); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 2; i++ {
		groups, more, err := s.Moments(ctx, u.ID, MomentOptions{Mode: "day", Page: i, Year: "2025"})
		if err != nil || more != (i == 1) || len(groups) != map[int]int{1: 8, 2: 1}[i] || groups[0].Photos[0].When.Day() != 9-(i-1)*8 {
			t.Fatal("pagination", i, len(groups), more, err)
		}
	}
}

func TestMomentLongTripKeepsEveryPhoto(t *testing.T) {
	s, ctx := newTestStore(t)
	u := mustUser(t, s, ctx, "traveler")
	for i := 0; i <= MaxBulkTagFiles; i++ {
		mustFile(t, s, ctx, fmt.Sprintf("trip%d", i), &u.ID, models.VisibilityPrivate, nil)
	}
	groups, more, err := s.Moments(ctx, u.ID, MomentOptions{Mode: "uploads", Page: 1})
	if err != nil || more || len(groups) != 2 {
		t.Fatal(len(groups), more, err)
	}
	seen := map[string]bool{}
	for _, g := range groups {
		if len(g.Photos) < 2 || len(g.Photos) > MaxBulkTagFiles {
			t.Fatal(len(g.Photos))
		}
		for _, p := range g.Photos {
			if seen[p.ID] {
				t.Fatal("repeated photo", p.ID)
			}
			seen[p.ID] = true
		}
	}
	if len(seen) != MaxBulkTagFiles+1 {
		t.Fatal("dropped a photo", len(seen))
	}
}
