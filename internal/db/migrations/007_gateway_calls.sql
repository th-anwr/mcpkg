-- Gateway call path (ADR-0004): sealed connection credentials, gateway
-- tokens for MCP clients, and the invocation ledger. Same tenancy rules as
-- 004 and 006: composite (workspace_id, id) keys and row-level security.

-- One credential per connection, sealed by the custody provider. The
-- plaintext is never stored or returned.
CREATE TABLE connection_credentials (
  connection_id BIGINT PRIMARY KEY,
  workspace_id  BIGINT NOT NULL,
  kind          TEXT NOT NULL CHECK (kind IN ('bearer', 'header', 'none')),
  header_name   TEXT NOT NULL DEFAULT 'Authorization',
  key_id        TEXT NOT NULL,              -- which custody key sealed it
  nonce         BYTEA NOT NULL,
  ciphertext    BYTEA NOT NULL,
  version       BIGINT NOT NULL DEFAULT 1,  -- bound into the seal; bumped on every change
  updated_by    BIGINT NOT NULL,
  updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (workspace_id, connection_id) REFERENCES connections (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, updated_by) REFERENCES principals (workspace_id, id)
);

-- How an MCP client reaches one gateway as one member. Only a SHA-256 hash
-- of the token is stored. A token works only for its own gateway (G01).
CREATE TABLE gateway_tokens (
  id           BIGSERIAL PRIMARY KEY,
  workspace_id BIGINT NOT NULL,
  gateway_id   BIGINT NOT NULL,
  principal_id BIGINT NOT NULL,
  token_hash   BYTEA NOT NULL UNIQUE,
  name         TEXT NOT NULL DEFAULT '',
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at   TIMESTAMPTZ NOT NULL,
  revoked_at   TIMESTAMPTZ,
  last_used_at TIMESTAMPTZ,
  UNIQUE (workspace_id, id),
  FOREIGN KEY (workspace_id, gateway_id) REFERENCES gateways (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, principal_id) REFERENCES principals (workspace_id, id) ON DELETE CASCADE
);

-- One row per tool call, written before dispatch and completed after (§10).
-- Usage counts come from here. Arguments and results are never stored.
CREATE TABLE invocations (
  id             BIGSERIAL PRIMARY KEY,
  workspace_id   BIGINT NOT NULL,
  gateway_id     BIGINT NOT NULL,
  connection_id  BIGINT NOT NULL,
  principal_id   BIGINT NOT NULL,
  token_id       BIGINT,
  tool_name      TEXT NOT NULL,
  decision       TEXT NOT NULL,              -- policy reason code
  grant_id       BIGINT,
  state          TEXT NOT NULL CHECK (state IN ('denied', 'admitted', 'dispatched', 'succeeded', 'failed', 'unknown')),
  error_class    TEXT NOT NULL DEFAULT '',
  request_bytes  INT NOT NULL DEFAULT 0,
  response_bytes INT NOT NULL DEFAULT 0,
  est_tokens     INT NOT NULL DEFAULT 0,     -- (request + response bytes) / 4: an estimate, never a bill
  duration_ms    INT NOT NULL DEFAULT 0,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  finished_at    TIMESTAMPTZ,
  UNIQUE (workspace_id, id),
  FOREIGN KEY (workspace_id, gateway_id) REFERENCES gateways (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, connection_id) REFERENCES connections (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, principal_id) REFERENCES principals (workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX invocations_usage ON invocations (workspace_id, created_at);

GRANT SELECT, INSERT, UPDATE, DELETE ON connection_credentials, gateway_tokens, invocations TO mcpkg_tenant;
GRANT USAGE, SELECT ON SEQUENCE gateway_tokens_id_seq, invocations_id_seq TO mcpkg_tenant;
ALTER TABLE connection_credentials ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON connection_credentials USING (workspace_id = mcpkg_workspace());
ALTER TABLE gateway_tokens ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON gateway_tokens USING (workspace_id = mcpkg_workspace());
ALTER TABLE invocations ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON invocations USING (workspace_id = mcpkg_workspace());
