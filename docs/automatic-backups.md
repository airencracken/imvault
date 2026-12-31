# Automatic backups

The running server makes a verified, compressed backup every 24 hours. You do
not need cron or a timer. The first attempt runs one minute after startup; later
ones count from the last successful backup, across restarts. A failed attempt
retries after 15 minutes, except as described under [warnings](#warnings).

Backups go to `backups/` inside the data directory. Each snapshot directory holds
`manifest.json` and `snapshot.tar.zst` if `zstd` is on the service's `PATH`,
otherwise `snapshot.tar.gz`. If zstd is installed but fails, the backup reports
the error instead of falling back to gzip.

## Limits and scheduling

Set these in `/etc/conf.d/imvault` (OpenRC) or `/etc/imvault/imvault.env`
(systemd), then restart:

```sh
IMVAULT_BACKUP_INTERVAL="24h"
IMVAULT_BACKUP_KEEP="7"
IMVAULT_BACKUP_MAX_BYTES="10737418240"
IMVAULT_BACKUP_COPY_MAX_BYTES="5368709120"
```

- `IMVAULT_BACKUP_INTERVAL`: 1 hour to 365 days; `0` turns automatic backups off.
- `IMVAULT_BACKUP_KEEP`: 1 to 30 copies, default 7.
- `IMVAULT_BACKUP_MAX_BYTES`: total compressed archives kept, default 10 GiB.
- `IMVAULT_BACKUP_COPY_MAX_BYTES`: one uncompressed snapshot, default 5 GiB.
  Raise it if your collection is larger. It does not limit your library.

Old copies are removed by count and total size, but the newest snapshot is
always kept. A snapshot too large for the archive cap is rejected and nothing is
deleted. Manual backups and other apps' backups are never touched. A failed
backup leaves no snapshot and removes nothing.

While a backup runs, leave free space for one uncompressed snapshot plus its
archive.

Owners see status, destination, limits, the last success, the last error and
the next attempt on the instance settings page. Errors also go to the service
log. Backups are never served over the web. Service configuration and external
credentials are not included.

## Before an upgrade

When a new version of Imvault has to change the database, it first makes a
verified backup of the database as it was. This happens even when automatic
backups are off. Nothing is changed until that backup is complete. New instances,
and versions that do not change the database, make none.

It holds the database only. An upgrade does not change photos, clips or
`secret.key`, so they are not copied, and a large library does not need room for
a second one.

The backup is in the `backups` directory, under a name such as
`imvault-before-0.40.0-from-0.39.0-20270110T090000.000000000Z-123`. The first one
says `from-schema-046` instead, because older versions did not write down which
one ran. Imvault keeps the newest two. When an upgrade fails and is tried again,
it also keeps the first backup from before that upgrade began. Daily backups never
push these out, and the limits above do not apply to them.

Large databases take a while. Imvault does not answer until the backup and the
upgrade are done, and its log says what it is doing.

If the backup cannot be made, Imvault leaves the database alone, stops and says
why. Most often the disk is full: the backup needs room for an uncompressed copy
of the database, then for its archive as well. Free some space and start Imvault
again. To upgrade without a backup, stop the service and run this once:

```sh
sudo imvault upgrade-database --without-backup
```

With Docker Compose:

```sh
docker compose stop imvault
docker compose run --rm imvault upgrade-database --without-backup
docker compose up -d
```

It applies to that one run. The next upgrade makes a backup again.

This backup is on the same disk as the database. It helps when an upgrade goes
wrong, but not when the disk fails, so keep copies of your backups on another
machine too.

### Go back to the version before

`imvault restore` needs a backup with photos and refuses this one. Put the
database back by hand:

1. Stop the service and install the older version, without starting it.
2. Move `imvault.db`, `imvault.db-wal` and `imvault.db-shm` out of the data
   directory. The last two may not be there. Keep them until you have checked the
   result.
3. Unpack `imvault.db` from the backup into the data directory, as the service
   account. For a `.zst` archive this needs `zstd`:

   ```sh
   sudo -u imvault tar -xf /var/lib/imvault/backups/imvault-before-VERSION/snapshot.tar.zst -C /var/lib/imvault
   ```

4. Start the older version.

If you set `IMVAULT_DB`, put the file there instead. Anything uploaded since the
upgrade will not be listed, and photos deleted since then will be listed without
their files.

## Warnings

If backups stop, owners see a warning on **Recent**, the gallery and the admin page, with the reason
and the setting to change on the instance settings page. A single failure
that passes on the next try does not cause one. A full disk or a size limit
does so at once, and is tried again at the next scheduled backup or a minute
after a restart. Setting the interval to `0` turns off backups and the warning.

A collection whose photos and clips cannot fit under
`IMVAULT_BACKUP_COPY_MAX_BYTES` is refused before anything is copied. The warning
then says how much space it needs.

## Recovery

Copy completed snapshot directories to another machine and keep them private;
they contain passwords and private media. Local copies share the live disk's
fate.

Use the Comfylib rehearsal command with an automatic backup directory. For
an unpacked manual backup, you can also run the native command directly.

```sh
comfy-rehearse-restore --app imvault --backup /private/backups/SNAPSHOT
imvault rehearse-restore --input /private/imvault-backup
```

The rehearsal verifies the media, migrates the recovered database and checks
its inventory and encrypted settings in a disposable local directory. Use
`--scratch-dir` to put the temporary media on a filesystem with room for it.

The [manual backup command and timers](operations.md#backups-and-restore-drills)
keep working alongside this. To use only one, disable the timer or cron job, or
set `IMVAULT_BACKUP_INTERVAL=0`. These limits apply only to automatic backups.
