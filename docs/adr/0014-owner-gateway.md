# ADR-0014: One canonical owner gateway per account

**Status:** accepted
**Date:** 2026-12-09

## Context

M3 (handoff 5.3 and 7) requires one canonical gateway per owner account that
spans that owner's workspaces, provisioned idempotently under a race, with its
own OAuth resource at `/mcp/owner/{public_id}`. The legacy `gateways` table
keeps its workspace-scoped meaning; workspace gateway tokens must never open
the owner gateway.

## Decision

- New tables: `owner_gateways` (unique `owner_account_id` and `public_id`,
  account-scoped, no tenant policy — read only through SECURITY DEFINER
  helpers), `gateway_workspaces` (the attachments; key
  `(owner_gateway_id, workspace_id)`), `owner_gateway_connections` (explicit
  attachments per connection, keyed with the workspace). The last two follow
  the tenant role's row security.
- `POST /api/v1/me/owner-gateway` provisions through the SECURITY DEFINER
  `mcpkg_owner_gateway_provision`: upsert on the unique owner key (idempotent
  under a race) and attach every workspace the account owns, in one
  transaction. It returns 201 on creation and 200 afterwards.
- The owner gateway is its own OAuth resource, like the catalogue (ADR-0013):
  codes and tokens carry `resource='owner'` plus `owner_gateway_id`, no
  workspace binding. Only the owner account may consent.
- `/mcp/owner/{public_id}` authenticates only owner-gateway OAuth access
  tokens bound to exactly that gateway (`mcpkg_owner_access_token`); workspace
  gateway tokens are not OAuth rows and are refused. Each call is decided in
  the owning workspace, anchored at its default shared gateway, as the owner
  principal — the same policy code as every other call.
- Public ids use a distinct `own_` prefix so they can never collide with
  workspace gateway ids (`gw_`).

## Consequences

- The legacy `gateways` table gains no unique owner constraint; its meaning is
  unchanged.
- Owner-gateway tokens cannot be replayed against workspace gateways (the
  gateway helper joins workspace rows) or vice versa.
- Attribution: owner-gateway calls record the deciding workspace's default
  shared gateway in `invocations`, which is the gateway whose policy answered.
