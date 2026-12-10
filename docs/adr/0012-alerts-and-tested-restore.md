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

## Status (H4, H5)

What the scripts do now:

- **Settings come from `.env`.** Cron loads no env file, so `alerts.sh` and
  `backup.sh` read their settings from the environment, and otherwise from
  `.env`. Before this, both ran from cron with no settings at all: no alert
  destination, and no off-host copy.
- **The dead-man switch.** `alerts.sh` runs on the core, so it can't report
  the core's own death. After every run in which all checks pass, it pings
  `ALERT_HEARTBEAT_URL`, and an external monitor alerts when the pings stop.
  A missing `ALERT_HEARTBEAT_URL` counts as a failing check.
- **Exit codes and recovery.** `alerts.sh` exits non-zero while any check
  fails, inside the repeat window too. Each failure is sent once, then every
  `ALERT_REPEAT_HOURS`, and a "resolved" message follows on recovery.
- **What it checks.** It probes `https://$DOMAIN/healthz` (port 8080 isn't
  published on the host).
  - Queued jobs count only in the stages whose workers are meant to run
    (`ALERT_QUEUE_STAGES`, by default the core's light worker).
  - Dead jobs count only if they died in the last 24 hours, since dead jobs
    stay 30 days.
  - A database that can't be queried is a failing check.
- **The second provider gets an encrypted copy.** `backup.sh` encrypts its
  copy with age for `BACKUP_AGE_RECIPIENT`. Without a recipient it sends
  nothing and fails, so the backup-age alert fires.
- **Each dump ends with a manifest.** `backup.sh` appends one, recorded at
  dump time: every table's row count, the sequences, policies and grants, and
  the roles they name. It is stored as SQL comments in a second gzip member,
  so plain `gunzip -c | psql` restores still work.
- **The restore drill checks the restore.** `restore-drill.sh` runs off the
  core, and refuses to run where a compose `db` service runs. It also refuses
  with less than 3x the dump's size free.
  - It lists the second provider with `rsync --list-only`, and fetches and
    decrypts only the newest dump.
  - It checks the dump against its manifest, creates the roles the manifest
    names, and restores with `ON_ERROR_STOP=1`.
  - It dumps the restored database and compares it with the manifest, then
    runs the migrations.
- **The gates.** `TestM1_RestoreDrillCatchesABrokenRestore`,
  `TestM1_SecondProviderBackupIsEncrypted` and
  `TestM1_AlertsAreExternalAndRecover` run the real scripts. Docker, AWS,
  rsync, age and curl are fakes; psql and pg_dump are real, against the test
  database server.

Deploy steps, for the owner:

1. Create a check in a dead-man-switch service, with a 10-minute period and a
   20-minute grace. Put its ping URL in `.env` as `ALERT_HEARTBEAT_URL`, and
   set `ALERT_URL` (and optionally `ALERT_TOKEN`).
2. Install the alerts cron line on the core (`docs/DEPLOY.md`).
3. For the second provider, make an age key pair off the servers
   (`age-keygen -o mcpkg-backup.key`), and keep the private key offline.
   Put its public key in `.env` as `BACKUP_AGE_RECIPIENT`, run
   `apt-get install age` on the core, and create `HOST:PATH/mcpkg/`.
4. Run the drill on a machine with Docker other than the core, for example:
   `RESTORE_SRC=s3://BUCKET/mcpkg MCPKG_IMAGE=ghcr.io/th-anwr/mcpkg:vX.Y.Z ./scripts/restore-drill.sh`.
   Dumps from before this change have no manifest, so run `backup.sh` once
   first.
