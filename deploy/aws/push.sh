#!/usr/bin/env bash
# Copy this repo + .env to an instance and (re)start it. No GitHub repo needed.
# Run in AWS CloudShell from the repo root. Safe to re-run after code changes.
#
#   ./deploy/aws/push.sh core [ip]      # ip defaults to the recorded core box
#   ./deploy/aws/push.sh worker <ip>    # worker gets DATABASE_URL pointed at the core's private IP
set -euo pipefail
# shellcheck source=deploy/aws/lib.sh
. "$(dirname "$0")/lib.sh"

ROLE="${1:?usage: push.sh core|worker [ip]}"
HOST="${2:-}"
cd "$REPO_ROOT"
[ -f .env ] || die ".env not found in $REPO_ROOT (run ./scripts/make-env.sh first)"

# Deploy gate (docs/BENCH_GATE.md): only commits whose CI passed on GitHub.
require_green_ci
require_lf_scripts
IMG="$(env_value .env MCPKG_IMAGE || true)"
if [ -n "$IMG" ] && [ -n "${GATE_SHA:-}" ] && [ "${IMG##*:}" != "$GATE_SHA" ] && [ "${IMG##*:}" != "sha-${GATE_SHA:0:12}" ]; then
  log "warning: .env runs image tag ${IMG##*:} but GATE_SHA is $GATE_SHA (set MCPKG_IMAGE, MCPKG_PROXY_IMAGE, SANDBOX_IMAGE to the same tag)"
fi

if [ "$ROLE" = "core" ] && [ -z "$HOST" ]; then
  load_core
  HOST="$CORE_PUBLIC_IP"
fi
[ -n "$HOST" ] || die "usage: push.sh $ROLE <public-ip>"

SG_ID=$(ensure_sg)
allow_ssh_from_me "$SG_ID"
wait_ssh "$HOST"

# Per-role .env: copy, then adjust.
ENV_TMP="$(mktemp)"
trap 'rm -f "$ENV_TMP"' EXIT
cp .env "$ENV_TMP"
case "$ROLE" in
  core)
    if [ "$(env_value "$ENV_TMP" SITE_URL)" = "auto" ]; then
      env_set "$ENV_TMP" SITE_URL "http://$HOST"
      log "SITE_URL set to http://$HOST (change it in .env when your domain is ready)"
    fi
    ;;
  worker)
    load_core
    DBURL="$(env_value "$ENV_TMP" DATABASE_URL)"
    env_set "$ENV_TMP" DATABASE_URL "${DBURL/@db:5432/@$CORE_PRIVATE_IP:5432}"
    env_set "$ENV_TMP" WORKER_ID "worker-${HOST//./-}"
    ;;
  *) die "usage: push.sh core|worker [ip]" ;;
esac

log "uploading code to $HOST:/opt/mcpkg"
if git rev-parse --git-dir >/dev/null 2>&1; then
  # Tracked files plus new files git does not ignore. Ignored and git-excluded
  # local files (.env, bin/, backups/, private notes in ops/, worktrees in .wt/)
  # stay on this machine (N32). --ignore-failed-read skips tracked files that
  # were deleted but not committed (only possible with GATE_OVERRIDE).
  pack() { git ls-files -z --cached --others --exclude-standard | tar --null -T - --ignore-failed-read -czf -; }
else
  pack() { tar --exclude=./.env --exclude=./.env.owner --exclude=./.git --exclude=./bin --exclude=./backups -czf - .; }
