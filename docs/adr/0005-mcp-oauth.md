# ADR-0005: OAuth for MCP clients

**Status:** accepted 2026-12-02. The owner delegated the choice.
**Code:** `internal/mcpauth`, `internal/gateway` (token check), migration 008, `templates/oauth.html`

## Context

Gateway tokens (ADR-0004) work in Claude Code, Cursor and other clients that let you set a header. claude.ai (web and phone) and Claude Desktop add a remote MCP server by URL and then sign in with OAuth, as the MCP authorization spec describes. mcpkg already signs people in to the website (ADR-0003), so it can act as the authorization server itself.

## Decision

- **Discovery.** A 401 from `/mcp/<gateway>` carries `WWW-Authenticate: Bearer resource_metadata="<site>/.well-known/oauth-protected-resource/mcp/<gateway>"`. That document (RFC 9728) names `<site>` as the authorization server, whose metadata is at `/.well-known/oauth-authorization-server` (RFC 8414).
- **Clients.** Clients register dynamically (RFC 7591), as public clients only (`token_endpoint_auth_method: none`). Redirect URIs must be https, http on loopback, or an app's own scheme. `javascript:`, `data:`, `file:` and similar are refused.
- **Consent.** `/oauth/authorize` requires PKCE S256 and a `resource` that names one mcpkg gateway (RFC 8707).
  - The person signs in to the website if they aren't already, then sees an Allow/Deny page naming the app, the gateway and the workspace.
  - Membership, the workspace's plan and access to the gateway are checked both when the page is shown and when they approve. Approval is a same-origin POST.
  - An unknown client or redirect URI is shown on our own page and never redirected (RFC 6749 4.1.2.1).
- **Tokens.**
  - Authorization codes are single-use and last 10 minutes.
  - Access tokens (`mcpkg_oat_`) last 15 minutes (handoff S5; they lasted 1 hour at first). Refresh tokens (`mcpkg_ort_`) last 30 days and rotate on every use. Presenting a refresh token that was already used revokes the whole chain.
  - Every code and token is bound to one gateway, member and client; only hashes are stored.
- **At the gateway.** OAuth access tokens and gateway tokens go through the same checks: the token's own gateway only, the plan, and current gateway access. Calls are checked by `DecideCall` as before. Usage rows record the member; `token_id` stays empty for OAuth calls.
- **CORS.** The discovery documents and the register and token endpoints allow any origin, for browser-based clients. None of them uses cookies.

## Not yet

- A console page to see and revoke an app's OAuth access. For now, removing a member's access to the gateway stops it.
- Client ID metadata documents.
- Rate limits on registration.
- CORS on the gateway endpoint itself.
