# ADR-0009: Restricted runtime database roles

**Status:** accepted (M1)
**Date:** 2026-12-09
**Applies to:** handoff 5.1, review S1, gate `TestM1_RuntimeRoleIsRestricted`

## Context

The web, scheduler and worker processes logged in to Postgres as `mcpkg`, the
database owner and a superuser. Workspace queries switched to `mcpkg_tenant`
inside scoped transactions (`SET LOCAL ROLE`), which restricts an active
transaction — but the connection's base identity can `RESET ROLE`, regain
superuser privileges, and any query outside the wrapper is unrestricted. The
row-level security installed in migration 006 was therefore bypassable by
design.

## Decision

1. Migrations create a dedicated runtime role, `mcpkg_app` (the name the
   acceptance gate expects): `NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE
   NOBYPASSRLS`. It owns no tables, cannot create objects in `public`, and is
   a member of `mcpkg_tenant` so scoped transactions keep working unchanged.
   Deploy sets the password and `LOGIN` (`ALTER ROLE mcpkg_app LOGIN PASSWORD
   …`); the migration itself stores no secret.
2. The app gets `SELECT/INSERT/UPDATE/DELETE` on all tables and `USAGE,
   SELECT` on all sequences, plus default privileges so later additive
   migrations (run by the owner) keep granting the runtime role. RLS policies
   — not grants — bound the rows of tenant tables.
3. Account-level operations that legitimately run outside a workspace scope
   (sign-in account upsert/session lookup, listing/creating workspaces,
   resolving memberships and invitations, gateway resolution by public id and
   token hash, plan lookups) move behind **SECURITY DEFINER helper functions**
   owned by the migration role. The owner bypasses RLS (no `FORCE` policies
   exist), and the helpers return only the fields their callers need. The
   runtime role can execute them but cannot redefine them.
4. Migration and application use separate connection settings:
   `MIGRATOR_DATABASE_URL` (owner credentials; falls back to `DATABASE_URL`
   for local development) and `DATABASE_URL` (the `mcpkg_app` login). The
   `migrate` service and `serve -migrate` use the migrator URL.

Names match the handoff and the acceptance test; no test change was needed.

## Consequences

- A connection whose base identity is `mcpkg_app` cannot escalate: no
  superuser, no `BYPASSRLS`, no table ownership, no `SET ROLE` to the owner,
  no DDL. `RESET ROLE` or a forgotten wrapper now fails closed instead of
  widening.
- Existing behavior and the `InWorkspace`/`mcpkg_workspace()` pattern are
  retained; the helpers are additive SQL.
- Deployment must set the role password and both database URLs; the steps are
  in the pull-request description and `docs/DEPLOYMENT_ISSUES.md`.
- Tests: the M1 gate plus a new `TestM1_AppRunsAsRuntimeRole` (the whole web
  app booted on an `mcpkg_app` pool: sign-in, workspace creation, invite
  accept, gateway call) prove pooled context works under the role.
