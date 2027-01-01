// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"imvault/internal/apikeys"
	"imvault/internal/testutil"
)

const scopesMigration = "041_api_key_scopes.sql"

func scopesDatabase(t *testing.T) (*sql.DB, context.Context) {
	t.Helper()
	ctx := context.Background()
	database, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "scopes.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testutil.Close(t, database) })
	migrateBefore(t, ctx, database, scopesMigration)
	if _, err := database.ExecContext(ctx, `INSERT INTO users (id, username, email, password_hash, created_at) VALUES (1, 'alice', 'a@example.com', 'x', 1)`); err != nil {
		t.Fatal(err)
	}
	return database, ctx
}

// Keys issued before scopes existed keep every scope, so nothing that worked
// stops working, and the stored form is one the application can read.
func TestScopesMigrationKeepsExistingKeysFullAccess(t *testing.T) {
	t.Parallel()
	database, ctx := scopesDatabase(t)
	for i, prefix := range []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"} {
		if _, err := database.ExecContext(ctx, `INSERT INTO api_keys (user_id, name, prefix, key_hash, created_at) VALUES (1, 'old', ?, 'h', ?)`, prefix, i); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	rows, err := database.QueryContext(ctx, `SELECT scopes FROM api_keys`)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Close(t, rows)
	n := 0
	for rows.Next() {
		var stored string
		if err := rows.Scan(&stored); err != nil {
			t.Fatal(err)
		}
		grant, err := apikeys.Scopes.Parse(stored)
		if err != nil || !grant.Equal(apikeys.Scopes.All()) || stored != apikeys.Scopes.All().String() {
			t.Fatalf("migrated key holds %q (%v), want every scope in canonical form", stored, err)
		}
		n++
	}
	if rows.Err() != nil || n != 2 {
		t.Fatalf("read %d keys: %v", n, rows.Err())
	}
}

// The column refuses anything that is not lowercase names separated by single
// spaces, so a bad write fails in the database and not only in Go.
func TestScopesColumnConstraints(t *testing.T) {
	t.Parallel()
	database, ctx := scopesDatabase(t)
	if err := migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	insert := func(i int, scopes any) error {
		_, err := database.ExecContext(ctx, `INSERT INTO api_keys (user_id, name, prefix, key_hash, created_at, scopes) VALUES (1, 'k', ?, 'h', 1, ?)`,
			strings.Repeat(string(rune('a'+i%26)), 12)+string(rune('a'+i/26)), scopes)
		return err
	}
	for i, ok := range []string{"read", "read upload", "read upload write", "upload", "write", "future_scope read-2"} {
		if err := insert(i, ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	bad := []any{nil, "", " ", "Read", "READ", "read  write", " read", "read ", "read\twrite", "read,write", "read\nwrite",
		"read\x00", "rеad", "1read", "read 2write", "read -x", strings.Repeat("a", 257), "*", "read;DROP TABLE api_keys"}
	for i, value := range bad {
		if err := insert(10+i, value); err == nil {
			t.Errorf("%q was stored", value)
		}
	}
	// Updates are held to the same rule.
	if _, err := database.ExecContext(ctx, `UPDATE api_keys SET scopes = 'read  write'`); err == nil {
		t.Error("an update stored a malformed scope list")
	}
}

func TestScopesMigrationOnAFreshDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Close(t, database)
	if _, err := database.ExecContext(ctx, `INSERT INTO users (id, username, email, password_hash, created_at) VALUES (1, 'alice', 'a@example.com', 'x', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO api_keys (user_id, name, prefix, key_hash, created_at) VALUES (1, 'k', 'cccccccccccc', 'h', 1)`); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := database.QueryRowContext(ctx, `SELECT scopes FROM api_keys`).Scan(&stored); err != nil || stored != "read upload write" {
		t.Fatalf("default scopes %q (%v)", stored, err)
	}
}

// 041 was numbered after 042 and 043 had already landed on the development
// branch. The runner applies whatever embedded migration a database lacks, in
// name order, so each upgrade path must reach the same schema: a 0.31.1
// database (through 040) runs 041, 042 and 043 in turn, and a development
// database that already ran 042 and 043 runs 041 alone, after them.
func TestScopesMigrationAppliesOnEveryUpgradePath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		applied func(string) bool
		want    []string
	}{
		{"from 0.31.1", func(name string) bool { return name < scopesMigration },
			[]string{scopesMigration, "042_library_indexes.sql", "043_album_link_downloads.sql", "044_join_requests.sql", "045_api_key_terms.sql", "046_photo_looks.sql", "047_photo_sights.sql", "048_album_link_joining.sql"}},
		{"from a database with 042 and 043", func(name string) bool { return name != scopesMigration },
			[]string{scopesMigration}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "upgrade.db")
			raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := raw.ExecContext(ctx, schemaMigrationsDDL); err != nil {
				t.Fatal(err)
			}
			names, err := embeddedMigrations()
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				if tc.applied(name) {
					if err := applyMigration(ctx, raw, name); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, statement := range []string{
				`INSERT INTO users (id, username, email, password_hash, created_at) VALUES (1, 'alice', 'a@example.com', 'x', 1)`,
				`INSERT INTO api_keys (user_id, name, prefix, key_hash, created_at) VALUES (1, 'old', 'dddddddddddd', 'h', 1)`,
			} {
				if _, err := raw.ExecContext(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			pending, err := Pending(ctx, raw)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(pending, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("pending %v, want %v", pending, tc.want)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}

			database, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Close(t, database)
			if pending, err := Pending(ctx, database); err != nil || len(pending) != 0 {
				t.Fatalf("after Open, pending %v (%v)", pending, err)
			}
			var stored string
			if err := database.QueryRowContext(ctx, `SELECT scopes FROM api_keys WHERE prefix = 'dddddddddddd'`).Scan(&stored); err != nil || stored != apikeys.Scopes.All().String() {
				t.Fatalf("existing key holds %q (%v), want every scope", stored, err)
			}
			// The other two migrations' changes are in place whichever order ran.
			var indexes int
			if err := database.QueryRowContext(ctx,
				`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name IN ('files_owner_hash', 'blobs_month_day')`,
			).Scan(&indexes); err != nil || indexes != 2 {
				t.Fatalf("library indexes: %d (%v)", indexes, err)
			}
			var allow int
			if err := database.QueryRowContext(ctx,
				`SELECT count(*) FROM pragma_table_info('album_links') WHERE name = 'allow_download'`,
			).Scan(&allow); err != nil || allow != 1 {
				t.Fatalf("album_links.allow_download: %d (%v)", allow, err)
			}
		})
	}
}
