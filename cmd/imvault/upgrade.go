// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/airencracken/comfylib/autobackup"

	"imvault/internal/config"
	"imvault/internal/db"
	"imvault/internal/instance"
)

// openLive opens the live database. An older one is backed up before it is
// upgraded, whichever command is the first to open it.
func openLive(ctx context.Context, cfg *config.Config) (*sql.DB, error) {
	return openUpgrading(ctx, cfg, false)
}

func openUpgrading(ctx context.Context, cfg *config.Config, withoutBackup bool) (*sql.DB, error) {
	return db.OpenLive(ctx, cfg.DBPath, autobackup.Upgrade{
		Directory: filepath.Join(cfg.DataDir, "backups"), Version: buildVersion(),
		Command: "imvault upgrade-database --without-backup", WithoutBackup: withoutBackup, Logger: slog.Default(),
	})
}

// upgradeDatabase does what starting the server does to an older database,
// then exits. It is the only way to skip the backup, so that never outlasts
// one upgrade.
func upgradeDatabase(args []string, out io.Writer) (err error) {
	flags := commandFlags("upgrade-database", out)
	withoutBackup := flags.Bool("without-backup", false, "upgrade even though no backup can be made")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: imvault upgrade-database [--without-backup]")
	}
	if err := refuseRootMaintenance("upgrade-database"); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if _, err := os.Stat(cfg.DBPath); err != nil {
		return fmt.Errorf("open existing database: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	lock, err := instance.Acquire(cfg.DBPath, true)
	if err != nil {
		return err
	}
	defer closeInto(&err, lock)
	database, err := openUpgrading(ctx, cfg, *withoutBackup)
	if err != nil {
		return err
	}
	if err := database.Close(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "The database is ready for Imvault %s.\n", buildVersion())
	return err
}
