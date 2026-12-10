# ADR-0011: Durable audit events and a transactional outbox

**Status:** accepted (M1, interfaces only — implementation follows in a separate PR)
**Date:** 2026-12-09
**Applies to:** handoff 11/14 (audit), review S7, gate `TestM1_DurableAuditAndOutbox` (new)

## Context

Mutation, admission and sharing currently commit their data changes but leave
no security audit trail; `invocations` covers calls only. The handoff makes
durable audit recording P0 before expanding shared execution, with audit and
outbox rows committed in the same transaction as the change they describe.

## Decision

1. **`audit_events`** — append-mostly table for security/configuration events:
   `id bigserial`, `event_id text NOT NULL UNIQUE` (caller-supplied
   idempotency key, server-generated when absent), `at timestamptz NOT NULL`,
   `actor_kind text` (account/principal/service/system), `actor_id bigint`,
   `account_id bigint` (the acting human, kept separate from service
   principals), `workspace_id bigint NULL`, `gateway_id bigint NULL`,
   `owner_account_id bigint NULL`, `action text NOT NULL`, `decision text`,
   `stage text` (admitted/dispatched/...), `outcome text`, `error_class text`,
   `payload jsonb NOT NULL DEFAULT '{}'` (allowlisted metadata only — never
   tokens, DEKs, script bodies, tool arguments or results), `policy_version
   bigint`, `schema_version bigint`, `request_id text`, `trace_id text`.
2. **`outbox`** — delivery records for external consumers:
   `id bigserial`, `event_id text NOT NULL REFERENCES audit_events(event_id)`,
   `topic text NOT NULL`, `payload jsonb NOT NULL`, `dedupe_key text UNIQUE`,
   `attempts int NOT NULL DEFAULT 0`, `next_attempt_at timestamptz NOT NULL`,
   `delivered_at timestamptz`, `locked_by text`, `locked_until timestamptz`.
3. **Writes.** Permission/credential-mode/grant changes, admission and
   dispatch-intent commits write their audit and outbox rows **in the same
   transaction** as the change; if that write fails, the operation fails
   (dispatch intent persists before any provider effect). Exporters may lag;
   events may not be discarded.
4. **Access** (migrations 014 and 021, H3):
   - **Writes.** The runtime roles append audit rows only through the
     `mcpkg_audit_append(...)` SECURITY DEFINER helper. Neither `mcpkg_app`
     nor `mcpkg_tenant` has INSERT, UPDATE or DELETE on `audit_events`.
   - **Reads.** `audit_events` is row-secured. A workspace scope
     (`mcpkg_tenant` with `mcpkg.workspace_id` set) reads only that
     workspace's rows. Platform events (`workspace_id` NULL) and reads with
     no scope return nothing. An auditor sees authorized metadata, and staff
     gets a separate view later.
   - **Outbox.** The outbox has no `workspace_id`, so neither runtime role
     can read it. The writers keep INSERT. Only `mcpkg_outbox_relay` reads
     it and updates the delivery columns. The relay isn't built yet (M4). It
     will log in as its own role, granted `mcpkg_outbox_relay`, never as
     `mcpkg_app`.
5. **Actor attribution.** Every event records the actual actor (human
   account, service principal or system job) and, for service calls, the
   creator separately. The gateway owner is never substituted for the caller.

## Consequences

- The M1 gate checks the schema and the append/deny contract (no UPDATE/DELETE
  for the runtime role, event_id uniqueness, workspace filterability); the
  implementation PR adds the emitter seams at the named call sites and tests
  that admission + audit + outbox commit together.
- Retention follows the handoff defaults (customer audit 90 days, jobs 14 days
  for terminal unreferenced rows) — implemented with the same migration,
  configurable.

## Status (M4)

Retention is built (migration 024):

- The scheduler's housekeeping pass, every 10 minutes, calls
  `mcpkg_audit_prune` as `mcpkg_app`. It deletes audit events older than
  `AUDIT_RETENTION_DAYS` (default 90), oldest first, in batches of 5,000, at
  most 100 batches a pass.
- The helper never deletes an event younger than 90 days, whatever it's asked,
  so the runtime role still can't erase recent history. That role still has
  no UPDATE or DELETE on `audit_events`.
- An event's outbox rows go with it, delivered or not. No relay reads the
  outbox yet; once one does, a relay that's down for longer than the
  retention loses those deliveries.
- Jobs: the same pass deletes done jobs after 7 days and dead jobs after 30
  (`queue.Cleanup`), not the 14 days above.
- The disk alert is in `scripts/alerts.sh`: 80% of the root filesystem.

Gate: `TestM1_AuditAndOutboxRowsExpire`.
