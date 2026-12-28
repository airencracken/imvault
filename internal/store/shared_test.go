// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"imvault/internal/models"
)

// Whatever the week, photos listed by camera date are the shared ones from
// that week whose owners show it, everyone's newest first.
func TestSharedTakenListsExactlyWhatOwnersShow(t *testing.T) {
	s, ctx := newTestStore(t)
	rng := rand.New(rand.NewPCG(17, 19)) // #nosec G404 -- test data.
	randomLibrary(t, s, ctx, rng)
	if _, err := s.db.ExecContext(ctx, `UPDATE files SET show_camera = rowid % 3 > 0`); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListFiles(ctx, FileQuery{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	const wall = "2006-01-02T15:04:05"
	total := 0
	for week := range 4 * 53 {
		from := time.Date(2015, 1, 1+7*week, 0, 0, 0, 0, time.UTC)
		until := from.AddDate(0, 0, 7)
		want := map[string]bool{}
		for _, f := range all {
			if f.TakenAt >= from.Format(wall) && f.TakenAt < until.Format(wall) && f.ShowCamera && f.UserID != nil && f.Visibility != models.VisibilityPrivate && f.TrashedAt == nil {
				want[f.ID] = true
			}
		}
		got, err := s.SharedTaken(ctx, from, until, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range got {
			if !want[f.ID] {
				t.Fatalf("%s: %s is listed, taken %s, shown %v", from, f.ID, f.TakenAt, f.ShowCamera)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %d listed, want %d", from, len(got), len(want))
		}
		total += len(got)
	}
	if total < 10 {
		t.Fatal("too few photos to prove anything:", total)
	}
}

// A year of photos is not read to find a week of them.
func TestSharedTakenStartsFromTheDate(t *testing.T) {
	ts, ctx := newTracedStore(t)
	seedPlanLibrary(t, ts, ctx)
	for _, plan := range ts.plans(t, "b.taken_at >=", func() {
		if _, err := ts.SharedTaken(ctx, time.Date(2024, 12, 22, 0, 0, 0, 0, time.UTC), time.Date(2024, 12, 29, 0, 0, 0, 0, time.UTC), 20); err != nil {
			t.Fatal(err)
		}
	}) {
		if !anyLine(plan, "SEARCH b USING") || !anyLine(plan, "blobs_taken") || anyLine(plan, "SCAN f") {
			t.Errorf("a week of camera dates should come off their index:\n%s", strings.Join(plan, "\n"))
		}
	}
}
