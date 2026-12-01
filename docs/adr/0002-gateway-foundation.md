# ADR-0002: Gateway foundation, build order and repository fit

**Status:** accepted, 2026-12-01.

## Context

The gateway is the paid part of mcpkg. It has workspaces, named shared and personal gateways, connections to remote MCP servers, grants, two credential custody modes (owner-unlocked and managed), an enclave-hosted endpoint, Code Mode and durable usage records. Until now the repository has been the public catalogue only.

Rule from the owner: every call to a **remote** MCP server that is registered with us goes through the gateway, from every client, so it can be counted. **Local** servers on the user's machine never pass through us.

## Decisions

1. **One module, separate packages.** Gateway code lives in this Go module, in its own packages. Catalogue workers never import it.
2. **Package names.** `internal/identity` already parses package and repository identity, so principal verification will live in `internal/authn`. Grant evaluation is `internal/policy`; pricing is `internal/plan` (ADR-0001).
3. **Tenancy in the schema.** Every tenant row carries `workspace_id`. Composite foreign keys on `(workspace_id, id)` make a reference from one workspace to another impossible at the database level. Postgres row-level security, with a dedicated app role, arrives with the first API that serves tenant data.
4. **Grant semantics.**
   - Selecting a connection into a gateway grants nobody anything.
   - Gateway access and connection use are separate grants.
   - An explicit deny that applies wins over every allow.
   - A personal connection is usable only by its owner, and only through the owner's personal gateway.
   - One allow grant must cover a call on its own (its tool and gateway scope). Constraints from different grants are never combined.
   - Auditors can't invoke tools.
5. **Build order (deviation).** The spec starts with enclave proofs, but those need paid AWS hosts. Work that needs no spend comes first, and no production confidentiality claim is made before the proofs pass.

| Step | Work |
|---|---|
| a | Tenancy, gateway objects, grants and plan rules: schema and pure logic, no network (this change) |
| b | Website sign-in and the management API, with row-level security |
| c | One remote connection end to end through a single broker: managed custody, durable admission and usage |
| d | Enclave proofs on a staging host: TLS inside the enclave, attested key release (needs spend approval) |
| e | Owner-unlocked custody, invitations and sharing |
| f | Local adapter: one stdio entry, with registered remote servers reached only through the gateway |
| g | Code Mode, read-only first |
| h | Payments (ADR-0001) |

6. **No mock in production.** Development custody and attestation mocks must be clearly labelled. Production startup refuses them; that check lands together with custody.
