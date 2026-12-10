// SPDX-License-Identifier: AGPL-3.0-or-later

// Package migrated gives tests a fully migrated database without running
// every migration again for each one.
//
// Running all migrations is most of the cost of a test that only needs an
// empty, current database, and under the race detector it dominates the
// suite. Open migrates one template per test binary with db.Open, keeps its
// bytes in memory, and writes a copy for each caller before opening it with
// db.Open again. That second db.Open finds nothing pending, so the caller
// gets exactly the database db.Open returns for a restart of an empty,
// current instance. Tests of migrations themselves must keep calling db.Open
// on an empty or older file.
package migrated

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"imvault/internal/db"
)

var template struct {
	once  sync.Once
	bytes []byte
	err   error
}

// Open writes a migrated copy of an empty database to path, which must not
// exist yet, and opens it with db.Open.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	template.once.Do(func() { template.bytes, template.err = build() })
	if template.err != nil {
		return nil, fmt.Errorf("migrated template: %w", template.err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = file.Write(template.bytes)
	if err = errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	return db.Open(ctx, path)
}

// build migrates a database in a scratch directory and returns its bytes,
// with the write-ahead log folded in, then removes the directory.
func build() (_ []byte, err error) {
	dir, err := os.MkdirTemp("", "imvault-migrated-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	path := filepath.Join(dir, "template.db")
	ctx := context.Background()
	database, err := db.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	// db.Open records when analytics began; forget it so each copy's own
	// db.Open records its own time, as for a new database.
	_, err = database.ExecContext(ctx, "DELETE FROM comfy_analytics_meta")
	if err == nil {
		_, err = database.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	}
	if err = errors.Join(err, database.Close()); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}
