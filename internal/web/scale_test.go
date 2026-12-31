// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build scale

package web

// The scale test seeds a library the size of a busy instance and visits the
// pages that list it, recording every query each page issues. It fails if any
// of those queries reads a whole large table, and it reports page timings and
// query plans. It is slow, so it only runs on request: `make test-scale`.
// Set IMVAULT_SCALE_REPORT to a path to keep the report, and IMVAULT_SCALE_DB
// to a path that does not exist yet to keep a copy of the seeded database.

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"imvault/internal/db"
	"imvault/internal/testutil/scaleseed"
	"imvault/internal/testutil/sqltrace"
)

// scaleTables are the tables that grow with the library. Reading one of them
// end to end on a page view is what the scale test exists to catch.
var scaleTables = []string{"f", "files", "b", "blobs", "photo_looks", "photo_sights", "photo_faces", "af", "album_files", "ft", "file_tags",
	"favorites", "l", "album_links", "requested_files"}

// scaleBudget is the slowest a page may be, as a median. It is generous so a
// busy machine does not fail the run; the report shows the real numbers.
const scaleBudget = 1500 * time.Millisecond

type scalePage struct {
	name   string
	path   string
	viewer string // "heavy", "light" or "" for a guest
}

type scaleResult struct {
	page    scalePage
	status  int
	median  time.Duration
	queries []scaleQuery
}

type scaleQuery struct {
	sql   string
	plan  []string
	scans []string
	took  time.Duration
}

