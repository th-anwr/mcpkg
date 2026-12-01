# ADR-0004: Gateway call path, first version

**Status:** accepted 2026-12-02. The owner delegated these choices.
**Code:** `internal/gateway`, `internal/custody`, `internal/egress`, `internal/console/calls.go`, migration 007

## Decisions

1. **Endpoint.** `<site>/mcp/<gateway public id>`, served as stateless Streamable HTTP with JSON responses, using the official Go MCP SDK (v1.9.0). Each request gets a server holding exactly the caller's allowed tools. Separate gateway hosts come later.

2. **How AI clients authenticate.** Each member creates gateway tokens (`mcpkg_gw_…`) in the console.
   - A token works for one gateway only. Only its hash is stored. It lasts 90 days by default and can be revoked.
   - Every request re-checks the token, the workspace's plan and the member's current access to the gateway.
   - A token is a possession credential (invariant 3): usage rows record the token as well as the member who created it.
   - MCP OAuth, which claude.ai web and phone need, comes next.

3. **Custody, first provider (`ServerKey`).** Credentials are sealed with AES-256-GCM under `CUSTODY_KEY`.
   - The seal is bound to workspace, connection, version, kind and header, so a sealed blob can't be swapped between connections or replayed after a change.
   - This protects credentials at rest (database, backups) only. It does **not** protect them from the server's operator.
   - The enclave and KMS provider (ADR-0002 step d) must replace it before mcpkg claims more.

4. **Egress.** The guard checks every connection at dial time, after DNS. It refuses private, loopback, link-local (including cloud metadata), CGNAT, NAT64 and reserved addresses. It uses no proxy and follows at most 3 https redirects. The credential header goes only to the connection's own host.

5. **Ledger.** An `invocations` row is written as `admitted` before dispatch, then updated to `dispatched` and finally `succeeded`, `failed` or `unknown`.
   - An `unknown` outcome is never retried automatically.
   - Calls the broker denies are recorded as `denied`.
   - Arguments and results are never stored.
   - `est_tokens` is (request + response bytes) / 4: an estimate, never a bill.

6. **Tool identity.** Tools are exposed as `c<connection id>__<tool>`, which stays stable when a connection is renamed (G06). Descriptions start with `[connection name]`. Upstream input schemas pass through only when they are JSON object schemas.

7. **Approvals.** A tool whose grant requires approval stays hidden and is never dispatched until the approval flow exists.

8. **Credential kinds.** `bearer` (sent as `Authorization: Bearer`), a custom `header`, or `none` for servers that need no credential.

## Known gaps

- MCP OAuth for clients.
- Reusing upstream sessions: each call currently opens one.
- Per-workspace rate limits and quotas.
- Streaming (SSE) responses; proxying resources and prompts.
- Using `policy_epoch` to invalidate caches.
- Argument constraints on grants (C03).
- The dashboard UI.
