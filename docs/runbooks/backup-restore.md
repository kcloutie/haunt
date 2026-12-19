# Runbook: Backup and restore (SQLite on Fly.io)

The production database is a single SQLite file at `/data/haunt.db` on the
`haunt_data` volume. Two layers of protection: consistent snapshots pulled
offsite, plus Fly volume snapshots.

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
fly ssh sftp get -a haunt "/data/offsite-${STAMP}.db" "./backups/offsite-${STAMP}.db"
fly ssh console -a haunt -C "rm /data/offsite-${STAMP}.db"
```

`backups/` is gitignored. Copy snapshots to a second location (object storage,
another machine) so losing the Fly volume does not mean losing history.

Schedule: weekly is plenty for a cottage guestbook; automate later with a cron
job that runs the same three commands.

## Volume snapshots (Fly-side)

```bash
fly volumes snapshot create haunt_data -a haunt   # if enabled for the org
fly volumes list -a haunt                          # note volume id first
```

Volume snapshots guard against operator error (bad migration, accidental
delete) without any app cooperation.

## Restore

Restore means replacing `/data/haunt.db` with a copy of a snapshot. The server
must be stopped while the file is swapped, so schedule a maintenance window;
downtime is about a minute.

```bash
# 1. Stop the machine (keeps the volume)
fly machine stop $(fly machines list -a haunt | awk 'NR==2 {print $1}')

# 2. Upload the snapshot as the new database
fly ssh sftp put -a haunt --remote-dir /data "./backups/offsite-YYYY-MM-DD.db"
fly machine start $(fly machines list -a haunt | awk 'NR==2 {print $1}')
```

Wait for the machine to boot, then inside it move the file over the live
database and restart once more:

```bash
fly ssh console -a haunt -C \
  "sh -c 'mv /data/offsite-YYYY-MM-DD.db /data/haunt.db && kill 1'"
```

PID 1 is the server (the entrypoint `exec`s it), so `kill 1` triggers a clean
SIGTERM shutdown and Fly restarts the machine with the restored file. Verify:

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
