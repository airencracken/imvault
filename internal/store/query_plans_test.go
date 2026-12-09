// SPDX-License-Identifier: AGPL-3.0-or-later

package store

// These tests pin the query plans the scale test (`make test-scale`) found
// matter on a large library. SQLite plans without statistics here, as it does
// on a real instance, so a plan chosen for a handful of rows is the plan it
// will use for fifty thousand.

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"imvault/internal/db"
	"imvault/internal/models"
	"imvault/internal/testutil/sqltrace"
)

type tracedStore struct {
	*Store
	rec     *sqltrace.Recorder
	explain *sql.DB
}

func newTracedStore(t *testing.T) (*tracedStore, context.Context) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "plans.db")
	migrated, err := db.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrated.Close(); err != nil {
		t.Fatal(err)
	}
	rec := &sqltrace.Recorder{}
	traced := sqltrace.Open(sqltrace.DSN(path), rec)
	explain, err := sql.Open("sqlite", sqltrace.DSN(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = traced.Close()
		_ = explain.Close()
	})
	return &tracedStore{Store: New(traced), rec: rec, explain: explain}, ctx
}

// plans runs fn and returns the plan of every read it issued that mentions
// marker.
func (ts *tracedStore) plans(t *testing.T, marker string, fn func()) [][]string {
	t.Helper()
	ts.rec.Start()
	fn()
	var out [][]string
	for _, st := range ts.rec.Stop() {
		if !strings.Contains(st.SQL, marker) {
			continue
		}
		plan, err := sqltrace.Plan(t.Context(), ts.explain, st)
		if err != nil {
			t.Fatalf("explain %s: %v", sqltrace.Compact(st.SQL), err)
		}
		if plan != nil {
			out = append(out, plan)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no query mentioning %q was issued", marker)
	}
	return out
}

// nested returns the plan lines under the first line containing header.
func nested(plan []string, header string) []string {
	for i, line := range plan {
		if !strings.Contains(line, header) {
			continue
		}
		depth := len(line) - len(strings.TrimLeft(line, " "))
		var out []string
		for _, next := range plan[i+1:] {
			if len(next)-len(strings.TrimLeft(next, " ")) <= depth {
				break
			}
			out = append(out, next)
		}
		return out
	}
	return nil
}

func anyLine(lines []string, needle string) bool {
	return slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, needle) })
}

func seedPlanLibrary(t *testing.T, ts *tracedStore, ctx context.Context) (owner, other *models.User, album int64) {
	t.Helper()
	owner = mustUser(t, ts.Store, ctx, "owner")
	other = mustUser(t, ts.Store, ctx, "other")
	a, err := ts.CreateAlbum(ctx, owner.ID, AlbumInput{Title: "Trip", Visibility: models.VisibilityMembers})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		f := mustFile(t, ts.Store, ctx, fmt.Sprintf("plan%d", i), &owner.ID, models.VisibilityMembers, nil)
		if err := ts.AddFileToAlbum(ctx, a.ID, f.ID); err != nil {
			t.Fatal(err)
		}
	}
	return owner, other, a.ID
}

func TestGalleryPageIsReadOffTheOwnerIndexWithoutSorting(t *testing.T) {
	ts, ctx := newTracedStore(t)
	owner, _, _ := seedPlanLibrary(t, ts, ctx)
	for _, plan := range ts.plans(t, "LIMIT ? OFFSET ?", func() {
		if _, err := ts.ListFiles(ctx, FileQuery{OwnerID: &owner.ID, Limit: 48}); err != nil {
			t.Fatal(err)
		}
	}) {
		page := nested(plan, "CO-ROUTINE page")
		if !anyLine(page, "idx_files_user_created") || anyLine(page, "TEMP B-TREE") {
			t.Errorf("the gallery page should come off idx_files_user_created unsorted:\n%s", strings.Join(plan, "\n"))
		}
	}
}

func TestRecentFeedWalksUploadOrderInsteadOfSortingEveryVisibleFile(t *testing.T) {
	ts, ctx := newTracedStore(t)
	_, other, _ := seedPlanLibrary(t, ts, ctx)
	for _, plan := range ts.plans(t, "LIMIT ? OFFSET ?", func() {
		if _, err := ts.ListFiles(ctx, FileQuery{VisibleTo: &other.ID, Limit: 48}); err != nil {
			t.Fatal(err)
		}
	}) {
		page := nested(plan, "CO-ROUTINE page")
		if !anyLine(page, "idx_files_created") || anyLine(page, "TEMP B-TREE") || anyLine(page, "MULTI-INDEX OR") {
			t.Errorf("the recent feed should walk idx_files_created:\n%s", strings.Join(plan, "\n"))
		}
	}
}

