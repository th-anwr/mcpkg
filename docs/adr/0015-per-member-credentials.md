# ADR-0015: Per-member credentials never fall back to the shared one

**Status:** accepted
**Date:** 2026-12-09

## Context

M4 (handoff 5.2 and 2) adds account selection per connection: a workspace
connection can be `shared` (one provider account for everyone the policy
allows) or `per_member` (every member uses their own provider account). The
hard requirement is that a member without their own credential is refused —
the provider must never receive the shared credential on their behalf.

## Decision

- `connections.credential_mode` is a checked column, default `'shared'`, so
  every existing row keeps its shared behavior.
- `member_credentials` stores one envelope-v2 sealed credential per
  (connection, principal), tenant-scoped with RLS, with composite foreign
  keys to `connections` and `principals`. Member credentials are envelope v2
  only — they are sealed by the broker's key service with the subject
  `member:<principal_id>`, and there is no v1 member format.
- The gateway refuses a `per_member` call when the caller has no member
  credential, recording the invocation as denied with reason
  `member_connect_required`, before any upstream effect. The shared
  credential is never a fallback: the broker opens either the shared row or
  the member row, never one in place of the other.
- The console gains `PATCH .../connections/{connection}` for the mode and
  `PUT`/`DELETE .../member-credential` for a member's own credential.
  Switching modes keeps the shared credential stored; switching back restores
  it.

## Consequences

- Provider OAuth sign-in per member (upstream.Kind connections) is not built
  yet: per-member static credentials (bearer/header) work; per-member OAuth
  provider tokens stay on the shared path until that PR. The no-fallback
  guarantee still holds for OAuth connections because the refusal happens
  before any dispatch.
- Tool discovery for a member without a credential lists the connection's
  tools with the shared credential, so the member sees what they could use;
  no tool is ever invoked with it — every call is refused with
  `member_connect_required` before dispatch.
- A member credential exists only in envelope v2, so member credentials
  require the key service (BROKER_KEY_MASTER in dev, managed KMS in
  production).
