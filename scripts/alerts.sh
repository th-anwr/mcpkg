#!/usr/bin/env bash
# External alerts (ADR-0012; gates TestM1_AlertsAndTestedRestore and
# TestM1_AlertsAreExternalAndRecover).
#
# Runs from cron on the core box, and exits non-zero while any check fails, so
# a deploy can refuse a degraded box. A failing check is sent to ALERT_URL
# when it starts failing, again every ALERT_REPEAT_HOURS while it keeps
# failing, and once more ("resolved") when it passes again.
#
# This script can't report the core's own death. So every run in which all
# checks pass pings ALERT_HEARTBEAT_URL, a dead-man switch (healthchecks.io,
# Better Stack, Cronitor, ...) that alerts when the pings stop: when the core
# is down, or this script stopped running. Give it a 10-minute period and a
# 20-minute grace.
#
# Settings come from the environment, else from .env (cron loads no env file):
#   ALERT_HEARTBEAT_URL  the dead-man switch's ping URL (required)
#   ALERT_URL            where alerts go: an HTTPS endpoint that takes a JSON POST
#   ALERT_TOKEN          optional Bearer token sent with each alert
#   ALERT_REPEAT_HOURS   re-send a still-failing alert after this many hours (6)
#   ALERT_QUEUE_STAGES   comma-separated job stages whose workers are meant to
#                        run (health,enrich,render: the core's light worker).
#                        Add security,smoke while heavy workers run.
#   DOMAIN               the site: the health probe is https://DOMAIN/healthz
#   SITE_URL             the probe's base URL when DOMAIN is a bare port (:80)
#   STATE_DIR            where alert state is kept (/var/lib/mcpkg)
#
# cron:  */10 * * * *  root  cd /opt/mcpkg && ./scripts/alerts.sh >> /var/log/mcpkg-alerts.log 2>&1
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1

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

ALERT_URL="$(envval ALERT_URL)"
ALERT_TOKEN="$(envval ALERT_TOKEN)"
HEARTBEAT_URL="$(envval ALERT_HEARTBEAT_URL)"
REPEAT_HOURS="$(envval ALERT_REPEAT_HOURS)"
REPEAT_HOURS="${REPEAT_HOURS:-6}"
QUEUE_STAGES="$(envval ALERT_QUEUE_STAGES)"
QUEUE_STAGES="${QUEUE_STAGES:-health,enrich,render}"
DOMAIN="$(envval DOMAIN)"
SITE_URL="$(envval SITE_URL)"
STATE_DIR="$(envval STATE_DIR)"
STATE_DIR="${STATE_DIR:-/var/lib/mcpkg}"
STATE="$STATE_DIR/alerts.state"
if ! mkdir -p "$STATE_DIR" || ! touch "$STATE"; then exit 1; fi

fail=0

# deliver NAME STATUS TEXT: POST one alert to ALERT_URL.
deliver() {
  [ -n "$ALERT_URL" ] || return 0
  local auth=()
  if [ -n "$ALERT_TOKEN" ]; then auth=(-H "Authorization: Bearer $ALERT_TOKEN"); fi
  curl -fsS -m 10 -o /dev/null -X POST "$ALERT_URL" ${auth[@]+"${auth[@]}"} \
    -H "Content-Type: application/json" \
    -d "{\"name\":\"$1\",\"status\":\"$2\",\"text\":\"$3\",\"at\":\"$(date -u +%FT%TZ)\"}" \
    || echo "alert delivery to ALERT_URL failed" >&2
}

# failing NAME TEXT: the check failed. Send it when it starts failing, then
# again every REPEAT_HOURS while it keeps failing.
failing() {
  local now last
  fail=1
  echo "ALERT $1: $2" >&2
  now="$(date +%s)"
  last="$(awk -v n="$1" '$1 == n {print $2}' "$STATE" | tail -n 1)"
  last="${last//[!0-9]/}"
  if [ $(( now - ${last:-0} )) -ge $(( REPEAT_HOURS * 3600 )) ]; then
    { grep -v "^$1 " "$STATE"; printf '%s %s\n' "$1" "$now"; } > "$STATE.tmp"
    mv "$STATE.tmp" "$STATE"
    deliver "$1" firing "$2"
  fi
}

