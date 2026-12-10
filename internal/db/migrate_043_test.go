// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"path/filepath"
	"testing"
)

// A share link made before downloads existed keeps showing the album and
// nothing more: the new option starts off for it, and the column holds only
// the two values the code reads.
func TestAlbumLinkDownloadMigrationLeavesExistingLinksViewOnly(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "old.db")
	raw := buildDatabaseBefore(t, path, "043_album_link_downloads.sql")
	for _, statement := range []string{
		`INSERT INTO users (id, username, password_hash, created_at) VALUES (1, 'owner', 'x', 1)`,
		`INSERT INTO albums (id, user_id, title, slug, created_at) VALUES (1, 1, 'Trip', 'trip', 1)`,
		`INSERT INTO album_links (album_id, created_by, prefix, code_hash, label, created_at, expires_at) VALUES (1, 1, 'old', 'h', 'before', 1, 100)`,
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

	var allow int
	var label string
	if err := db.QueryRow(`SELECT allow_download, label FROM album_links WHERE prefix = 'old'`).Scan(&allow, &label); err != nil {
		t.Fatal(err)
	}
	if allow != 0 || label != "before" {
		t.Fatalf("existing link after migration: allow_download=%d label=%q", allow, label)
	}
	if _, err := db.Exec(`INSERT INTO album_links (album_id, created_by, prefix, code_hash, created_at, expires_at) VALUES (1, 1, 'new', 'h', 1, 100)`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT allow_download FROM album_links WHERE prefix = 'new'`).Scan(&allow); err != nil || allow != 0 {
		t.Fatalf("a link stored without the option allows downloads: %d, %v", allow, err)
	}
	for _, bad := range []any{2, -1, "yes", nil} {
		if _, err := db.Exec(`UPDATE album_links SET allow_download = ? WHERE prefix = 'new'`, bad); err == nil {
			t.Errorf("allow_download accepted %v", bad)
		}
	}
	if _, err := db.Exec(`UPDATE album_links SET allow_download = 1 WHERE prefix = 'new'`); err != nil {
		t.Fatal("allow_download refused 1:", err)
	}
}
