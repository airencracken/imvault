// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/airencracken/comfylib/autobackup"
)

func quietUpgrade(t *testing.T) autobackup.Upgrade {
	return autobackup.Upgrade{Directory: filepath.Join(t.TempDir(), "backups"), Version: "9.9.9", Command: "imvault upgrade-database --without-backup", Logger: slog.New(slog.DiscardHandler)}
}

// olderDatabase has one photo and every migration but the last one.
func olderDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "imvault.db")
	old := buildDatabaseBefore(t, path, "047_photo_sights.sql")
	if _, err := old.Exec(`INSERT INTO blobs (sha256, size, object_key, preview_key, created_at) VALUES ('aa', 1, 'o', 'p', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func migrations(t *testing.T, path string) []string {
	t.Helper()
	database, err := OpenSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	applied, err := appliedMigrations(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range applied {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func upgradeBackups(t *testing.T, u autobackup.Upgrade) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(u.Directory, "imvault-before-*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestUpgradeBackupHoldsTheOlderDatabase(t *testing.T) {
	path, u := olderDatabase(t), quietUpgrade(t)
	before := migrations(t, path)
	database, err := OpenLive(t.Context(), path, u)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if after := migrations(t, path); len(after) <= len(before) {
		t.Fatal("not upgraded", after)
	}
	found := upgradeBackups(t, u)
	if len(found) != 1 || filepath.Base(found[0])[:40] != "imvault-before-9.9.9-from-schema-046-202" {
		t.Fatal(found)
	}
	archives, err := filepath.Glob(filepath.Join(found[0], "snapshot.tar.*"))
	if err != nil || len(archives) != 1 {
		t.Fatal(archives, err)
	}
	out := t.TempDir()
	if text, err := exec.Command("tar", "-xf", archives[0], "-C", out).CombinedOutput(); err != nil { // #nosec G204 -- test paths
		t.Fatalf("%v: %s", err, text)
	}
	files, err := os.ReadDir(out)
	if err != nil || len(files) != 1 || files[0].Name() != "imvault.db" {
		t.Fatal("holds more than the database", files, err)
	}
	restored := filepath.Join(out, "imvault.db")
	if got := migrations(t, restored); !slices.Equal(got, before) {
		t.Fatalf("restored %q, want %q", got, before)
	}
	// It upgrades like the original did, with its photo.
	database, err = Open(t.Context(), restored)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	var photos int
	if err := database.QueryRow("SELECT count(*) FROM blobs").Scan(&photos); err != nil || photos != 1 {
		t.Fatal(photos, err)
	}
}

func TestFailedUpgradeBackupChangesNothing(t *testing.T) {
	damaged := func(t *testing.T, path string) {
		t.Helper()
		database, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec("PRAGMA foreign_keys=OFF; CREATE TABLE lost (id INTEGER REFERENCES blobs(sha256)); INSERT INTO lost VALUES (7)"); err != nil {
			t.Fatal(err)
		}
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for name, prepare := range map[string]func(*testing.T, string, autobackup.Upgrade){
		"no directory": func(t *testing.T, _ string, u autobackup.Upgrade) {
			if err := os.WriteFile(u.Directory, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"broken references": func(t *testing.T, path string, _ autobackup.Upgrade) { damaged(t, path) },
	} {
		t.Run(name, func(t *testing.T) {
			path, u := olderDatabase(t), quietUpgrade(t)
			prepare(t, path, u)
			before := migrations(t, path)
			if _, err := OpenLive(t.Context(), path, u); !errors.As(err, new(*autobackup.UpgradeError)) {
				t.Fatal(err)
			}
			if got := migrations(t, path); !slices.Equal(got, before) || len(upgradeBackups(t, u)) != 0 {
				t.Fatal("changed", got)
			}
			u.WithoutBackup = true
			database, err := OpenLive(t.Context(), path, u)
			if err != nil {
				t.Fatal(err)
			}
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNewCurrentAndNewerDatabasesMakeNoUpgradeBackup(t *testing.T) {
	u := quietUpgrade(t)
	path := filepath.Join(t.TempDir(), "imvault.db")
	for range 2 { // New, then current.
		database, err := OpenLive(t.Context(), path, u)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec("SELECT 1"); err != nil {
			t.Fatal(err)
		}
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
	}
	database, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec("INSERT INTO schema_migrations VALUES ('999_later.sql', 1)"); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	var newer *NewerSchemaError
	if _, err := OpenLive(context.Background(), path, u); !errors.As(err, &newer) || newer.Path != path {
		t.Fatal(err)
	}
	if found := upgradeBackups(t, u); len(found) != 0 {
		t.Fatal(found)
	}
}
