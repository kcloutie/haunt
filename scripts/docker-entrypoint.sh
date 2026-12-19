#!/bin/sh
# Runs as root (see Dockerfile) because a Fly volume mounts root-owned, which
# would make the first SQLite open fail to create haunt.db-wal. Hand /data to the
# service user, then drop privileges. exec keeps haunt as PID 1 so Fly's SIGTERM
# reaches it and the server shuts down gracefully.
set -eu

chown haunt:haunt /data
chmod 700 /data

exec su-exec haunt:haunt haunt "$@"
