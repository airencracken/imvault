// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
)

const commandHelp = `Imvault - a photo and clip home for your people

Usage: imvault [COMMAND] [OPTIONS]

Commands:
  version              Print the running build version (also --version).
  sandbox              Start the server confined by Bubblewrap (Linux).
  serve                Start the HTTP server (also the default with no arguments).
  setup                Show the private key for browser setup.
  create-owner         Create an owner account (administrator).
  set-password         Reset a password and revoke sessions and API keys.
  create-admin         Alias for create-owner.
  refresh-metadata     Refresh photo details from the stored originals.
  migrate-storage      Copy and verify objects to IMVAULT_DEST_* storage.
  rebuild-thumbnails   Regenerate previews and video posters.
  backup               Create a verified snapshot with --output or --output-dir.
  restore              Restore --input BACKUP into a new --output DIRECTORY.
  rehearse-restore     Verify --input BACKUP by restoring and migrating a disposable copy.
  upgrade-database     Back up and upgrade an older database, then exit.
  proxy-config         Print a Caddy, nginx, or Apache HTTPS site configuration.
  help [COMMAND]       Show help; COMMAND --help also works.

Server configuration uses environment variables:
  IMVAULT_ADDR           Listen address (default: :8080; use 127.0.0.1:8080 behind a proxy).
  IMVAULT_DATA_DIR       Database and local media directory (default: ./data).
  IMVAULT_BASE_URL       Public origin, for example https://img.example.com.
  IMVAULT_SECURE_COOKIES Automatic with an HTTPS base URL; true requires it elsewhere.
  IMVAULT_HOME_HTTP      true lets Overlook connect without encryption at home; or list names
  IMVAULT_SIGNUP_MODE    open, requests, invite-only (default) or closed.
  IMVAULT_ALLOW_ANONYMOUS_UPLOADS  Allow anonymous uploads (default: false).
  IMVAULT_STORAGE        disk (default) or s3; see docs/storage.md for storage settings.

Native service settings: /etc/conf.d/imvault (OpenRC), /etc/imvault/imvault.env (systemd).
create-owner and create-admin read IMVAULT_DATA_DIR from the service configuration
when the environment does not set it, and run as the service user when started as root.
Root-run backups also read storage and encryption settings from the service.
Other commands use the process environment; pass the service's settings explicitly.
Backups can run while Imvault 0.13 or later is serving; stop older servers first.
Stop the server before restore, migrate-storage, rebuild-thumbnails, or upgrade-database.
Starting a new version backs up an older database, then upgrades it.

Examples:
  IMVAULT_ADDR=127.0.0.1:8080 IMVAULT_DATA_DIR=/var/lib/imvault imvault serve
  imvault create-admin --username alex --password-prompt
  imvault create-admin --username alex --password-stdin < password-file
  imvault proxy-config caddy --domain img.example.com > imvault.Caddyfile
  imvault backup --output /var/backups/imvault/first

Built-in backups: IMVAULT_BACKUP_INTERVAL (24h; 0 disables), IMVAULT_BACKUP_KEEP (7),
IMVAULT_BACKUP_MAX_BYTES (10 GiB), IMVAULT_BACKUP_COPY_MAX_BYTES (5 GiB).
Logs: stdout/stderr; systemd uses journald, OpenRC uses /var/log/imvault.log.
OpenRC installs include /etc/logrotate.d/imvault; schedule logrotate with cron or a timer.
More settings and deployment examples: docs/deployment.md and docs/reverse-proxies.md.`

var commandDescriptions = map[string]string{
	"setup":              "Show the private first-owner setup key and browser address.",
	"create-owner":       "Create a new owner locally. Prompts for the password by default; use --password-stdin or --password-file in scripts. create-admin is an alias.",
	"set-password":       "Replace a password and revoke the account’s sessions, API keys and recovery links.",
	"version":            "Print this binary's build version without opening a database.",
	"sandbox":            "Start the server confined by Bubblewrap. Run as the service user.\nThe data directory must already exist; see docs/sandbox.md.",
	"serve":              "Start the HTTP server using IMVAULT_* environment variables. See imvault --help for defaults.",
	"create-admin":       "Create a new administrator locally. Existing accounts are never changed.\nUse a hidden prompt, or read one password line from stdin. IMVAULT_DATA_DIR comes from the service configuration unless the environment sets it. Run as root, it switches to the service user.",
	"refresh-metadata":   "Refresh photo details from stored originals without changing sharing settings.\nUse the same IMVAULT_DATA_DIR and storage settings as the service.",
	"migrate-storage":    "Copy and verify objects to IMVAULT_DEST_* storage. Stop the server first.\nUse the service's data/storage settings and configure the destination; see docs/storage.md.",
	"rebuild-thumbnails": "Regenerate thumbnails, previews and video posters. Stop the server first.\nUse the service's IMVAULT_DATA_DIR and storage settings; video posters need ffmpeg.",
	"backup":             "Create a verified, self-contained backup in a new directory. Imvault 0.13 or later can stay running.\nChoose --output NEW_DIRECTORY or --output-dir EXISTING_PARENT for dated snapshots, retaining the newest seven.\nUse --keep N with --output-dir to change retention; --keep 0 keeps all. Manual --output backups never rotate.\nStop older servers first.\nUse the service's IMVAULT_DATA_DIR and storage settings, and the Imvault version that last ran the database; backup never migrates it.",
	"upgrade-database":   "Do what starting a new version does to an older database, then exit. Stop the server first.\nIt makes a verified backup of the database before changing it. If that backup cannot be made,\n--without-backup upgrades without one, for this run only. Uses the service's IMVAULT_DATA_DIR.",
	"rehearse-restore":   "Restore, migrate and verify a backup in a disposable local directory.",
	"restore":            "Verify a backup and restore it into a new local data directory.\nStop the server and restore its service configuration separately.",
}

func commandFlags(command string, out io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet("imvault "+command, flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		// Usage cannot return an error, and a terminal that cannot take the
		// help text cannot take an error message either.
		_, _ = fmt.Fprintf(out, "Usage: imvault %s [OPTIONS]\n\n%s\n\n", command, commandDescriptions[command])
		flags.PrintDefaults()
	}
	return flags
}

func serve(args []string, out io.Writer) error {
	flags := commandFlags("serve", out)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected server arguments; use imvault serve --help")
	}
	return run()
}
