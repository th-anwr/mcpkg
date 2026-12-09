-- ADR-0014: one canonical owner gateway per account (M3, handoff 5.3/7).
-- The legacy gateways table keeps its meaning (workspace gateways); the owner
-- gateway lives in its own tables and aggregates its owner's workspaces.

CREATE TABLE owner_gateways (
  id               BIGSERIAL PRIMARY KEY,
  owner_account_id BIGINT NOT NULL UNIQUE,
  public_id        TEXT NOT NULL UNIQUE,          -- opaque, never reused
  name             TEXT NOT NULL DEFAULT 'My MCP',
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE gateway_workspaces (
  owner_gateway_id BIGINT NOT NULL REFERENCES owner_gateways(id) ON DELETE CASCADE,
  workspace_id     BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  attached_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (owner_gateway_id, workspace_id)
);

CREATE TABLE owner_gateway_connections (
  owner_gateway_id BIGINT NOT NULL REFERENCES owner_gateways(id) ON DELETE CASCADE,
  workspace_id     BIGINT NOT NULL,
  connection_id    BIGINT NOT NULL,
  added_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (owner_gateway_id, workspace_id, connection_id),
  FOREIGN KEY (workspace_id, connection_id) REFERENCES connections (workspace_id, id) ON DELETE CASCADE
);

-- Workspace-scoped rows follow the tenant role's row security; the owner
-- gateways table itself is account-scoped and read only through the
-- SECURITY DEFINER helpers below.
ALTER TABLE gateway_workspaces ENABLE ROW LEVEL SECURITY;
CREATE POLICY gateway_workspaces_tenant ON gateway_workspaces FOR ALL TO mcpkg_tenant
  USING (workspace_id = mcpkg_workspace()) WITH CHECK (workspace_id = mcpkg_workspace());
ALTER TABLE owner_gateway_connections ENABLE ROW LEVEL SECURITY;
CREATE POLICY owner_gateway_connections_tenant ON owner_gateway_connections FOR ALL TO mcpkg_tenant
  USING (workspace_id = mcpkg_workspace()) WITH CHECK (workspace_id = mcpkg_workspace());
ALTER TABLE owner_gateways ENABLE ROW LEVEL SECURITY; -- no tenant policy: only SECURITY DEFINER helpers read it

GRANT SELECT, INSERT, UPDATE, DELETE ON gateway_workspaces, owner_gateway_connections TO mcpkg_tenant;
GRANT USAGE, SELECT ON SEQUENCE gateway_workspaces_owner_gateway_id_seq TO mcpkg_tenant;
-- owner_gateways DML for the runtime role comes from the migration 013
-- default privileges; the tenant role gets none.

-- Owner-gateway OAuth rows: like ADR-0013's catalogue, resource-scoped.
ALTER TABLE oauth_codes ADD COLUMN owner_gateway_id BIGINT REFERENCES owner_gateways(id) ON DELETE CASCADE;
ALTER TABLE oauth_tokens ADD COLUMN owner_gateway_id BIGINT REFERENCES owner_gateways(id) ON DELETE CASCADE;

-- Provision the owner's gateway: idempotent under a race (unique key + ON
-- CONFLICT), and attaches every workspace the account owns.
CREATE OR REPLACE FUNCTION mcpkg_owner_gateway_provision(p_account_id bigint)
RETURNS TABLE (public_id text, created boolean)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  v_id bigint;
  v_pub text;
  v_created boolean;
BEGIN
  INSERT INTO owner_gateways (owner_account_id, public_id)
  VALUES (p_account_id, 'own_' || substr(md5(random()::text || clock_timestamp()::text), 1, 16))
  ON CONFLICT (owner_account_id) DO UPDATE SET updated_at = now()
  RETURNING id, owner_gateways.public_id, (xmax = 0) INTO v_id, v_pub, v_created;
  INSERT INTO gateway_workspaces (owner_gateway_id, workspace_id)
  SELECT v_id, p.workspace_id FROM principals p
  WHERE p.account_id = p_account_id AND p.role = 'owner' AND p.status = 'active'
  ON CONFLICT DO NOTHING;
  RETURN QUERY SELECT v_pub, v_created;
END $$;

CREATE OR REPLACE FUNCTION mcpkg_owner_gateway_exists(p_pub text)
RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT EXISTS (SELECT 1 FROM owner_gateways WHERE public_id = p_pub);
$$;

CREATE OR REPLACE FUNCTION mcpkg_owner_gateway_authorize_info(p_pub text)
RETURNS TABLE (id bigint, owner_account_id bigint, name text)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT og.id, og.owner_account_id, og.name FROM owner_gateways og WHERE og.public_id = p_pub;
$$;

CREATE OR REPLACE FUNCTION mcpkg_owner_gateway_id_for_public(p_pub text)
RETURNS bigint
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT id FROM owner_gateways WHERE public_id = p_pub;
$$;

CREATE OR REPLACE FUNCTION mcpkg_owner_gateway_workspaces(p_id bigint)
RETURNS TABLE (workspace_id bigint)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT gw.workspace_id FROM gateway_workspaces gw WHERE gw.owner_gateway_id = p_id;
$$;

-- Owner access-token lookup: the token must be an owner-gateway token.
CREATE OR REPLACE FUNCTION mcpkg_owner_access_token(p_hash bytea)
RETURNS TABLE (owner_gateway_id bigint, access_expires_at timestamptz, revoked boolean)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT t.owner_gateway_id, t.access_expires_at, t.revoked_at IS NOT NULL
  FROM oauth_tokens t WHERE t.access_hash = p_hash AND t.resource = 'owner';
$$;
