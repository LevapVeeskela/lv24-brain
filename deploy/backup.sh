#!/bin/sh
# LV24 Brain Postgres backup with a restore check: example for a Docker host.
#
# Run from the deploy/ directory, for example nightly from cron:
#   15 2 * * * cd /opt/lv24-brain/deploy && ./backup.sh /var/backups/lv24-brain >>/var/log/lv24-brain-backup.log 2>&1
# or from a systemd timer with WorkingDirectory=/opt/lv24-brain/deploy.
#
# What it does:
#   1. pg_dump -Fc of the brain database while the server runs;
#   2. copies the dump out of the container into BACKUP_DIR (mode 0600);
#   3. restore check: restores the dump into a scratch database of its own
#      (a unique name per run) inside the postgres container and compares it
#      with the dump's table of contents and with the live row counts of the
#      core tables;
#   4. removes dumps older than KEEP_DAYS (default 14).
# The scratch database and the temporary dump files are removed on every
# exit, also after a failure. It never writes to the live database. Backups
# hold private brain data: keep BACKUP_DIR outside the Docker volumes and
# encrypted or off the host.
set -eu
umask 077

BACKUP_DIR=${1:?usage: backup.sh BACKUP_DIR}
KEEP_DAYS=${KEEP_DAYS:-14}
ENV_FILE=${ENV_FILE:-.env}
stamp=$(date -u +%Y%m%dT%H%M%SZ)
SCRATCH_DB="brain_check_${stamp}_$$"
DUMP_IN_CONTAINER="/tmp/brain-${stamp}-$$.dump"
# Core tables whose row counts must survive the restore. Rows written between
# the dump and the count may differ on a busy server; the live count is taken
# first and the restored one may not be larger.
CORE_TABLES="users projects notes decisions attempts handoffs revisions"

compose() {
    docker compose --env-file "$ENV_FILE" -f docker-compose.yml "$@"
}

psql_value() {
    compose exec -T postgres psql -U brain -d "$1" -Atc "$2"
}

cleanup() {
    compose exec -T postgres dropdb -U brain --if-exists "$SCRATCH_DB" >/dev/null 2>&1 || true
    compose exec -T postgres rm -f "$DUMP_IN_CONTAINER" >/dev/null 2>&1 || true
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP

mkdir -p "$BACKUP_DIR"
target="$BACKUP_DIR/brain-$stamp.dump"

# Live row counts first, then the dump.
live_counts=""
for table in $CORE_TABLES; do
    live_counts="$live_counts $table=$(psql_value brain "SELECT count(*) FROM $table")"
done
compose exec -T postgres pg_dump -U brain -d brain -Fc -f "$DUMP_IN_CONTAINER"
compose cp "postgres:$DUMP_IN_CONTAINER" "$target"
chmod 600 "$target"

# Restore check into the scratch database.
compose exec -T postgres createdb -U brain "$SCRATCH_DB"
compose exec -T postgres pg_restore -U brain -d "$SCRATCH_DB" --no-owner --exit-on-error "$DUMP_IN_CONTAINER"
listed=$(compose exec -T postgres pg_restore --list "$DUMP_IN_CONTAINER" | grep -c ' TABLE DATA ' || true)
restored=$(psql_value "$SCRATCH_DB" "SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'")
if [ "$listed" -eq 0 ] || [ "$restored" -lt "$listed" ]; then
    echo "backup $target: restore check failed ($restored tables restored, $listed with data in the dump)" >&2
    exit 1
fi
for pair in $live_counts; do
    table=${pair%%=*}
    live=${pair#*=}
    copy=$(psql_value "$SCRATCH_DB" "SELECT count(*) FROM $table")
    if [ "$copy" -lt "$live" ]; then
        echo "backup $target: restore check failed ($table has $copy rows, live had $live)" >&2
        exit 1
    fi
done
echo "backup $target: restore check passed ($restored tables;$live_counts)"

find "$BACKUP_DIR" -name 'brain-*.dump' -type f -mtime +"$KEEP_DAYS" -exec rm -f {} +