fi
pack | ssh "${SSH_OPTS[@]}" "ubuntu@$HOST" 'sudo mkdir -p /opt/mcpkg && sudo tar -xzf - -C /opt/mcpkg'
scp "${SSH_OPTS[@]}" -q "$ENV_TMP" "ubuntu@$HOST:/tmp/mcpkg.env"
ssh "${SSH_OPTS[@]}" "ubuntu@$HOST" 'sudo install -m 600 /tmp/mcpkg.env /opt/mcpkg/.env && rm -f /tmp/mcpkg.env'
# H1: the owner's database credentials go to the core only, never to workers.
if [ "$ROLE" = "core" ] && [ -f .env.owner ]; then
  scp "${SSH_OPTS[@]}" -q .env.owner "ubuntu@$HOST:/tmp/mcpkg.env.owner"
  ssh "${SSH_OPTS[@]}" "ubuntu@$HOST" 'sudo install -m 600 /tmp/mcpkg.env.owner /opt/mcpkg/.env.owner && rm -f /tmp/mcpkg.env.owner'
fi

log "bootstrapping $ROLE on $HOST (first run builds images: ~5-10 min)"
ssh "${SSH_OPTS[@]}" "ubuntu@$HOST" "sudo ROLE=$ROLE bash /opt/mcpkg/deploy/aws/bootstrap.sh"

# H1 deploy check: owner credentials must reach no app container. Until the
# roll-out creates .env.owner on the core, this only warns (step 1 deploys
# with the old .env); afterwards it fails. The exec uses the same compose
# arguments as bootstrap.sh.
case "$ROLE" in
  core)   NO_OWNER_SVC=web ;;
  worker) NO_OWNER_SVC=worker-heavy ;;
esac
PROBE_HOST="$HOST"
[ "$ROLE" = "worker" ] && PROBE_HOST="$CORE_PUBLIC_IP"
COMPOSE_ARGS="-f /opt/mcpkg/deploy/docker-compose.yml --env-file /opt/mcpkg/.env"
if [ "$ROLE" = "core" ] && ssh "${SSH_OPTS[@]}" "ubuntu@$HOST" "test -f /opt/mcpkg/.env.owner"; then
  COMPOSE_ARGS="$COMPOSE_ARGS --env-file /opt/mcpkg/.env.owner"
fi
# Workers run worker-heavy under the heavy profile, as bootstrap.sh does.
if [ "$ROLE" = "worker" ]; then
  COMPOSE_ARGS="$COMPOSE_ARGS --profile heavy"
fi
ENFORCE=0
ssh "${SSH_OPTS[@]}" "ubuntu@$PROBE_HOST" "test -f /opt/mcpkg/.env.owner" && ENFORCE=1
ENV_OK=1
if ENV_OUT="$(ssh "${SSH_OPTS[@]}" "ubuntu@$HOST" "sudo docker compose $COMPOSE_ARGS exec -T $NO_OWNER_SVC env" 2>/dev/null)"; then
  :
else
  ENV_OUT=""
  ENV_OK=0
fi
if [ "$ENV_OK" != "1" ]; then
  if [ "$ENFORCE" = "1" ]; then
    die "couldn't read the environment of $NO_OWNER_SVC on $HOST"
  fi
  log "warning: couldn't read the environment of $NO_OWNER_SVC on $HOST (roll-out step 1: .env.owner not on the core yet)"
else
  # Variable names only: the values are the owner's credentials, and this
  # output ends up in terminals and logs.
  LEAK="$(printf '%s\n' "$ENV_OUT" | grep -oE '^(POSTGRES_PASSWORD|MIGRATOR_DATABASE_URL)=' | tr -d '=' | sort -u | paste -sd ' ' - || true)"
  if [ -n "$LEAK" ]; then
    if [ "$ENFORCE" = "1" ]; then
      die "owner database credentials leaked into $NO_OWNER_SVC on $HOST: $LEAK"
    fi
    log "warning: $NO_OWNER_SVC on $HOST still holds owner credentials ($LEAK); finish roll-out step 4"
  else
    log "deploy check: no owner credentials in $NO_OWNER_SVC on $HOST"
  fi
fi

if [ "$ROLE" = "core" ]; then
  echo
  echo "Site:   $(env_value "$ENV_TMP" SITE_URL)"
  echo "Health: curl -fsS http://$HOST/healthz"
  echo "Status: ./deploy/aws/ssh.sh core sudo /opt/mcpkg/scripts/status.sh   (discovery starts by itself)"
fi