# passing NAME: the check passed. If it was failing, clear it and say so.
passing() {
  if grep -q "^$1 " "$STATE"; then
    grep -v "^$1 " "$STATE" > "$STATE.tmp"
    mv "$STATE.tmp" "$STATE"
    echo "resolved $1" >&2
    deliver "$1" resolved "$1 passes again"
  fi
}

# heartbeat: without the dead-man switch, nothing reports this box going silent.
if [ -n "$HEARTBEAT_URL" ]; then
  passing heartbeat
else
  failing heartbeat "ALERT_HEARTBEAT_URL is not set: nothing outside this box notices if it goes silent"
fi

# healthz: probe the site as users reach it, through DNS, TLS and Caddy.
host="${DOMAIN#*://}"
host="${host%%[ ,/]*}"
host="${host%%:*}"
if [ -n "$host" ]; then
  PROBE="https://$host/healthz"
elif [ -n "$SITE_URL" ] && [ "$SITE_URL" != auto ]; then
  PROBE="${SITE_URL%/}/healthz"
else
  PROBE="http://localhost/healthz"  # Caddy on port 80, for DOMAIN=:80
fi
if curl -fsS -m 10 -o /dev/null "$PROBE"; then
  passing healthz
else
  failing healthz "$PROBE is not answering"
fi

# disk: 80% is the action threshold (N43 burned the box at 100%).
if df -Pk . | awk 'NR == 2 {pct = $5; sub(/%/, "", pct); if (pct + 0 >= 80) exit 1}'; then
  passing disk
else
  failing disk "root filesystem usage is at or above 80%"
fi

# backup: a fresh dump within 26 hours.
if [ -f backups/last-backup.ts ]; then
  last="$(cat backups/last-backup.ts)"
  last="${last//[!0-9]/}"
  if [ $(( $(date +%s) - ${last:-0} )) -gt 93600 ]; then
    failing backup "the newest backup is older than 26 hours"
  else
    passing backup
  fi
else
  failing backup "no backup age marker: backups/last-backup.ts is missing"
fi

dbq() {
  docker compose -f deploy/docker-compose.yml --env-file .env exec -T db \
    psql -U mcpkg -d mcpkg -tAc "$1" 2>/dev/null
}
# dead: jobs that died in the last day. A dead job usually means a poisoned
# stage; older ones stay 30 days for inspection and don't keep this failing.
dead="$(dbq "SELECT count(*) FROM jobs WHERE state = 'dead' AND updated_at > now() - interval '24 hours'")"
if [ -z "$dead" ]; then
  failing db "can't query the database"
else
  passing db
  if [ "$dead" != 0 ]; then
    failing dead_jobs "$dead jobs died in the last 24 hours"
  else
    passing dead_jobs
  fi
  # queue: jobs queued over an hour in stages whose workers are meant to run.
  # The heavy stages wait for spot workers, which are usually off.
  case "$QUEUE_STAGES" in
    *[!a-z0-9_,-]*)
      failing queue "ALERT_QUEUE_STAGES must be job stages separated by commas" ;;
    *)
      stuck="$(dbq "SELECT count(*) FROM jobs WHERE state = 'queued' AND run_after < now() - interval '1 hour' AND stage = ANY (string_to_array('$QUEUE_STAGES', ','))")"
      if [ -z "$stuck" ]; then
        failing db "can't query the database"
      elif [ "$stuck" != 0 ]; then
        failing queue "$stuck jobs in stages $QUEUE_STAGES have been queued for over an hour"
      else
        passing queue
      fi ;;
  esac
fi

# cert: warn at 20 days so renewals have time to recover.
if [ -n "$host" ]; then
  expiry="$(echo | timeout 10 openssl s_client -connect "$host:443" -servername "$host" 2>/dev/null \
    | openssl x509 -noout -enddate 2>/dev/null | cut -d= -f2)"
  if [ -n "$expiry" ]; then
    remaining="$(( ($(date -u -d "$expiry" +%s) - $(date -u +%s)) / 86400 ))"
    if [ "$remaining" -le 20 ]; then
      failing cert "TLS certificate for $host expires in $remaining days"
    else
      passing cert
    fi
  fi
fi

# The dead-man switch: a ping only when everything passed. Silence alerts.
if [ "$fail" = 0 ]; then
  curl -fsS -m 10 -o /dev/null "$HEARTBEAT_URL" || echo "heartbeat ping to ALERT_HEARTBEAT_URL failed" >&2
fi
exit "$fail"
