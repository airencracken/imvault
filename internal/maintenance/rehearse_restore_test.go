// SPDX-License-Identifier: AGPL-3.0-or-later

package maintenance

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"imvault/internal/storage"
)

// A backup made before an upgrade holds the database alone. It can be
// rehearsed, but never restored as if it were the whole library.
func TestDatabaseOnlyBackupIsRehearsedButNotRestored(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	input := t.TempDir()
	path := filepath.Join(input, "imvault.db")
	if _, err := f.store.DB().Exec("VACUUM INTO ?", path); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	if err := RehearseRestore(t.Context(), input, scratch, io.Discard); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(original, data) {
		t.Fatal("input was modified", err)
	}
	output := filepath.Join(t.TempDir(), "restored")
	if err := Restore(t.Context(), input, output, io.Discard); !errors.Is(err, errDatabaseOnly) {
		t.Fatal(err)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatal("restored a library without photos", err)
	}
	if err := os.WriteFile(path, original[:len(original)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RehearseRestore(t.Context(), input, scratch, io.Discard); err == nil {
		t.Fatal("accepted a damaged database")
	}
	if left, err := os.ReadDir(scratch); err != nil || len(left) != 0 {
		t.Fatal("left behind", left, err)
	}
}

func TestRestoreRehearsalMigratesAndChecksMedia(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	backup := filepath.Join(t.TempDir(), "snapshot")
	if err := Backup(ctx, f.cfg, f.store, f.objects, backup, io.Discard); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(backup, "imvault.db")
	prior, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prior.Exec("DELETE FROM schema_migrations WHERE version='036_forget_identifying_analytics.sql'"); err != nil {
		t.Fatal(err)
	}
	if err := prior.Close(); err != nil {
		t.Fatal(err)
	}
	manifest, err := readManifest(backup)
	if err != nil {
		t.Fatal(err)
	}
	root, err := storage.OpenDisk(backup)
	if err != nil {
		t.Fatal(err)
	}
	manifest.Database, err = Fingerprint(ctx, root, "imvault.db")
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backup, "manifest.json"), metadata, 0o600); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	if err := RehearseRestore(ctx, backup, scratch, io.Discard); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(original, data) {
		t.Fatal("input was modified", err)
	}
	object := filepath.Join(backup, "objects", manifest.Objects[0].Key)
	if err := os.WriteFile(object, []byte("tampered-media"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RehearseRestore(ctx, backup, scratch, io.Discard); err == nil {
		t.Fatal("accepted tampered media")
	}
	if files, err := os.ReadDir(scratch); err != nil || len(files) != 0 {
		t.Fatal("rehearsal left restored media", files, err)
	}
}
