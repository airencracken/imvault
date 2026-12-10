// SPDX-License-Identifier: AGPL-3.0-or-later

package migrated

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"imvault/internal/db"
)

func open(t *testing.T, opener func(context.Context, string) (*sql.DB, error), path string) *sql.DB {
	t.Helper()
	database, err := opener(t.Context(), path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return database
}

func strings(t *testing.T, database *sql.DB, query string) []string {
	t.Helper()
	rows, err := database.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer func() { _ = rows.Close() }() // read-only
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// A copy is the database db.Open makes from nothing: the same schema, every
// migration recorded, the same rows in every table, and pragmas db.Open sets.
func TestCopyMatchesAFreshlyMigratedDatabase(t *testing.T) {
	dir := t.TempDir()
	started := time.Now().Unix()
	fresh := open(t, db.Open, filepath.Join(dir, "fresh.db"))
	copied := open(t, Open, filepath.Join(dir, "copy.db"))

	const schema = `SELECT type || ' ' || name || ' ' || tbl_name || ' ' || coalesce(sql, '')
		FROM sqlite_master ORDER BY type, name`
	want, got := strings(t, fresh, schema), strings(t, copied, schema)
	if len(want) == 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("schema differs:\n got %q\nwant %q", got, want)
	}
	const versions = `SELECT version FROM schema_migrations ORDER BY version`
	if want, got := strings(t, fresh, versions), strings(t, copied, versions); len(want) == 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("migrations differ:\n got %q\nwant %q", got, want)
	}
	pending, err := db.Pending(t.Context(), copied)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending migrations in the copy = %q, %v", pending, err)
	}
	for _, table := range strings(t, fresh, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`) {
		if table == "schema_migrations" || table == "comfy_analytics_meta" {
			continue // applied_at and started hold the time each was made
		}
		count := `SELECT count(*) FROM "` + table + `"`
		if want, got := strings(t, fresh, count), strings(t, copied, count); !reflect.DeepEqual(got, want) {
			t.Errorf("%s holds %v rows in the copy, %v when fresh", table, got, want)
		}
	}
	for _, pragma := range []string{"journal_mode", "foreign_keys", "synchronous", "busy_timeout"} {
		if want, got := strings(t, fresh, "PRAGMA "+pragma), strings(t, copied, "PRAGMA "+pragma); !reflect.DeepEqual(got, want) {
			t.Errorf("PRAGMA %s = %v in the copy, %v when fresh", pragma, got, want)
		}
	}
	// Analytics begin when the copy is opened, not when the template was made.
	began := strings(t, copied, `SELECT started FROM comfy_analytics_meta`)
	if len(began) != 1 {
		t.Fatalf("analytics meta rows = %q", began)
	}
	if at, err := strconv.ParseInt(began[0], 10, 64); err != nil || at < started {
		t.Fatalf("analytics started at %q, before the test began at %d", began[0], started)
	}
}

// Copies share nothing: a write to one is invisible in another.
func TestCopiesAreIndependent(t *testing.T) {
	dir := t.TempDir()
	first := open(t, Open, filepath.Join(dir, "first.db"))
	second := open(t, Open, filepath.Join(dir, "second.db"))
	if _, err := first.ExecContext(t.Context(), `CREATE TABLE only_here (x)`); err != nil {
		t.Fatal(err)
	}
	if got := strings(t, second, `SELECT name FROM sqlite_master WHERE name = 'only_here'`); len(got) != 0 {
		t.Fatalf("a table made in one copy appears in another: %q", got)
	}
}

// Open never overwrites a database that is already there, and reports a
// path it cannot create.
func TestOpenRefusesExistingAndUnwritablePaths(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing.db")
	if err := os.WriteFile(existing, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"existing file":     existing,
		"missing directory": filepath.Join(dir, "missing", "test.db"),
		"directory":         dir,
		"empty":             "",
	} {
		t.Run(name, func(t *testing.T) {
			database, err := Open(t.Context(), path)
			if err == nil {
				_ = database.Close()
				t.Fatal("Open succeeded")
			}
		})
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "keep me" {
		t.Fatalf("existing file changed to %q, %v", data, err)
	}
	if _, err := Open(t.Context(), existing); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("existing file error = %v, want fs.ErrExist", err)
	}
}

// Tests in parallel can all open copies at once; the race detector checks
// the template is built once and shared safely.
func TestConcurrentOpens(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Go(func() {
			database, err := Open(context.Background(), filepath.Join(dir, strconv.Itoa(i)+".db"))
			if err == nil {
				err = errors.Join(database.PingContext(context.Background()), database.Close())
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}
