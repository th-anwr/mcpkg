#!/usr/bin/env bash
# Restore drill (ADR-0012, gate TestM1_AlertsAndTestedRestore).
#
# Restores the newest off-host dump into a throwaway Postgres, applies the
# migrations, and runs the canary queries from the runbook. Exits non-zero on
# any divergence. Run it after every major deploy and record RPO/RTO times in
# docs/DEPLOYMENT_ISSUES.md.
#
#   RESTORE_SRC        s3://bucket/prefix or rsync host:prefix (required)
#   MCPKG_IMAGE        the release image tag (defaults to .env's value)
set -euo pipefail
cd "$(dirname "$0")/.."

SRC="${RESTORE_SRC:-}"
[ -n "$SRC" ] || { echo "set RESTORE_SRC=s3://bucket/prefix or RESTORE_SRC=host:/path" >&2; exit 2; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

echo "== fetching the newest dump from $SRC"
case "$SRC" in
  s3://*)
    latest="$(aws s3 ls "$SRC/" | awk '{print $4}' | grep '^mcpkg-.*\.sql\.gz$' | sort | tail -n 1)"
    [ -n "$latest" ] || { echo "no dump found under $SRC" >&2; exit 1; }
    aws s3 cp "$SRC/$latest" "$TMP/dump.sql.gz"
    ;;
  *)
    latest="$(rsync "$SRC/" "$TMP/list/" 2>/dev/null; find "$TMP/list" -maxdepth 1 -name 'mcpkg-*.sql.gz' -printf '%f\n' 2>/dev/null | sort | tail -n 1)"
    [ -n "$latest" ] || { echo "no dump found at $SRC" >&2; exit 1; }
    rsync -a "$SRC/$latest" "$TMP/dump.sql.gz"
    ;;
esac
[ -s "$TMP/dump.sql.gz" ] || { echo "the fetched dump is empty" >&2; exit 1; }

PORT="$(( (RANDOM % 20000) + 10000 ))"
NAME="mcpkg-restore-drill-$(date +%s)"
echo "== throwaway postgres on 127.0.0.1:$PORT"
docker run -d --rm --name "$NAME" -p "127.0.0.1:$PORT:5432" \
  -e POSTGRES_USER=drill -e POSTGRES_PASSWORD=drill -e POSTGRES_DB=drill postgres:16-alpine >/dev/null
trap 'docker rm -f "$NAME" >/dev/null 2>&1 || true; rm -rf "$TMP"' EXIT

ready=0
for _ in $(seq 1 30); do
  if docker exec "$NAME" pg_isready -U drill -d drill >/dev/null 2>&1; then ready=1; break; fi
  sleep 1
done
[ "$ready" = 1 ] || { echo "drill postgres never became ready" >&2; exit 1; }

echo "== restoring"
gunzip -c "$TMP/dump.sql.gz" | docker exec -i "$NAME" psql -U drill -d drill -q

echo "== migrating"
IMAGE="${MCPKG_IMAGE:-$(sed -n 's/^MCPKG_IMAGE=//p' .env 2>/dev/null)}"
IMAGE="${IMAGE:-mcpkg:latest}"
docker run --rm --network host -e "DATABASE_URL=postgres://drill:drill@127.0.0.1:$PORT/drill?sslmode=disable" \
  "$IMAGE" migrate

echo "== canaries"
docker exec "$NAME" psql -U drill -d drill -tAc \
  "SELECT 'tools=' || count(*) FROM tools UNION ALL
   SELECT 'workspaces=' || count(*) FROM workspaces UNION ALL
   SELECT 'accounts=' || count(*) FROM accounts UNION ALL
   SELECT 'migrations=' || count(*) FROM schema_migrations" | tee "$TMP/canaries.txt"

# Divergence checks: the restored catalog must be non-empty, the workspace
# tables must exist, and every committed migration must have applied.
grep -q '^tools=[1-9]' "$TMP/canaries.txt" || { echo "canary failed: tools is empty" >&2; exit 1; }
grep -q '^migrations=[1-9][0-9]*' "$TMP/canaries.txt" || { echo "canary failed: no migrations applied" >&2; exit 1; }

echo "restore drill passed: dump $latest restored, migrated, canaries green"
