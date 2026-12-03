# ADR-0008: Upstream OAuth

**Status:** accepted 2026-12-04. The owner approved building it after simple sharing (ADR-0007).
**Code:** `internal/upstream` (the OAuth client), `internal/console/upstream.go` (sign-in), `internal/gateway` (using and refreshing tokens), migration 012

## Context

Many remote MCP servers (Linear, Notion, Atlassian, Sentry and others) don't take a pasted API key. They follow the MCP authorization spec: an unsigned request gets `401` with `WWW-Authenticate: Bearer resource_metadata=...`, and the client signs in with OAuth 2.1 at the authorization server named there. Until now a workspace could only add servers that take a bearer token, a custom header or nothing.

## Decision

- **An owner or admin signs in once per server, and the workspace uses that sign-in.** The access rules, daily limits and the call ledger stay as they are. A connection's owner can sign in to their own personal server. Sign-in per member is not built yet.
- **Discovery follows the MCP authorization spec (2025-11-25).** mcpkg sends an unsigned `initialize`, reads `resource_metadata` and `scope` from the `401`, and falls back to the well-known protected resource metadata URLs. If the server publishes none, its origin is taken as the authorization server.
  - The metadata's `resource` must have the server's origin and be a prefix of its path.
  - The authorization server's metadata is fetched in the spec's order (OAuth, then OpenID Connect, with path insertion). Its `issuer` must match.
  - Every endpoint must be HTTPS. mcpkg refuses to go on if PKCE `S256` is not listed.
  - Scopes come from the `401` challenge, then the resource's `scopes_supported`.
- **Client registration, in the spec's order:**
  1. A client ID metadata document at `<site>/oauth/upstream/client.json` when the server supports it.
  2. Dynamic client registration (RFC 7591), registering a new client for each sign-in.
  3. A client ID and secret the owner pastes in. These are kept, sealed, so signing in again doesn't ask for them.
- **The flow:**
  - Sign-in uses PKCE S256, a random state stored only as a hash, the `resource` parameter (RFC 8707) and `iss` checking (RFC 9207) where the server supports it.
  - The flow is sealed and bound to the account that started it. It can be used once, within 10 minutes.
  - At the callback, mcpkg checks again that this person may still manage the server.
- **Tokens are a credential like any other.**
  - The client and tokens are sealed together as kind `oauth`, bound to the workspace, the connection and a version.
  - The gateway refreshes the access token when it ends within a minute, or once when the server refuses it.
  - Refreshes hold a row lock, so a refresh token that rotates is used once. Each refresh bumps the version.
  - If the refresh token no longer works, the server's status becomes `reconnect_required`. The caller is told that an owner or admin needs to sign in again under Servers.
- **Discovery, registration and token calls all go through the egress guard,** like calls to the server itself. A token is sent only to its server's host.

## Not yet

- Sign-in per member, so calls run as each person's own account at the server.
- Revoking tokens at the authorization server when a credential is replaced or removed.
- Step-up authorization: asking for more scopes when a tool needs them (`403 insufficient_scope`).
