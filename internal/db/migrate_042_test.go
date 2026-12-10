// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"path/filepath"
	"slices"
	"testing"
)

// indexColumns lists an index's key columns in order, with "<expr>" for an
// expression.
func indexColumns(t *testing.T, q Queryer, index string) []string {
	t.Helper()
	rows, err := q.QueryContext(t.Context(), `SELECT coalesce(name, '<expr>') FROM pragma_index_xinfo(?) WHERE key = 1 ORDER BY seqno`, index)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return columns
}

func TestLibraryIndexMigrationRebuildsListingIndexesAndKeepsRows(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "old.db")
	raw := buildDatabaseBefore(t, path, "042_library_indexes.sql")
	for _, statement := range []string{
		`INSERT INTO users (id, username, password_hash, created_at) VALUES (1, 'owner', 'x', 1)`,
		`INSERT INTO blobs (sha256, size, object_key, created_at, taken_at) VALUES ('aa', 1, 'o', 1, '2019-12-09T10:00:00'), ('bb', 1, 'o', 1, '')`,
		`INSERT INTO files (id, user_id, original_name, ext, mime, size, sha256, created_at) VALUES ('one', 1, 'a', 'jpg', 'image/jpeg', 1, 'aa', 5), ('two', 1, 'b', 'jpg', 'image/jpeg', 1, 'bb', 5)`,
	} {
		if _, err := raw.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	want := map[string][]string{
		"idx_files_user_created": {"user_id", "created_at", "id"},
		"idx_files_created":      {"created_at", "id"},
		"files_owner_hash":       {"user_id", "sha256", "trashed_at", "expires_at", "created_at", "id"},
		"blobs_month_day":        {"<expr>", "taken_at"},
	}
	for index, columns := range want {
		if got := indexColumns(t, db, index); !slices.Equal(got, columns) {
			t.Errorf("%s columns = %v, want %v", index, got, columns)
		}
	}
	var files, dated int
	if err := db.QueryRow(`SELECT count(*) FROM files`).Scan(&files); err != nil || files != 2 {
		t.Fatalf("files after migration = %d, %v", files, err)
	}
	// The partial index holds only dated blobs, and a query on the month and
	// day finds them through it.
	if err := db.QueryRow(`SELECT count(*) FROM blobs INDEXED BY blobs_month_day
		WHERE length(taken_at) >= 10 AND substr(taken_at, 6, 5) = '12-09'`).Scan(&dated); err != nil || dated != 1 {
		t.Fatalf("dated blobs through the index = %d, %v", dated, err)
	}
}
