// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"path/filepath"
	"testing"
)

// A key made before the upgrade keeps the terms its owner saw.
func TestKeyTermsMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old := buildDatabaseBefore(t, path, "045_api_key_terms.sql")
	if _, err := old.Exec(`INSERT INTO users (id, username, password_hash, created_at) VALUES (1, 'olive', 'h', 1);
		INSERT INTO api_keys (user_id, name, prefix, key_hash, created_at) VALUES (1, 'Older', 'aaaaaaaaaaaa', 'h', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var terms int
	if err := upgraded.QueryRow("SELECT terms FROM api_keys").Scan(&terms); err != nil || terms != 1 {
		t.Fatal("an upgraded key has terms", terms, err)
	}
	if _, err := upgraded.Exec("UPDATE api_keys SET terms = 0"); err == nil {
		t.Fatal("terms 0 was accepted")
	}
}
