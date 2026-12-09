-- ADR-0015: per-member credentials (M4, handoff 5.2). Existing rows keep the
-- shared default; a per_member connection never falls back to the shared
-- credential — the gateway refuses a member with no credential of their own
-- before any upstream call.

ALTER TABLE connections ADD COLUMN credential_mode TEXT NOT NULL DEFAULT 'shared'
  CHECK (credential_mode IN ('shared', 'per_member'));

CREATE TABLE member_credentials (
  id                   BIGSERIAL PRIMARY KEY,
  workspace_id         BIGINT NOT NULL,
  connection_id        BIGINT NOT NULL,
  principal_id         BIGINT NOT NULL,
  kind                 TEXT NOT NULL DEFAULT 'bearer',      -- bearer | header
  header_name          TEXT NOT NULL DEFAULT '',
  key_id               TEXT NOT NULL DEFAULT '',
  nonce                BYTEA,
  ciphertext           BYTEA,
  envelope_version     TEXT NOT NULL DEFAULT 'v1',
  wrapped_dek          BYTEA,
  wrap_key_ref         TEXT NOT NULL DEFAULT '',
  wrap_version         INT NOT NULL DEFAULT 0,
  key_version          INT NOT NULL DEFAULT 0,
  credential_revision  INT NOT NULL DEFAULT 1,
  version              BIGINT NOT NULL DEFAULT 1,
  updated_by           BIGINT NOT NULL DEFAULT 0,
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (connection_id, principal_id),
  FOREIGN KEY (workspace_id, connection_id) REFERENCES connections (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, principal_id) REFERENCES principals (workspace_id, id) ON DELETE CASCADE
);

ALTER TABLE member_credentials ENABLE ROW LEVEL SECURITY;
CREATE POLICY member_credentials_tenant ON member_credentials FOR ALL TO mcpkg_tenant
  USING (workspace_id = mcpkg_workspace()) WITH CHECK (workspace_id = mcpkg_workspace());

GRANT SELECT, INSERT, UPDATE, DELETE ON member_credentials TO mcpkg_tenant;
GRANT USAGE, SELECT ON SEQUENCE member_credentials_id_seq TO mcpkg_tenant;

-- Does this member have their own credential for this connection? Used by the
-- gateway's refusal check, which runs inside a scoped transaction.
CREATE OR REPLACE FUNCTION mcpkg_member_credential_exists(p_workspace bigint, p_connection bigint, p_principal bigint)
RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT EXISTS (SELECT 1 FROM member_credentials
    WHERE workspace_id = p_workspace AND connection_id = p_connection AND principal_id = p_principal);
$$;
