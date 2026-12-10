#!/usr/bin/env bash
# Nightly Postgres backup. Keep these: the AWS free plan closes the account when
# credits run out or after 6 months, and backups make moving hosts a 10-minute job.
#
#   ./scripts/backup.sh                  # local file in ./backups
#   S3_BUCKET=my-bucket ./scripts/backup.sh
#   BACKUP_KEEP=5 ./scripts/backup.sh    # local copies to keep (default 3)
# cron:  15 3 * * *  cd /opt/mcpkg && ./scripts/backup.sh >> /var/log/mcpkg-backup.log 2>&1
#
# Settings come from the environment, else from .env (cron loads no env file):
#   BACKUP_KEEP           local copies to keep (3)
#   S3_BUCKET             copy each dump to s3://S3_BUCKET/mcpkg/, or
#   BACKUP_S3_URL         copy it to this s3:// URI
#   BACKUP_RSYNC_HOST     a second provider, as rsync's HOST:PATH. Each dump goes
#                         to HOST:PATH/mcpkg/ encrypted with age (H5); create
#                         that directory once.
#   BACKUP_AGE_RECIPIENT  the age public key (age1...) for that copy. Its private
#                         key stays off the servers; restore-drill.sh takes it.
#
# The local copies share the database's disk, and a full disk stops Postgres (N43).
# So few copies are kept, the dump is skipped when the disk can't hold twice the
# last one, and a partial or empty dump is never kept.
#
# Each dump ends with "-- mcpkg-manifest" comment lines: the row count of every
# table, the policies, the grants and the roles they name, recorded at dump
# time (scripts/dump-manifest.awk). restore-drill.sh checks restores against
# them (H4).
set -euo pipefail
cd "$(dirname "$0")/.."

# envval KEY: KEY from the environment, else its last value in .env.
envval() {
  local v="${!1:-}"
  if [ -z "$v" ] && [ -f .env ]; then
    v="$(sed -n "s/^$1=//p" .env | tail -n 1 | tr -d '\r')"
    case "$v" in
      \"*\") v="${v#\"}"; v="${v%\"}" ;;
      \'*\') v="${v#\'}"; v="${v%\'}" ;;
    esac
  fi
  printf '%s' "$v"
}

KEEP="$(envval BACKUP_KEEP)"
KEEP="${KEEP:-3}"
S3_BUCKET="$(envval S3_BUCKET)"
S3_URL="$(envval BACKUP_S3_URL)"
RSYNC_HOST="$(envval BACKUP_RSYNC_HOST)"
AGE_RECIPIENT="$(envval BACKUP_AGE_RECIPIENT)"
mkdir -p backups

LAST="$(find backups -name 'mcpkg-*.sql.gz' -type f -size +0 | sort | tail -n 1)"
if [ -n "$LAST" ]; then
  NEED=$(( $(wc -c < "$LAST") * 2 ))
  # The encrypted copy for the second provider sits next to the dump while it's sent.
  [ -z "$RSYNC_HOST" ] || NEED=$(( NEED + $(wc -c < "$LAST") ))
  FREE=$(( $(df -Pk backups | awk 'NR == 2 {print $4}') * 1024 ))
  if [ "$FREE" -lt "$NEED" ]; then
    echo "backup skipped: $(( FREE >> 20 )) MB free, needs $(( NEED >> 20 )) MB" >&2
    exit 1
  fi
fi

FILE="backups/mcpkg-$(date -u +%Y%m%dT%H%M%SZ).sql.gz"
trap 'rm -f "$FILE" "$FILE.manifest"' ERR
docker compose -f deploy/docker-compose.yml --env-file .env exec -T db pg_dump -U mcpkg -d mcpkg --no-owner | gzip -9 > "$FILE"
[ -s "$FILE" ] || { echo "backup failed: $FILE is empty" >&2; false; }
# H4: record what the dump holds, as a second gzip member, so plain
# "gunzip -c | psql" restores still work.
gunzip -c "$FILE" | awk -f scripts/dump-manifest.awk | LC_ALL=C sort | sed 's/^/-- mcpkg-manifest /' > "$FILE.manifest"
grep -q '^-- mcpkg-manifest rows ' "$FILE.manifest" || { echo "backup failed: $FILE holds no tables" >&2; false; }
gzip -9 -c "$FILE.manifest" >> "$FILE"
rm -f "$FILE.manifest"
trap - ERR
echo "wrote $FILE ($(du -h "$FILE" | cut -f1))"

# Keep the newest $KEEP local backups, before the copies below can fail; empty
# files left by older versions of this script go too.
find backups -name 'mcpkg-*.sql.gz' -type f -empty -delete
find backups -name 'mcpkg-*.sql.gz' -type f | sort | head -n -"$KEEP" | xargs -r rm -f

if [ -n "$S3_URL" ]; then
  aws s3 cp "$FILE" "$S3_URL/$(basename "$FILE")" --storage-class STANDARD_IA
elif [ -n "$S3_BUCKET" ]; then
  aws s3 cp "$FILE" "s3://$S3_BUCKET/mcpkg/$(basename "$FILE")" --storage-class STANDARD_IA
fi

# ADR-0012, H5: the second provider only ever holds the dump encrypted with age.
if [ -n "$RSYNC_HOST" ]; then
  if [ -z "$AGE_RECIPIENT" ]; then
    echo "backup: BACKUP_RSYNC_HOST is set but BACKUP_AGE_RECIPIENT isn't, so nothing went to the second provider: it never gets an unencrypted copy" >&2
    exit 1
  fi
  command -v age >/dev/null || { echo "backup: install age (apt-get install age) to encrypt the second-provider copy" >&2; exit 1; }
  ENC="$FILE.age"
  trap 'rm -f "$ENC"' EXIT
  age -r "$AGE_RECIPIENT" -o "$ENC" "$FILE"
  rsync -a "$ENC" "$RSYNC_HOST/mcpkg/$(basename "$ENC")"
  rm -f "$ENC"
fi

# Record the backup age for scripts/alerts.sh, once every copy is made.
date +%s > backups/last-backup.ts
# Restore into the same database server (its roles exist there):
#   gunzip -c FILE | docker compose -f deploy/docker-compose.yml --env-file .env exec -T db psql -U mcpkg -d mcpkg -v ON_ERROR_STOP=1
# Anywhere else, use scripts/restore-drill.sh: it creates the roles first.
