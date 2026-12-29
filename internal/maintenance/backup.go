// SPDX-License-Identifier: AGPL-3.0-or-later

package maintenance

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/airencracken/comfylib/autobackup"
	"io"
	"os"
	"path/filepath"
	"time"

	"imvault/internal/closer"
	"imvault/internal/config"
	"imvault/internal/db"
	"imvault/internal/instance"
	"imvault/internal/secrets"
	"imvault/internal/storage"
	"imvault/internal/store"
)

type Manifest struct {
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	Database  Object    `json:"database"`
	Secret    Object    `json:"secret"`
	Objects   []Object  `json:"objects"`
}

// Backup holds a shared instance lock and pins objects against deletion.
// The output appears only after every database, key and object check succeeds.
func Backup(ctx context.Context, cfg *config.Config, st *store.Store, source storage.Backend, output string, out io.Writer) error {
	return backupWithLimit(ctx, cfg, st, source, output, 0, out)
}

// BackupLimited bounds the entire uncompressed snapshot while copying. The
// existing manual backup keeps its original behavior and has no implicit cap.
func BackupLimited(ctx context.Context, cfg *config.Config, st *store.Store, source storage.Backend, output string, limit int64, out io.Writer) error {
	if limit <= 0 {
		return errors.New("backup copy cap must be positive")
	}
	if err := autobackup.CheckDatabase(ctx, st.DB(), limit); err != nil {
		return err
	}
	err := backupWithLimit(ctx, cfg, st, source, output, limit, out)
	if errors.Is(err, errOverBudget) {
		return &autobackup.LimitError{Limit: limit}
	}
	return err
}

func backupWithLimit(ctx context.Context, cfg *config.Config, st *store.Store, source storage.Backend, output string, limit int64, out io.Writer) (err error) {
	lock, err := instance.AcquireBackup(ctx, cfg.DBPath)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	stage, err := stageDirectory(output)
	if err != nil {
		return err
	}
	// Once published, the stage has been renamed away and this is a no-op.
	defer func() { err = errors.Join(err, os.RemoveAll(stage)) }()
	if _, err := st.DB().ExecContext(ctx, `VACUUM INTO ?`, filepath.Join(stage, "imvault.db")); err != nil {
		return fmt.Errorf("snapshot database: %w", err)
	}
	key, err := backupKey(cfg)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, "secret.key"), key, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Join(stage, "imvault.db"), 0o600); err != nil {
		return err
	}
	if err := validateDatabase(ctx, filepath.Join(stage, "imvault.db"), key, nil); err != nil {
		return err
	}
	snapshot, err := openSnapshot(filepath.Join(stage, "imvault.db"))
	if err != nil {
		return err
	}
	defer closer.Discard(snapshot)
	remaining, err := remainingCopyBudget(stage, limit)
	if err != nil {
		return err
	}
	manifest, err := backupObjects(ctx, store.New(snapshot), source, stage, limit, remaining, out)
	if err != nil {
		return err
	}
	if err := writeBackupManifest(ctx, stage, manifest, remaining); err != nil {
		return err
	}
	return publishDirectory(stage, output)
}

func writeBackupManifest(ctx context.Context, stage string, manifest Manifest, remaining *int64) error {
	root, err := storage.NewDisk(stage)
	if err != nil {
		return err
	}
	manifest.Database, err = Fingerprint(ctx, root, "imvault.db")
	if err != nil {
		return err
	}
	manifest.Secret, err = Fingerprint(ctx, root, "secret.key")
	if err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if remaining != nil && int64(len(encoded)+1) > *remaining {
		return errOverBudget
	}
	if err := os.WriteFile(filepath.Join(stage, "manifest.json"), append(encoded, '\n'), 0o600); err != nil {
		return err
	}
	return nil
}

