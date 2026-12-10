#!/usr/bin/env bash
# External alerts (ADR-0012, gate TestM1_AlertsAndTestedRestore).
#
# Runs from cron/systemd on the core box, or manually after a failed health
# check. Sends one message per alert *transition* (deduped per
# ALERT_REPEAT_HOURS) to the owner-controlled ALERT_URL. Exits non-zero when
# any alert fires, so a deploy can refuse to proceed on a degraded box.
#
#   ALERT_URL           required; any HTTPS endpoint (healthchecks.io ping,
#                       email gateway, or an ops webhook)
#   ALERT_TOKEN         optional Bearer token sent with each delivery
#   ALERT_REPEAT_HOURS  re-send a still-failing alert after this many hours (6)
#   SITE_URL            the health endpoint to probe (http://localhost:8080)
#   STATE_DIR           dedupe state file location (/var/lib/mcpkg)
#
# cron:  */10 * * * *  cd /opt/mcpkg && ./scripts/alerts.sh
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1

ALERT_URL="${ALERT_URL:-}"
ALERT_TOKEN="${ALERT_TOKEN:-}"
REPEAT_HOURS="${ALERT_REPEAT_HOURS:-6}"
SITE_URL="${SITE_URL:-http://localhost:8080}"
STATE_DIR="${STATE_DIR:-/var/lib/mcpkg}"
STATE="$STATE_DIR/alerts.state"
mkdir -p "$STATE_DIR"

fail=0

# alert NAME MESSAGE: fire when the state changed, and (re)deliver to ALERT_URL.
alert() {
  local name="$1" msg="$2" now last
  now="$(date +%s)"
  last="$(awk -v n="$name" '$1 == n {print $2}' "$STATE" 2>/dev/null | tail -n 1)"
  last="${last:-0}"
  if [ "$(( now - last ))" -ge "$(( REPEAT_HOURS * 3600 ))" ]; then
    fail=1
    # Dedupe first: only reach ALERT_URL when the transition is real.
    grep -v "^$name " "$STATE" > "$STATE.tmp" 2>/dev/null || true
    printf '%s %s\n' "$name" "$now" >> "$STATE.tmp"
    mv "$STATE.tmp" "$STATE"
    if [ -n "$ALERT_URL" ]; then
      if [ -n "$ALERT_TOKEN" ]; then
        curl -fsS -m 10 -X POST "$ALERT_URL" \
          -H "Authorization: Bearer $ALERT_TOKEN" -H "Content-Type: application/json" \
          -d "{\"name\":\"$name\",\"text\":\"$msg\",\"at\":\"$(date -u +%FT%TZ)\"}" \
          || echo "alert delivery to $ALERT_URL failed" >&2
      else
        curl -fsS -m 10 -X POST "$ALERT_URL" -H "Content-Type: application/json" \
          -d "{\"name\":\"$name\",\"text\":\"$msg\",\"at\":\"$(date -u +%FT%TZ)\"}" \
          || echo "alert delivery to $ALERT_URL failed" >&2
      fi
    fi
    echo "ALERT $name: $msg" >&2
  fi
}

# healthz: the site must answer.
if ! curl -fsS -m 5 "$SITE_URL/healthz" >/dev/null 2>&1; then
  alert healthz "healthz at $SITE_URL is not answering"
fi

# disk: 80% is the action threshold (N43 burned the box at 100%).
if df -Pk . | awk 'NR == 2 {pct = $5; sub(/%/, "", pct); if (pct + 0 >= 80) exit 1}'; then :; else
  alert disk "root filesystem usage is at or above 80%"
fi

# backup: a fresh off-host or local dump within 26 hours.
if [ -f backups/last-backup.ts ]; then
  last="$(cat backups/last-backup.ts)"
  now="$(date +%s)"
  if [ "$(( now - last ))" -gt 93600 ]; then
    alert backup "the newest backup is older than 26 hours"
  fi
else
  alert backup "no backup age marker: backups/last-backup.ts is missing"
fi

# queue: queued jobs stuck for over an hour mean a dead worker.
dbq() {
  docker compose -f deploy/docker-compose.yml --env-file .env exec -T db \
    psql -U mcpkg -d mcpkg -tAc "$1" 2>/dev/null || echo -1
}
stuck="$(dbq "SELECT count(*) FROM jobs WHERE state = 'queued' AND run_after < now() - interval '1 hour'")"
if [ "${stuck:-0}" != "0" ] && [ "$stuck" != "-1" ]; then
  alert queue "there are $stuck queued jobs older than one hour"
fi

# dead jobs: a dead letter usually means a poisoned stage.
dead="$(dbq "SELECT count(*) FROM jobs WHERE state = 'dead'")"
if [ "$dead" != "0" ] && [ "$dead" != "-1" ]; then
  alert dead_jobs "there are $dead dead jobs in the queue"
fi

# certificate: warn at 20 days so renewals have time to recover.
if [ -n "${DOMAIN:-}" ] && [ "$DOMAIN" != ":80" ]; then
  host="${DOMAIN%:*}"
  expiry="$(echo | openssl s_client -connect "$host:443" -servername "$host" 2>/dev/null \
    | openssl x509 -noout -enddate 2>/dev/null | cut -d= -f2)"
  if [ -n "$expiry" ]; then
    remaining="$(( ($(date -u -d "$expiry" +%s) - $(date -u +%s)) / 86400 ))"
    if [ "$remaining" -le 20 ]; then
      alert cert "TLS certificate for $host expires in $remaining days"
    fi
  fi
fi

exit "$fail"
