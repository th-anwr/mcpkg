-- OAuth for MCP clients (ADR-0005): dynamically registered public clients,
-- one-time authorization codes, and access/refresh tokens bound to one
-- gateway. Only hashes of codes and tokens are stored. Like sessions, these
-- are read by the app's own role before any workspace is known, so the
-- tenant role gets no access.

CREATE TABLE oauth_clients (
  client_id     TEXT PRIMARY KEY,
  client_name   TEXT NOT NULL DEFAULT '',
  redirect_uris TEXT[] NOT NULL,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE oauth_codes (
  code_hash      BYTEA PRIMARY KEY,
  client_id      TEXT NOT NULL REFERENCES oauth_clients(client_id) ON DELETE CASCADE,
  redirect_uri   TEXT NOT NULL,
  code_challenge TEXT NOT NULL,                 -- PKCE S256
  workspace_id   BIGINT NOT NULL,
  gateway_id     BIGINT NOT NULL,
  principal_id   BIGINT NOT NULL,
  expires_at     TIMESTAMPTZ NOT NULL,
  FOREIGN KEY (workspace_id, gateway_id) REFERENCES gateways (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, principal_id) REFERENCES principals (workspace_id, id) ON DELETE CASCADE
);

CREATE TABLE oauth_tokens (
  id                 BIGSERIAL PRIMARY KEY,
  family_id          BIGINT,                    -- first token of a refresh chain; NULL on that first token
  client_id          TEXT NOT NULL REFERENCES oauth_clients(client_id) ON DELETE CASCADE,
  workspace_id       BIGINT NOT NULL,
  gateway_id         BIGINT NOT NULL,
  principal_id       BIGINT NOT NULL,
  access_hash        BYTEA NOT NULL UNIQUE,
  refresh_hash       BYTEA NOT NULL UNIQUE,
  access_expires_at  TIMESTAMPTZ NOT NULL,
  refresh_expires_at TIMESTAMPTZ NOT NULL,
  rotated_at         TIMESTAMPTZ,               -- its refresh token was used
  revoked_at         TIMESTAMPTZ,
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (workspace_id, gateway_id) REFERENCES gateways (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, principal_id) REFERENCES principals (workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX oauth_tokens_family ON oauth_tokens (family_id);
