-- Upstream OAuth (ADR-0008): mcpkg signs in to remote MCP servers that use
-- OAuth, keeps the tokens sealed like any other credential, and refreshes
-- them itself.

-- An OAuth credential is sealed JSON: the client mcpkg uses at the server's
-- authorization server, and the access and refresh tokens.
ALTER TABLE connection_credentials DROP CONSTRAINT connection_credentials_kind_check;
ALTER TABLE connection_credentials ADD CONSTRAINT connection_credentials_kind_check
  CHECK (kind IN ('bearer', 'header', 'none', 'oauth'));

-- A sign-in in progress, from "Sign in" in the console until the
-- authorization server sends the browser back. Only a hash of the state is
-- stored; the client and the PKCE verifier are sealed. A row lives for 10
-- minutes and is used once. Like oauth_codes, the callback reads it before
-- any workspace is known, so the tenant role gets no access.
CREATE TABLE upstream_oauth_flows (
  state_hash    BYTEA PRIMARY KEY,
  account_id    BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE, -- only this account can finish it
  workspace_id  BIGINT NOT NULL,
  connection_id BIGINT NOT NULL,
  principal_id  BIGINT NOT NULL,
  key_id        TEXT NOT NULL,
  nonce         BYTEA NOT NULL,
  ciphertext    BYTEA NOT NULL,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at    TIMESTAMPTZ NOT NULL,
  FOREIGN KEY (workspace_id, connection_id) REFERENCES connections (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, principal_id) REFERENCES principals (workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX upstream_oauth_flows_expiry ON upstream_oauth_flows (expires_at);
