#!/usr/bin/env bash
# Restore drill (ADR-0012; gates TestM1_AlertsAndTestedRestore and
# TestM1_RestoreDrillCatchesABrokenRestore).
#
# Restores the newest off-host dump into a throwaway Postgres, checks the dump
# and then the restored database against the manifest backup.sh recorded at
# dump time, and applies the migrations. Exits non-zero on any divergence.
# Run it after every major deploy, and record how long it took (RTO) and the
# dump's age (RPO) in docs/DEPLOYMENT_ISSUES.md.
#
# Run it off the core: on a machine with Docker and access to the backups,
# but not the one that runs the mcpkg database. A restore needs several times
# the dump's size on disk, and a full disk stops Postgres (N43).
#
#   RESTORE_SRC           s3://bucket/prefix, or HOST:PATH for the
#                         second-provider copy (required)
#   RESTORE_AGE_IDENTITY  the age private key file, for encrypted (.age) dumps
#   MCPKG_IMAGE           the release image that runs the migrations
#                         (default: MCPKG_IMAGE from .env)
set -euo pipefail
cd "$(dirname "$0")/.."
SECONDS=0

die() { echo "restore drill: $*" >&2; exit 1; }

SRC="${RESTORE_SRC:-}"
[ -n "$SRC" ] || { echo "set RESTORE_SRC=s3://bucket/prefix or RESTORE_SRC=host:/path" >&2; exit 2; }
SRC="${SRC%/}"
IMAGE="${MCPKG_IMAGE:-}"
[ -n "$IMAGE" ] || IMAGE="$(sed -n 's/^MCPKG_IMAGE=//p' .env 2>/dev/null | tail -n 1 | tr -d '\r')"
[ -n "$IMAGE" ] || { echo "set MCPKG_IMAGE to the release image: it runs the migrations" >&2; exit 2; }
PG_IMAGE="postgres:16-alpine"  # deploy/docker-compose.yml's db image

# H4: not on the core, which runs the compose db service.
core="$(docker ps -q --filter label=com.docker.compose.service=db)" || die "can't reach Docker"
[ -z "$core" ] || die "this machine runs a compose db service, so it may be the mcpkg core. Run the drill on another machine: a restore can fill the disk, and a full disk stops Postgres (N43)."

TMP="$(mktemp -d)"
NAME="mcpkg-restore-drill-$$-$(date +%s)"
trap 'docker rm -f -v "$NAME" >/dev/null 2>&1 || true; rm -rf "$TMP"' EXIT

# free_bytes: the free space where the dump and the database go, whichever is less.
free_bytes() {
  local root kb
  root="$(docker info --format '{{.DockerRootDir}}' 2>/dev/null || true)"
  kb="$( { df -Pk "$TMP" ${root:+"$root"} 2>/dev/null || true; } | awk 'NR > 1 && $4 ~ /^[0-9]+$/ {print $4}' | sort -n | head -n 1)"
  [ -n "$kb" ] || die "can't read the free disk space"
  echo $(( kb * 1024 ))
}
# human BYTES: BYTES in MB, or in KB when small.
human() {
  if [ "$1" -ge 10485760 ]; then echo "$(( $1 >> 20 )) MB"; else echo "$(( $1 >> 10 )) KB"; fi
}
# need BYTES WHAT: refuse to go on with less than 3x BYTES free (H4).
need() {
  local free
  free="$(free_bytes)"
  if [ "$free" -lt $(( $1 * 3 )) ]; then
    die "$(human "$free") free, but the $2 needs 3x its $(human "$1"). Free some space or use a bigger disk."
  fi
}

echo "== finding the newest dump in $SRC"
case "$SRC" in
  s3://*)
    listing="$(aws s3 ls "$SRC/")" || die "can't list $SRC"
    listing="$(printf '%s\n' "$listing" | awk '{print $3, $4}')" ;;
  *)
    # H4: list the directory; don't download every dump to read their names.
    listing="$(rsync --list-only "$SRC/")" || die "can't list $SRC"
    listing="$(printf '%s\n' "$listing" | awk '{gsub(/[,.]/, "", $2); print $2, $5}')" ;;
esac
latest="$(printf '%s\n' "$listing" | awk '$2 ~ /^mcpkg-[0-9]+T[0-9]+Z\.sql\.gz(\.age)?$/' | LC_ALL=C sort -k2 | tail -n 1)"
[ -n "$latest" ] || die "no dump found in $SRC"
size="${latest%% *}"
latest="${latest#* }"
case "$latest" in
  *.age) [ -n "${RESTORE_AGE_IDENTITY:-}" ] || die "$latest is encrypted: set RESTORE_AGE_IDENTITY to the age private key file" ;;