func backupObjects(ctx context.Context, st *store.Store, source storage.Backend, stage string, limit int64, remaining *int64, out io.Writer) (Manifest, error) {
	manifest := Manifest{Version: 1, CreatedAt: time.Now().UTC(), Objects: []Object{}}
	entries, err := Inventory(ctx, st)
	if err != nil {
		return manifest, err
	}
	if remaining != nil {
		if err := checkOriginals(entries, limit, *remaining); err != nil {
			return manifest, err
		}
	}
	dest, err := storage.NewDisk(filepath.Join(stage, "objects"))
	if err != nil {
		return manifest, err
	}
	var bounded storage.Backend = dest
	if remaining != nil {
		bounded = &copyBudgetBackend{Backend: dest, remaining: remaining}
	}
	copied, err := copyInventory(ctx, source, bounded, entries, out, "backed up")
	if err != nil {
		return manifest, fmt.Errorf("backup %w", err)
	}
	manifest.Objects = copied
	return manifest, nil
}

func backupKey(cfg *config.Config) ([]byte, error) {
	key := []byte(cfg.SecretKey)
	if len(key) == 0 {
		var err error
		key, err = os.ReadFile(cfg.SecretKeyFile)
		if err != nil {
			return nil, fmt.Errorf("read existing secret key: %w", err)
		}
	}
	if _, err := secrets.Load("", string(key)); err != nil {
		return nil, err
	}
	return append(bytes.TrimSpace(key), '\n'), nil
}

func stageDirectory(output string) (string, error) {
	if output == "" {
		return "", errors.New("an output directory is required")
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		return "", errors.New("output must be a new directory")
	}
	parent := filepath.Dir(output)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(parent, ".imvault-maintenance-*")
}

func publishDirectory(stage, output string) error {
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		return errors.New("output already exists; it was not replaced")
	}
	if err := syncTree(stage); err != nil {
		return err
	}
	if err := os.Rename(stage, output); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(output))
	if err != nil {
		return err
	}
	defer closer.Discard(dir) // opened only to sync it
	return dir.Sync()
}

// syncTree flushes files before the directory is published as a complete backup.
func syncTree(root string) error {
	return filepath.WalkDir(root, func(name string, _ os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		defer closer.Discard(f) // opened only to sync it
		return f.Sync()
	})
}

// validateDatabase opens a copied snapshot read-only: restore verification must
// not migrate it, run write triggers, or modify the source backup.
func validateDatabase(ctx context.Context, filename string, key []byte, objects []Object) error {
	database, err := openSnapshot(filename)
	if err != nil {
		return err
	}
	defer closer.Discard(database) // a read-only, immutable snapshot
	// A snapshot from a newer Imvault is refused here rather than by the
	// server it would be restored for, before any object is copied.
	// One that predates this binary is fine: the server migrates it on start.
	if _, err := db.Pending(ctx, database); err != nil {
		return err
	}
	var integrity string
	if err := database.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("database integrity check: %s", integrity)
	}
	rows, err := database.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	broken := rows.Next()
	rowErr := rows.Err()
	closer.Discard(rows)
	if rowErr != nil {
		return rowErr
	}
	if broken {
		return errors.New("database has broken foreign keys")
	}
	if err := validateSecrets(ctx, database, key); err != nil {
		return err
	}
	if objects == nil {
		return nil
	}
	return validateInventory(ctx, store.New(database), objects)
}

func validateSecrets(ctx context.Context, database *sql.DB, key []byte) error {
	cipher, err := secrets.Load("", string(key))
	if err != nil {
		return err
	}
	rows, err := database.QueryContext(ctx, `SELECT totp_secret FROM users WHERE totp_secret != ''`)
	if err != nil {
		return err
	}
	defer closer.Discard(rows)
	for rows.Next() {
		var secret string
		if err := rows.Scan(&secret); err != nil {
			return err
		}
		if _, err := cipher.Decrypt(secret); err != nil {
			return errors.New("secret.key cannot decrypt the database's two-factor secrets")
		}
	}
	return rows.Err()
}
