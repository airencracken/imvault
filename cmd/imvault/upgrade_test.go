// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"imvault/internal/config"
	"imvault/internal/db"
	"imvault/internal/instance"
)

// olderInstance is an instance with every migration but the last one.
func olderInstance(t *testing.T) *config.Config {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	t.Setenv("IMVAULT_DATA_DIR", dir)
	t.Setenv("IMVAULT_DB", "")
	t.Setenv("IMVAULT_BACKUP_INTERVAL", "0") // Daily backups being off does not turn this one off.
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(t.Context(), cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec("DROP TABLE photo_faces; DROP TABLE photo_sights; DELETE FROM schema_migrations WHERE version LIKE '047_%'"); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func needsUpgrade(t *testing.T, cfg *config.Config) bool {
	t.Helper()
	database, err := db.OpenCurrent(t.Context(), cfg.DBPath)
	if errors.As(err, new(*db.OlderSchemaError)) {
		return true
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	return false
}

func upgradeBackups(t *testing.T, cfg *config.Config) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(cfg.DataDir, "backups", "imvault-before-*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// Whichever command opens the database first, the backup comes first.
func TestEveryCommandBacksUpAnOlderDatabase(t *testing.T) {
	for name, args := range map[string][]string{
		"create-owner":       {"create-owner", "--username", "alex", "--password-stdin"},
		"refresh-metadata":   {"refresh-metadata"},
		"rebuild-thumbnails": {"rebuild-thumbnails"},
		"upgrade-database":   {"upgrade-database"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := olderInstance(t)
			if err := runCommand(args, strings.NewReader("a long enough password\n"), new(bytes.Buffer)); err != nil {
				t.Fatal(err)
			}
			if found := upgradeBackups(t, cfg); len(found) != 1 || needsUpgrade(t, cfg) {
				t.Fatal(found)
			}
		})
	}
}

func TestUpgradeDatabaseCommand(t *testing.T) {
	cfg := olderInstance(t)
	// Something that is not a private directory stands where backups go.
	if err := os.WriteFile(filepath.Join(cfg.DataDir, "backups"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) error {
		return runCommand(append([]string{"upgrade-database"}, args...), nil, new(bytes.Buffer))
	}
	if err := command(); err == nil || !strings.Contains(err.Error(), "the database was not changed") || !strings.Contains(err.Error(), `run "imvault upgrade-database --without-backup" once`) {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"now"}, {"--no-backup"}} {
		if err := command(args...); err == nil {
			t.Fatal("accepted", args)
		}
	}
	server, err := instance.AcquireServer(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := command("--without-backup"); err == nil {
		t.Fatal("upgraded under a running server")
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if !needsUpgrade(t, cfg) {
		t.Fatal("changed by a refused command")
	}
	if err := command("--without-backup"); err != nil {
		t.Fatal(err)
	}
	if needsUpgrade(t, cfg) {
		t.Fatal("not upgraded")
	}
	t.Setenv("IMVAULT_DATA_DIR", filepath.Join(t.TempDir(), "missing"))
	if err := command(); err == nil {
		t.Fatal("upgraded an instance that does not exist")
	}
}