esac
need "$size" "download of $latest"

echo "== fetching $latest"
case "$SRC" in
  s3://*) aws s3 cp --only-show-errors "$SRC/$latest" "$TMP/$latest" ;;
  *) rsync -a "$SRC/$latest" "$TMP/$latest" ;;
esac
DUMP="$TMP/dump.sql.gz"
case "$latest" in
  *.age)
    age -d -i "$RESTORE_AGE_IDENTITY" -o "$DUMP" "$TMP/$latest" || die "can't decrypt $latest with RESTORE_AGE_IDENTITY"
    rm -f "$TMP/$latest" ;;
  *) mv "$TMP/$latest" "$DUMP" ;;
esac
bytes="$(gunzip -c "$DUMP" | wc -c)" || die "$latest is not a complete gzip file"
bytes="${bytes//[!0-9]/}"
need "$bytes" "restore of $latest"

echo "== checking the dump against the manifest recorded at dump time"
gunzip -c "$DUMP" | awk -v mode=recorded -f scripts/dump-manifest.awk | LC_ALL=C sort > "$TMP/recorded"
[ -s "$TMP/recorded" ] || die "$latest has no manifest. backup.sh records one since H4: run scripts/backup.sh on the core, then this drill again."
gunzip -c "$DUMP" | awk -f scripts/dump-manifest.awk | LC_ALL=C sort > "$TMP/dumped"
if ! cmp -s "$TMP/recorded" "$TMP/dumped"; then
  diff "$TMP/recorded" "$TMP/dumped" >&2 || true
  die "$latest doesn't hold what backup.sh recorded (< recorded at dump time, > in the file)"
fi
grep -q '^rows public\.tools [1-9]' "$TMP/recorded" || die "the dump's catalogue (tools) is empty"
grep -q '^rows public\.schema_migrations [1-9]' "$TMP/recorded" || die "the dump has no applied migrations"

echo "== throwaway postgres ($PG_IMAGE)"
PW="$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
docker run -d --rm --name "$NAME" -e POSTGRES_USER=mcpkg -e POSTGRES_PASSWORD="$PW" -e POSTGRES_DB=mcpkg "$PG_IMAGE" >/dev/null
ready=0
for _ in $(seq 1 60); do
  # Over TCP: the image's first, temporary server listens only on its socket.
  if docker exec "$NAME" pg_isready -h 127.0.0.1 -U mcpkg -d mcpkg >/dev/null 2>&1; then ready=1; break; fi
  sleep 1
done
[ "$ready" = 1 ] || die "the throwaway postgres never became ready"

echo "== creating the roles the dump names"
while read -r kind role; do
  [ "$kind" = role ] || continue
  case "$role" in
    [a-z_]*) ;;
    *) die "the manifest names role '$role'; the drill only creates plain lowercase role names" ;;
  esac
  case "$role" in
    *[!a-z0-9_]*) die "the manifest names role '$role'; the drill only creates plain lowercase role names" ;;
  esac
  docker exec "$NAME" psql -U mcpkg -d mcpkg -q -v ON_ERROR_STOP=1 \
    -c "DO \$\$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '$role') THEN CREATE ROLE $role NOLOGIN; END IF; END \$\$;" >/dev/null
done < "$TMP/recorded"

echo "== restoring (psql stops at the first error)"
if ! gunzip -c "$DUMP" | docker exec -i "$NAME" psql -U mcpkg -d mcpkg -q -v ON_ERROR_STOP=1 >/dev/null; then
  die "the restore of $latest failed (psql's error is above)"
fi

echo "== checking the restored database against the manifest"
docker exec "$NAME" pg_dump -U mcpkg -d mcpkg --no-owner | awk -f scripts/dump-manifest.awk | LC_ALL=C sort > "$TMP/restored" \
  || die "can't dump the restored database"
if ! cmp -s "$TMP/recorded" "$TMP/restored"; then
  diff "$TMP/recorded" "$TMP/restored" >&2 || true
  die "the restored database differs from the dump (< recorded at dump time, > restored)"
fi

echo "== migrating with $IMAGE"
docker run --rm --network "container:$NAME" \
  -e "DATABASE_URL=postgres://mcpkg:$PW@127.0.0.1:5432/mcpkg?sslmode=disable" "$IMAGE" migrate \
  || die "the migrations failed on the restored database"

tables="$(grep -c '^rows ' "$TMP/recorded")"
rows="$(awk '$1 == "rows" {n += $3} END {print n + 0}' "$TMP/recorded")"
policies="$(awk '$1 == "policies" {print $2}' "$TMP/recorded")"
echo "restore drill passed in ${SECONDS}s: $latest restored and migrated; its $tables tables, $rows rows and $policies policies match what backup.sh recorded"