func TestNarrowedListingsStartFromTheirRelationNotTheVisibilityIndex(t *testing.T) {
	ts, ctx := newTracedStore(t)
	owner, other, album := seedPlanLibrary(t, ts, ctx)
	if err := ts.SetFavorite(ctx, other.ID, "plan1", true); err != nil {
		t.Fatal(err)
	}
	tag := int64(1)
	cases := map[string]FileQuery{
		"album":      {AlbumID: &album, VisibleTo: &other.ID},
		"tag":        {TagID: &tag, VisibleTo: &other.ID},
		"favorites":  {FavoritedBy: &other.ID, VisibleTo: &other.ID},
		"share link": {AlbumID: &album, SharedBy: &owner.ID},
	}
	for name, q := range cases {
		for _, plan := range ts.plans(t, "FROM files f", func() {
			if _, err := ts.CountFiles(ctx, q); err != nil {
				t.Fatal(err)
			}
			q.Limit = 48
			if _, err := ts.ListFiles(ctx, q); err != nil {
				t.Fatal(err)
			}
		}) {
			if anyLine(plan, "MULTI-INDEX OR") || anyLine(plan, "idx_files_visibility") {
				t.Errorf("%s: the listing is driven by the visibility index:\n%s", name, strings.Join(plan, "\n"))
			}
		}
	}
}

