# ADR-0010: KMS envelope encryption and the credential broker boundary

**Status:** accepted (M1, interfaces only — implementation follows in a separate PR)
**Date:** 2026-12-09
**Applies to:** handoff 7.2/7.8/7.12, review S2, gates `TestM1_KMSEnvelopeAndBroker` (new) and the custody/broker unit tests

## Context

Verified today: credentials are sealed with AES-256-GCM under one server key
(`CUSTODY_KEY`), bound to workspace, connection, version, kind and header
(`internal/custody`, format `mcpkg-credential/v1`). Only the gateway call path,
`internal/upstream` and the console provider sign-in open them. A database copy
is protected only as long as the one key stays separate from it, and the
runtime role that can decrypt is the whole web process.

## Decision

1. **Envelope v2, per credential subject.** Each `(connection, credential
   subject, profile)` gets its own random 256-bit DEK per key version. The
   credential bundle is AES-256-GCM encrypted with a fresh nonce per revision;
   the AAD is a JSON object binding: `envelope_version=2`, workspace,
   connection, profile, `credential_mode` (shared/per-member once M4 lands),
   credential subject, `kind`, normalized `header_name`, `custody_mode`,
   `key_version`, `credential_revision`. The DEK is wrapped (AES-KW-style or
   the KMS `Encrypt` operation) and stored beside the envelope with explicit
   wrap metadata (`wrap_version`, `wrapped_dek`, `wrap_key_ref`).
2. **Storage.** Additive columns on `connection_credentials` (and later
   `member_credentials`): `envelope_version TEXT NOT NULL DEFAULT 'v1'`,
   `wrapped_dek BYTEA`, `wrap_key_ref TEXT NOT NULL DEFAULT ''`,
   `wrap_version INT NOT NULL DEFAULT 0`, `key_version INT NOT NULL DEFAULT 0`,
   `credential_revision INT NOT NULL DEFAULT 1`. Existing v1 rows keep working
   through the exact legacy decoder; an unknown format or failed unwrap fails
   closed — never retry with the old server key as a fallback (7.12).
3. **Key service seam.** A narrow interface
   `KeyService{ Wrap(ctx, dek, context) (wrapped, ref); Unwrap(ctx, wrapped, ref, context) (dek) }`
   with two implementations: the managed KMS adapter (production; requires the
   owner-provisioned key and workload identity — no paid service is created by
   this PR) and an explicitly labelled dev-only fake. `CUSTODY_KEY` remains
   legacy migration input only; it is removed from routine config once
   migration inventory and restore tests pass.
4. **Broker boundary.** New package `internal/broker` owns decrypt-and-apply:
   `BeginConnection`, `CompleteConnection`, `Invoke(invocation_id,
   bound_tool_call)`, `Refresh`, `Revoke`, `Status`. The gateway and the
   console provider sign-in stop opening credentials themselves and call the
   broker; there is no `getDecryptedCredential` surface. Managed DEKs live in
   broker memory for at most five minutes, keyed by subject/version, and
   authority is rechecked per call. A separate broker process/role and the
   owner-unlocked release path stay explicit later milestones (M1 ships the
   centralization and the managed seam; process isolation is labelled
   trusted-monolith until it exists).
5. **Migration.** Bounded batches, compare-and-swap on
   `credential_revision`, canary verify per batch, no plaintext logging;
   refresh serialized per credential subject.

## Consequences

- A read-only database copy exposes ciphertext and wrapped DEKs only; usable
  keys require the key authority (KMS) or an owner release. Live web-process
  compromise still sees plaintext while in use — no host-blindness claim.
- The acceptance gate for M1 checks the storage contract (columns, defaults,
  legacy-row openability); the v2 crypto, wrap context and no-fallback rules
  are covered by custody/broker unit tests in the implementation PR.
- Deploy steps (KMS key ARN, workload identity) go in the implementation PR
  description; the dev fake is rejected in production configuration.

## Status (H2)

What is built, and what isn't yet:

- **Writes go through the broker.** The console seals shared credentials with
  `broker.SealCredential`: envelope v2 when a key service is configured, and
  v1 under `CUSTODY_KEY` otherwise. Member credentials are v2 only, through
  the broker's key service. Existing v1 rows keep opening through the legacy
  decoder, and become v2 the next time their credential is set. The batch
  migration in decision 5 isn't built.
- **The broker is still in-process.** `internal/broker` is a package inside
  the web process, not a separate process or database role. It centralizes
  decryption, but a compromise of the web process still reaches the key
  service. The isolated broker stays a later milestone.
- **OAuth tokens bypass the broker.** The `upstream` package seals and opens
  OAuth provider tokens with `CUSTODY_KEY` (v1), in both the console and the
  gateway.
- **The KMS adapter** is `internal/custody/awskms`, and it is off until
  `KMS_KEY_ID` is set. It wraps each DEK with KMS `Encrypt` and unwraps it
  with `Decrypt`, pinned to the configured key. The encryption context is
  `mcpkg-binding`, the SHA-256 of the envelope's binding, so KMS refuses to
  unwrap a DEK under any other binding, and CloudTrail never sees the
  binding itself. Startup wraps and unwraps a test DEK, and stops if that
  fails. `KMS_KEY_ID` and `BROKER_KEY_MASTER` can't both be set.

Deploy steps, for the owner (mcpkg creates no AWS resources):

1. Create a symmetric encryption KMS key in the core box's region. Set
   `KMS_KEY_ID` to its ARN, which names the region. With an alias instead,
   also set `AWS_REGION`.
2. Give the web process AWS credentials allowed only `kms:Encrypt` and
   `kms:Decrypt` on that key. `deploy/aws/launch.sh` attaches no instance
   role and sets `HttpPutResponseHopLimit=1`, so today no container reaches
   the instance metadata service.
   - The simplest way is to attach a role to the core box only, and raise
     that box's hop limit to 2.
   - Any container on the core box that can reach the metadata service could
     then use the role. Keep the role's policy to this one key, and check
     first which containers run there.
   - Don't put AWS access keys in `.env`: `push.sh` copies it to every box,
     workers included.
3. Restart web. New and re-set credentials are then v2.
