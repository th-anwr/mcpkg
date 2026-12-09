#!/usr/bin/env bash
# Nightly Postgres backup. Keep these: the AWS free plan closes the account when
# credits run out or after 6 months, and backups make moving hosts a 10-minute job.
#
#   ./scripts/backup.sh                  # local file in ./backups
#   S3_BUCKET=my-bucket ./scripts/backup.sh
#   BACKUP_KEEP=5 ./scripts/backup.sh    # local copies to keep (default 3)
# cron:  15 3 * * *  cd /opt/mcpkg && ./scripts/backup.sh >> /var/log/mcpkg-backup.log 2>&1
#
# The local copies share the database's disk, and a full disk stops Postgres (N43).
# So few copies are kept, the dump is skipped when the disk can't hold twice the
# last one, and a partial or empty dump is never kept.
set -euo pipefail
cd "$(dirname "$0")/.."
KEEP="${BACKUP_KEEP:-3}"
mkdir -p backups

LAST="$(find backups -name 'mcpkg-*.sql.gz' -type f -size +0 | sort | tail -n 1)"
if [ -n "$LAST" ]; then
  NEED=$(( $(wc -c < "$LAST") * 2 ))
  FREE=$(( $(df -Pk backups | awk 'NR == 2 {print $4}') * 1024 ))
  if [ "$FREE" -lt "$NEED" ]; then
    echo "backup skipped: $(( FREE >> 20 )) MB free, needs $(( NEED >> 20 )) MB (twice the last dump)" >&2
    exit 1
  fi
fi

FILE="backups/mcpkg-$(date -u +%Y%m%dT%H%M%SZ).sql.gz"
trap 'rm -f "$FILE"' ERR
docker compose -f deploy/docker-compose.yml --env-file .env exec -T db pg_dump -U mcpkg -d mcpkg --no-owner | gzip -9 > "$FILE"
[ -s "$FILE" ] || { echo "backup failed: $FILE is empty" >&2; false; }
trap - ERR
echo "wrote $FILE ($(du -h "$FILE" | cut -f1))"
if [ -n "${S3_BUCKET:-}" ] || [ -n "${BACKUP_S3_URL:-}" ]; then
  if [ -n "${BACKUP_S3_URL:-}" ]; then
    aws s3 cp "$FILE" "$BACKUP_S3_URL/$(basename "$FILE")" --storage-class STANDARD_IA
  else
    aws s3 cp "$FILE" "s3://$S3_BUCKET/mcpkg/$(basename "$FILE")" --storage-class STANDARD_IA
  fi
fi
# ADR-0012: a second-provider copy via rsync, when configured.
if [ -n "${BACKUP_RSYNC_HOST:-}" ]; then
  rsync -a "$FILE" "$BACKUP_RSYNC_HOST/mcpkg/$(basename "$FILE")"
fi
# Record the backup age for scripts/alerts.sh.
date +%s > backups/last-backup.ts
# Keep the newest $KEEP local backups; empty files left by older versions of this script go too.
find backups -name 'mcpkg-*.sql.gz' -type f -empty -delete
find backups -name 'mcpkg-*.sql.gz' -type f | sort | head -n -"$KEEP" | xargs -r rm -f
# restore: gunzip -c FILE | docker compose -f deploy/docker-compose.yml --env-file .env exec -T db psql -U mcpkg -d mcpkg
