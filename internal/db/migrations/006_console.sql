-- Management API (ADR-0002 step b): invitations, and row-level security.
-- Tenant queries run inside a transaction that does SET LOCAL ROLE
-- mcpkg_tenant and sets mcpkg.workspace_id (internal/console.InWorkspace).
-- That role sees and writes only the current workspace's rows. The app's own
-- role owns the tables and bypasses these policies; it is used only for the
-- few account-level steps (list my workspaces, create one, accept an invite).

CREATE TABLE invitations (
  id           BIGSERIAL PRIMARY KEY,
  workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  token_hash   BYTEA NOT NULL UNIQUE,                -- SHA-256 of the link's token
  role         TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member', 'auditor')),
  created_by   BIGINT NOT NULL,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at   TIMESTAMPTZ NOT NULL,
  accepted_by  BIGINT,
  accepted_at  TIMESTAMPTZ,
  UNIQUE (workspace_id, id),
  FOREIGN KEY (workspace_id, created_by) REFERENCES principals (workspace_id, id),
  FOREIGN KEY (workspace_id, accepted_by) REFERENCES principals (workspace_id, id)
);

-- The workspace the current transaction is scoped to; NULL when unset, which
-- matches no rows.
CREATE OR REPLACE FUNCTION mcpkg_workspace() RETURNS bigint LANGUAGE sql STABLE AS
$$ SELECT NULLIF(current_setting('mcpkg.workspace_id', true), '')::bigint $$;

DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'mcpkg_tenant') THEN
    CREATE ROLE mcpkg_tenant NOLOGIN;
  END IF;
END $$;
GRANT mcpkg_tenant TO CURRENT_USER;
GRANT USAGE ON SCHEMA public TO mcpkg_tenant;

GRANT SELECT, UPDATE ON workspaces TO mcpkg_tenant;
GRANT SELECT ON accounts TO mcpkg_tenant;
GRANT SELECT, INSERT, UPDATE, DELETE ON principals, member_groups, group_members, connections,
  gateways, gateway_connections, access_grants, invitations TO mcpkg_tenant;
GRANT USAGE, SELECT ON SEQUENCE principals_id_seq, member_groups_id_seq, connections_id_seq,
  gateways_id_seq, access_grants_id_seq, invitations_id_seq TO mcpkg_tenant;

ALTER TABLE workspaces ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON workspaces USING (id = mcpkg_workspace());

ALTER TABLE principals ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON principals USING (workspace_id = mcpkg_workspace());
ALTER TABLE member_groups ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON member_groups USING (workspace_id = mcpkg_workspace());
ALTER TABLE group_members ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON group_members USING (workspace_id = mcpkg_workspace());
ALTER TABLE connections ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON connections USING (workspace_id = mcpkg_workspace());
ALTER TABLE gateways ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON gateways USING (workspace_id = mcpkg_workspace());
ALTER TABLE gateway_connections ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON gateway_connections USING (workspace_id = mcpkg_workspace());
ALTER TABLE access_grants ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON access_grants USING (workspace_id = mcpkg_workspace());
ALTER TABLE invitations ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON invitations USING (workspace_id = mcpkg_workspace());

-- Members may see the accounts of people in their own workspace, nobody else's.
ALTER TABLE accounts ENABLE ROW LEVEL SECURITY;
CREATE POLICY members ON accounts FOR SELECT USING (EXISTS (
  SELECT 1 FROM principals p WHERE p.account_id = accounts.id AND p.workspace_id = mcpkg_workspace()));
