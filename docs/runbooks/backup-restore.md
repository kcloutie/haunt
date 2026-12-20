# Runbook: Backup and restore (SQLite on Fly.io)

The production database is a single SQLite file at `/data/haunt.db` on the
`sqlite_data` volume (the name `fly.toml` mounts). Two layers of protection:
consistent snapshots pulled offsite, plus Fly volume snapshots.

## Snapshot the live database

`haunt backup` uses SQLite `VACUUM INTO`, which is consistent even while the
server writes. The destination file must not exist yet (collisions fail loudly).

On the deployed machine, run it through `fly ssh console` with a loopback
address: the backup subcommand forces dev mode, and dev mode refuses to bind a
non-loopback address.

```bash
STAMP=$(date +%Y-%m-%d)
fly ssh console -a haunt -C \
  "sh -c 'HAUNT_ADDR=127.0.0.1:8080 /usr/local/bin/haunt backup --to /data/offsite-${STAMP}.db'"
```

Pull the snapshot off the volume (the 1 GB volume is not a backup target) and
remove it from `/data`:

```bash
mkdir -p ./backups   # sftp get does not create the local directory
fly ssh sftp get -a haunt "/data/offsite-${STAMP}.db" "./backups/offsite-${STAMP}.db"
fly ssh console -a haunt -C "rm /data/offsite-${STAMP}.db"
```

`backups/` is gitignored. Copy snapshots to a second location (object storage,
another machine) so losing the Fly volume does not mean losing history.

Schedule: weekly is plenty for a cottage guestbook; automate later with a cron
job that runs the same three commands.

## Volume snapshots (Fly-side)

```bash
fly volumes list -a haunt                          # note the volume id first
fly volumes snapshot create <volume-id> -a haunt   # takes a volume id, not a name; if enabled for the org
```

Volume snapshots guard against operator error (bad migration, accidental
delete) without any app cooperation.

## Restore

Restore means replacing `/data/haunt.db` with a copy of an offsite snapshot.
No process may hold the database open during the swap: SQLite runs in WAL mode,
and a stale `haunt.db-wal` replayed onto a restored file corrupts it. A volume
mounts on only one machine at a time and stopping does not release the
attachment, so the swap runs on a throwaway machine after the app machine is
destroyed (the volume itself survives). Schedule a maintenance window; downtime
is a few minutes.

```bash
# 1. Upload the snapshot while the app still runs (a new file is harmless).
#    Destination is the second positional argument; put never overwrites.
fly ssh sftp put -a haunt "./backups/offsite-YYYY-MM-DD.db" /data/offsite-YYYY-MM-DD.db

# 2. Note the machine and volume ids, then stop and destroy the app machine.
#    Destroying releases the volume's attachment; the volume itself persists.
fly machines list -a haunt
fly volumes list -a haunt
fly machine stop <machine-id>
fly machine destroy -a haunt <machine-id>

# 3. Mount the volume on a throwaway machine, swap the file, and drop the
#    stale WAL/SHM sidecars as a unit. --shell implies --rm: it self-destructs.
#    The command goes through --command; -c is --config, not a shortcut for it.
fly machine run -a haunt --region iad --shell --rm -v <volume-id>:/data \
  --command 'mv /data/offsite-YYYY-MM-DD.db /data/haunt.db && rm -f /data/haunt.db-wal /data/haunt.db-shm' \
  ubuntu:latest

# 4. Recreate the app machine; fly.toml re-mounts the existing sqlite_data volume
fly deploy --remote-only -a haunt
```

Verify:

```bash
curl -fsS https://hammerlehaunt.com/healthz
fly ssh console -a haunt -C \
  "sh -c 'HAUNT_ADDR=127.0.0.1:8080 /usr/local/bin/haunt version'"
```

Migrations run automatically on open; restoring an older snapshot onto newer
migration code is safe only while migrations stay append-only (repo rule).

## Local development databases

Locally, back up with the same command against any file:

```bash
bin/haunt backup --db ./haunt.db --to /tmp/haunt-$(date +%s).db
```

Never copy a live `haunt.db` with `cp` while the server runs; WAL mode makes
plain copies inconsistent. Always go through `VACUUM INTO`.