func TestScaleLibraryPages(t *testing.T) {
	rec := &sqltrace.Recorder{}
	var (
		fixture *scaleseed.Fixture
		dbPath  string
	)
	seedStart := time.Now()
	open := func(ctx context.Context, path string) (*sql.DB, error) {
		dbPath = path
		seeded, err := db.Open(ctx, path)
		if err != nil {
			return nil, err
		}
		fixture, err = scaleseed.Seed(ctx, seeded, scaleseed.Defaults())
		if err != nil {
			return nil, err
		}
		if keep := os.Getenv("IMVAULT_SCALE_DB"); keep != "" {
			// A copy to explore with the sqlite3 shell.
			if _, err := seeded.ExecContext(ctx, `VACUUM INTO ?`, keep); err != nil {
				return nil, err
			}
		}
		if err := seeded.Close(); err != nil {
			return nil, err
		}
		return sqltrace.Open(sqltrace.DSN(path), rec), nil
	}
	h := newHarnessOpen(t, nil, mailOff, true, open)
	t.Logf("seeded %d files, %d albums, %d file tags, %d share links in %s",
		fixture.Files, fixture.Albums, fixture.FileTags, fixture.Links, time.Since(seedStart).Round(time.Millisecond))

	h.srv.Pictures = &colorReader{}

	explain, err := sql.Open("sqlite", sqltrace.DSN(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = explain.Close() })

	clients := map[string]*http.Client{
		"heavy": h.signIn(t, fixture.Heavy.ID),
		"light": h.signIn(t, fixture.Light.ID),
		"":      {CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	tag := "/tags/" + fixture.Heavy.Username + "/" + fixture.TagSlug
	pages := []scalePage{
		{"gallery", "/gallery", "heavy"},
		{"gallery, deep page", "/gallery?page=300", "heavy"},
		{"gallery, search", "/gallery?q=harbor", "heavy"},
		{"gallery, search in photos", "/gallery?q=harbor&in=photo", "heavy"},
		{"gallery, photos with faces", "/gallery?faces=1", "heavy"},
		{"photos like one", "/f/" + fixture.DuplicateFile + "/similar", "heavy"},
		{"gallery, one year", "/gallery?year=2019", "heavy"},
		{"gallery, undated", "/gallery?year=unknown", "heavy"},
		{"gallery, by capture date", "/gallery?sort=taken", "heavy"},
		{"gallery, light member", "/gallery", "light"},
		{"albums list", "/albums", "heavy"},
		{"albums list, light member", "/albums", "light"},
		{"album page, big", "/a/" + fixture.BigAlbum.Slug, "heavy"},
		{"album page, big, last page", "/a/" + fixture.BigAlbum.Slug + "?page=150", "heavy"},
		{"album page, small", "/a/" + fixture.SmallAlbum.Slug, "heavy"},
		{"album page, shared, as member", "/a/" + fixture.SharedAlbum.Slug, "light"},
		{"recent feed", "/recent", "light"},
		{"recent feed, deep page", "/recent?page=200", "light"},
		{"shared, search", "/recent?q=harbor", "light"},
		{"shared, search in photos", "/recent?q=harbor&in=photo", "light"},
		{"shared, search for people", "/recent?q=man&in=photo", "light"},
		{"shared, photos with faces", "/recent?faces=1", "light"},
		{"favorites", "/favorites", "heavy"},
		{"tag page", tag, "heavy"},
		{"duplicates", "/duplicates", "heavy"},
		{"photos that look alike", "/duplicates/lookalikes", "heavy"},
		{"blurry photos", "/duplicates/blurry", "heavy"},
		{"duplicate copies", "/duplicates/" + fixture.DuplicateFile, "heavy"},
		{"tags index", "/tags", "heavy"},
		{"tags index, guest", "/tags", ""},
		{"home, guest", "/", ""},
		{"share link page", "/s/" + fixture.LinkCode + "/", ""},
		{"share link summary", "/s/" + fixture.LinkCode + "/summary", ""},
	}

	var results []scaleResult
	for _, page := range pages {
		results = append(results, runScalePage(t, h, rec, explain, clients[page.viewer], page))
	}
	report := scaleReport(fixture, results)
	if path := os.Getenv("IMVAULT_SCALE_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(report), 0o600); err != nil {
			t.Errorf("write report: %v", err)
		}
	}
	t.Log("\n" + report)

	for _, r := range results {
		if r.status != http.StatusOK {
			t.Errorf("%s: status %d", r.page.name, r.status)
		}
		if r.median > scaleBudget {
			t.Errorf("%s: median %s is over the %s budget", r.page.name, r.median, scaleBudget)
		}
		for _, q := range r.queries {
			if len(q.scans) > 0 {
				t.Errorf("%s reads a whole table: %v\n  in %s", r.page.name, q.scans, q.sql)
			}
		}
	}
}

func runScalePage(t *testing.T, h *harness, rec *sqltrace.Recorder, explain *sql.DB, client *http.Client, page scalePage) scaleResult {
	t.Helper()
	get := func() int {
		resp, err := client.Get(h.server.URL + page.path)
		if err != nil {
			t.Fatalf("%s: %v", page.name, err)
		}
		mustClose(t, resp.Body)
		return resp.StatusCode
	}
	result := scaleResult{page: page}
	rec.Start()
	result.status = get()
	statements := rec.Stop()

	const runs = 5
	timings := make([]time.Duration, 0, runs)
	for range runs {
		start := time.Now()
		get()
		timings = append(timings, time.Since(start))
	}
	slices.Sort(timings)
	result.median = timings[runs/2]

	seen := map[string]bool{}
	for _, st := range statements {
		key := sqltrace.Compact(st.SQL)
		if seen[key] {
			continue
		}
		seen[key] = true
		plan, err := sqltrace.Plan(t.Context(), explain, st)
		if err != nil {
			t.Errorf("%s: explain %s: %v", page.name, key, err)
			continue
		}
		if plan == nil {
			continue
		}
		result.queries = append(result.queries, scaleQuery{
			sql: key, plan: plan, scans: sqltrace.FullScans(plan, scaleTables...), took: timeQuery(t, explain, st),
		})
	}
	sort.SliceStable(result.queries, func(i, j int) bool { return result.queries[i].took > result.queries[j].took })
	return result
}

// timeQuery runs a recorded read to the end and reports how long it took.
func timeQuery(t *testing.T, conn *sql.DB, st sqltrace.Statement) time.Duration {
	args := make([]any, len(st.Args))
	for i, a := range st.Args {
		args[i] = a.Value
	}
	start := time.Now()
	rows, err := conn.QueryContext(t.Context(), st.SQL, args...)
	if err != nil {
		t.Errorf("time %s: %v", sqltrace.Compact(st.SQL), err)
		return 0
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
	}
	return time.Since(start)
}

func scaleReport(fx *scaleseed.Fixture, results []scaleResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Scale test: %d files, %d albums (largest %d files), %d file tags, %d share links, %d members\n\n",
		fx.Files, fx.Albums, fx.BigAlbum.Files, fx.FileTags, fx.Links, len(fx.Members))
	fmt.Fprintf(&b, "%-34s %6s %9s %8s %s\n", "page", "status", "median", "queries", "slowest query")
	for _, r := range results {
		slowest := time.Duration(0)
		if len(r.queries) > 0 {
			slowest = r.queries[0].took
		}
		fmt.Fprintf(&b, "%-34s %6d %9s %8d %s\n", r.page.name, r.status, r.median.Round(10*time.Microsecond), len(r.queries), slowest.Round(10*time.Microsecond))
	}
	b.WriteString("\nEvery query per page, slowest first, then the plans of the three slowest:\n")
	for _, r := range results {
		fmt.Fprintf(&b, "\n== %s (%s)\n", r.page.name, r.page.path)
		for _, q := range r.queries {
			fmt.Fprintf(&b, "   %9s  %.110s\n", q.took.Round(10*time.Microsecond), q.sql)
		}
		for i, q := range r.queries {
			if i == 3 {
				break
			}
			sqlText := q.sql
			if len(sqlText) > 240 {
				sqlText = sqlText[:240] + "..."
			}
			fmt.Fprintf(&b, "-- %s: %s\n", q.took.Round(10*time.Microsecond), sqlText)
			for _, line := range q.plan {
				fmt.Fprintf(&b, "   %s\n", line)
			}
		}
	}
	return b.String()
}
