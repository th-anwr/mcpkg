# ADR-0012: External alerts and a tested restore

**Status:** accepted (M1, scripts and runbook only — implementation follows in a separate PR)
**Date:** 2026-12-09
**Applies to:** handoff 12/14 (operations), review S10/S11, gate `TestM1_AlertsAndTestedRestore` (new)

## Context

The incident history (disk full for 42 hours, AWS account suspension) shows a
single point of failure: the host itself delivered no outage signal, and the
only off-AWS backup copy was from the first hour. The handoff requires
externally delivered availability/storage/backup-age alerts and an encrypted
off-host backup whose restore is actually exercised.

## Decision

1. **`scripts/alerts.sh`** — runs on a schedule (host cron/systemd timer)
   *and* can be invoked by the deploy scripts after a failed health check. It
   sends one message per alert transition to an external destination
   configured by environment (`ALERT_URL` — any HTTP endpoint the owner
   controls, e.g. healthchecks.io or an email gateway; `ALERT_TOKEN`
   optional). Checks, each with a threshold: `/healthz` reachability, disk
   usage ≥ 80%, oldest backup age, queue age (oldest queued job), certificate
   expiry ≤ 20 days, dead-job count. Failures of the alert delivery itself are
   logged loudly and retried with backoff. The script exits non-zero when any
   alert fires, so a deploy can refuse to proceed on a degraded box.
2. **`scripts/backup.sh`** (extends the existing nightly dump): streams the
   dump off-host (`BACKUP_S3_URL` via the AWS CLI, or `BACKUP_RSYNC_HOST` for
   a second provider) before deleting local copies; skips cleanly on low disk
   and reports it as an alert condition instead of silently dropping the copy.
3. **`scripts/restore-drill.sh`** — restores the newest off-host dump into a
   throwaway Postgres, runs the migrations, and checks the canary queries from
   the runbook; exits non-zero if anything diverges. It is the RPO/RTO
   evidence source; the owner runs it and records the times in
   `docs/DEPLOYMENT_ISSUES.md` (proposed targets stay RPO 24h / RTO 60m until
   a drill passes).
4. **Runbook entries** in `docs/DEPLOYMENT_ISSUES.md`: disk full, certificate
   failure, database restore, key rotation, rollback — with a named operator,
   containment step, user-visible status and recovery criterion each.

## Consequences

- The M1 gate checks that the three scripts exist and contain the required
  checks/destinations (file-based, like the Caddy gate); actual delivery and
  restore drills are runbook exercises the owner performs and records — a CI
  test cannot reach the production host.
- No paid service is provisioned: `ALERT_URL` and the backup destination are
  owner-supplied endpoints.
