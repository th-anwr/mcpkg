# ADR-0013: The catalogue connector is a first-class OAuth resource

**Status:** accepted
**Date:** 2026-12-09

## Context

M2 (handoff 7, F3) requires `/mcp/catalogue`, a read-only MCP endpoint that
searches the catalogue, describes one server and returns install snippets. Any
signed-in account may use it — including accounts with no workspace — so it
cannot hang off the workspace-scoped gateway tables or the tenant role's row
security. The handoff's gate
(`TestM2_CatalogueConnector`) requires the standard MCP OAuth flow: a 401
`WWW-Authenticate` challenge naming `/.well-known/oauth-protected-resource/mcp/catalogue`,
working protected-resource metadata, and access for an account with no
workspace.

## Decision

- The catalogue connector is its own OAuth resource, `resource = "catalogue"`,
  with `mcpauth.CatalogueResourceURL(site) = site + "/mcp/catalogue"`.
- `oauth_codes` and `oauth_tokens` gain a `resource` column (default `''`,
  existing rows keep workspace semantics); the workspace/gateway/principal
  columns become nullable. Catalogue rows carry `resource='catalogue'` and no
  workspace identity. The composite foreign keys pass on NULL (MATCH SIMPLE),
  so no constraint changes meaning.
- Authorize/consent skips the workspace checks for the catalogue resource and
  requires only a signed-in account; codes and tokens for it are issued with
  no workspace binding.
- Access tokens for the catalogue are checked with the SECURITY DEFINER
  helper `mcpkg_catalogue_access_token` (like ADR-0009's gateway helpers).
- The connector lives in `internal/catalogue` and is mounted by the web server
  at `/mcp/catalogue` (the literal route wins over `/mcp/{gateway}`). It is
  read-only: `catalogue_search`, `catalogue_server`, `catalogue_install` over
  the existing `tools` table and `installgen`.

## Consequences

- The connector never sees tenant rows and cannot mutate anything: it has no
  workspace scope, and only the `tools` table is read.
- Adding a future platform resource is one new resource constant plus the
  same resource-scoped row shape.
- A catalogue token can't open a workspace gateway: `mcpkg_oauth_access_token`
  matches gateway tokens only (`resource = ''`), so the gateway answers 401
  (N6; before migration 026 it matched any token and the gateway answered
  500). A `CHECK` on `oauth_codes` and `oauth_tokens` ties each resource to
  its columns (N7).

## Status (N3)

Catalogue codes and tokens now belong to the account that approved them
(migration 025):

- `account_id` references `accounts` `ON DELETE CASCADE`, so deleting an
  account deletes its catalogue tokens. A `CHECK` requires it on every
  catalogue code and token, and a refresh without it is refused.
- The account page lists the account's live catalogue connections, by client
  name, each with a Disconnect button. That revokes every token in the
  refresh chain: the access token gets 401 at once, and the refresh token is
  refused.
- Catalogue codes and tokens issued before migration 025 named no account,
  so it deleted them; their clients sign in again.

Gate: `TestM2_CatalogueTokensBelongToAnAccount`.

## Status (N4)

The connector is rate-limited twice: the web server limits each address,
and the connector then limits each account, 600 calls an hour in bursts of
120, from whatever addresses (migration 027 returns the token's account).
Gates: `TestM2_CatalogueConnectorIsRateLimited`,
`TestM2_CatalogueIsRateLimitedPerAccount`.