func TestOnThisDayStartsFromTheDate(t *testing.T) {
	ts, ctx := newTracedStore(t)
	owner, _, _ := seedPlanLibrary(t, ts, ctx)
	for _, plan := range ts.plans(t, "substr(b.taken_at, 6, 5)", func() {
		if _, err := ts.OnThisDay(ctx, owner.ID, time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}) {
		if len(plan) < 2 || !strings.Contains(plan[0], "SEARCH b USING INDEX blobs_month_day (<expr>=?)") || !strings.Contains(plan[1], "files_owner_hash") {
			t.Errorf("On this day should look the date up first, then the owner's copy:\n%s", strings.Join(plan, "\n"))
		}
	}
}

func TestDuplicateReviewReadsOnlyTheOwnerHashIndex(t *testing.T) {
	ts, ctx := newTracedStore(t)
	owner, _, _ := seedPlanLibrary(t, ts, ctx)
	for _, plan := range ts.plans(t, "GROUP BY f.sha256", func() {
		if _, err := ts.CountDuplicateGroups(ctx, owner.ID); err != nil {
			t.Fatal(err)
		}
	}) {
		if !anyLine(plan, "COVERING INDEX files_owner_hash") || anyLine(plan, "TEMP B-TREE FOR GROUP BY") {
			t.Errorf("duplicate groups should come off files_owner_hash alone:\n%s", strings.Join(plan, "\n"))
		}
	}
}

// randomLibrary fills a store with files at a few visibility levels, several
// owners, many shared upload seconds and some capture dates, favorites and
// album members, for the property tests.
func randomLibrary(t *testing.T, s *Store, ctx context.Context, rng *rand.Rand) (users []*models.User, album int64) {
	t.Helper()
	for i := range 3 {
		users = append(users, mustUser(t, s, ctx, fmt.Sprintf("member%d", i)))
	}
	a, err := s.CreateAlbum(ctx, users[0].ID, AlbumInput{Title: "Mixed", Visibility: models.VisibilityMembers, Access: models.AlbumAccessMembers})
	if err != nil {
		t.Fatal(err)
	}
	levels := []models.Visibility{models.VisibilityPrivate, models.VisibilityMembers, models.VisibilityPublic}
	for i := range 90 {
		owner := &users[rng.IntN(len(users))].ID
		if rng.IntN(10) == 0 {
			owner = nil
		}
		f := mustFile(t, s, ctx, fmt.Sprintf("r%03d", i), owner, levels[rng.IntN(len(levels))], nil)
		// Few distinct seconds, so the id has to break most ties.
		if _, err := s.db.ExecContext(ctx, `UPDATE files SET created_at = ? WHERE id = ?`, 1000+rng.IntN(6), f.ID); err != nil {
			t.Fatal(err)
		}
		if rng.IntN(3) > 0 {
			taken := fmt.Sprintf("%04d-%02d-%02dT10:00:00", 2015+rng.IntN(4), 1+rng.IntN(12), 1+rng.IntN(28))
			if _, err := s.db.ExecContext(ctx, `UPDATE blobs SET taken_at = ? WHERE sha256 = ?`, taken, f.SHA256); err != nil {
				t.Fatal(err)
			}
		}
		if rng.IntN(2) == 0 {
			if err := s.AddFileToAlbum(ctx, a.ID, f.ID); err != nil {
				t.Fatal(err)
			}
		}
		if rng.IntN(4) == 0 {
			if err := s.SetFavorite(ctx, users[1].ID, f.ID, true); err != nil {
				t.Fatal(err)
			}
		}
		if owner != nil && rng.IntN(12) == 0 {
			if _, err := s.db.ExecContext(ctx, `UPDATE files SET trashed_at = 5 WHERE id = ?`, f.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	return users, a.ID
}

func fileIDs(files []*models.File) []string {
	ids := make([]string, len(files))
	for i, f := range files {
		ids[i] = f.ID
	}
	return ids
}

// The filter form of the visibility predicate must admit exactly what the
// plain one does, for every viewer.
func TestVisibilityFilterAdmitsExactlyWhatVisibilityClauseDoes(t *testing.T) {
	s, ctx := newTestStore(t)
	users, _ := randomLibrary(t, s, ctx, rand.New(rand.NewPCG(7, 11)))
	viewers := []*int64{nil}
	for _, u := range users {
		viewers = append(viewers, &u.ID)
	}
	query := func(clause string, args []any) []string {
		rows, err := s.db.QueryContext(ctx, `SELECT f.id FROM files f WHERE `+clause+` ORDER BY f.id`, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		return ids
	}
	for _, viewer := range viewers {
		plain, plainArgs := visibilityClause("f", viewer)
		filter, filterArgs := visibilityFilter("f", viewer)
		if got, want := query(filter, filterArgs), query(plain, plainArgs); !slices.Equal(got, want) {
			t.Errorf("viewer %v: filter admits %v, clause admits %v", viewer, got, want)
		}
	}
}

// Every page of a listing is the matching slice of the whole listing, in the
// documented order, whatever the filter, sort, page size and offset.
func TestListFilesPagesAreSlicesOfTheWholeOrderedListing(t *testing.T) {
	s, ctx := newTestStore(t)
	rng := rand.New(rand.NewPCG(3, 5))
	users, album := randomLibrary(t, s, ctx, rng)
	queries := map[string]FileQuery{
		"gallery":       {OwnerID: &users[0].ID},
		"by date taken": {OwnerID: &users[0].ID, SortTaken: true},
		"recent":        {VisibleTo: &users[2].ID},
		"album":         {AlbumID: &album, VisibleTo: &users[1].ID},
		"favorites":     {FavoritedBy: &users[1].ID, VisibleTo: &users[1].ID},
		"share link":    {AlbumID: &album, SharedBy: &users[0].ID},
		"search":        {VisibleTo: &users[0].ID, Search: "r0"},
	}
	for name, q := range queries {
		whole := q
		whole.Limit = 1000
		all, err := s.ListFiles(ctx, whole)
		if err != nil {
			t.Fatal(err)
		}
		count, err := s.CountFiles(ctx, q)
		if err != nil || count != len(all) {
			t.Fatalf("%s: count %d, listing %d, %v", name, count, len(all), err)
		}
		if name == "gallery" || name == "recent" {
			sorted := slices.Clone(all)
			sort.SliceStable(sorted, func(i, j int) bool {
				if !sorted[i].CreatedAt.Equal(sorted[j].CreatedAt) {
					return sorted[i].CreatedAt.After(sorted[j].CreatedAt)
				}
				return sorted[i].ID > sorted[j].ID
			})
			if !slices.Equal(fileIDs(sorted), fileIDs(all)) {
				t.Errorf("%s is not newest first with the id breaking ties: %v", name, fileIDs(all))
			}
		}
		for range 25 {
			page := q
			page.Limit = 1 + rng.IntN(12)
			page.Offset = rng.IntN(len(all) + 3)
			got, err := s.ListFiles(ctx, page)
			if err != nil {
				t.Fatal(err)
			}
			end := min(page.Offset+page.Limit, len(all))
			var want []string
			if page.Offset < len(all) {
				want = fileIDs(all[page.Offset:end])
			}
			if !slices.Equal(fileIDs(got), want) {
				t.Errorf("%s limit %d offset %d = %v, want %v", name, page.Limit, page.Offset, fileIDs(got), want)
			}
		}
	}
}
