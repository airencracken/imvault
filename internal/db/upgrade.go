// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/airencracken/comfylib/autobackup"

	"imvault/internal/closer"
)

// OpenLive opens the database people use. One that needs migrations is backed
// up first; u says where to, which version runs and how to go ahead without a
// backup. The backup holds the database alone: migrations never touch photos,
// clips or the encryption key, and copying those would take the room and time
// of the whole library.
func OpenLive(ctx context.Context, path string, u autobackup.Upgrade) (*sql.DB, error) {
	sqlDB, err := connect(ctx, path)
	if err != nil {
		return nil, err
	}
	u.App = "imvault"
	u.Pending = func(ctx context.Context) (string, error) { return pendingSchema(ctx, sqlDB) }
	u.Snapshot = func(ctx context.Context, dest string, limit int64) error {
		return snapshot(ctx, sqlDB, dest, limit)
	}
	if err := u.Run(ctx, func(ctx context.Context) error { return upgrade(ctx, sqlDB) }); err != nil {
		return nil, errors.Join(withPath(err, path), sqlDB.Close())
	}
	return sqlDB, nil
}

// pendingSchema returns the number of the last migration applied, such as 046,
// when there are more to apply. A database without any is new.
func pendingSchema(ctx context.Context, sqlDB *sql.DB) (string, error) {
	pending, err := Pending(ctx, sqlDB)
	if err != nil || len(pending) == 0 {
		return "", err
	}
	names, err := embeddedMigrations()
	if err != nil {
		return "", err
	}
	missing := make(map[string]bool, len(pending))
	for _, name := range pending {
		missing[name] = true
	}
	last := ""
	for _, name := range names {
		if !missing[name] {
			last, _, _ = strings.Cut(name, "_")
		}
	}
	return last, nil
}

func snapshot(ctx context.Context, sqlDB *sql.DB, dest string, limit int64) error {
	if err := autobackup.CheckDatabase(ctx, sqlDB, limit); err != nil {
		return err
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dest, "imvault.db")
	if _, err := sqlDB.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return fmt.Errorf("snapshot database: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	saved, err := OpenSnapshot(path)
	if err != nil {
		return err
	}
	defer closer.Discard(saved) // a read-only, immutable snapshot
	return CheckIntegrity(ctx, saved)
}

// OpenSnapshot opens a copied database without changing it or its directory.
func OpenSnapshot(filename string) (*sql.DB, error) {
	abs, err := filepath.Abs(filename)
	if err != nil {
		return nil, err
	}
	u := &url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&immutable=1"}
	return sql.Open("sqlite", u.String())
}

// CheckIntegrity reads the whole database and reports damage or broken
// references.
func CheckIntegrity(ctx context.Context, q Queryer) error {
	var integrity string
	if err := q.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("database integrity check: %s", integrity)
	}
	rows, err := q.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer closer.Discard(rows)
	if rows.Next() {
		return errors.New("database has broken foreign keys")
	}
	return rows.Err()
}
