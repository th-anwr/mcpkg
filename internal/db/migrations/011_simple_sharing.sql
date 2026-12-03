-- Simple sharing (ADR-0007): one gateway per workspace, shares by email with
-- a tool list, and a daily call limit per person.

-- Every workspace has one default shared gateway: its URL is the one people
-- copy. Other gateways stay available as an advanced feature.
ALTER TABLE gateways ADD COLUMN is_default BOOLEAN NOT NULL DEFAULT false;
CREATE UNIQUE INDEX gateways_one_default ON gateways (workspace_id) WHERE is_default;

UPDATE gateways SET is_default = true
WHERE id IN (SELECT DISTINCT ON (workspace_id) id FROM gateways WHERE kind = 'shared' ORDER BY workspace_id, id);

-- Workspaces without a shared gateway get one named after the workspace. A
-- name clash leaves the workspace without one; the API creates it on first use.
INSERT INTO gateways (workspace_id, public_id, kind, name, is_default)
SELECT w.id, 'gw_' || substr(md5(random()::text || clock_timestamp()::text || w.id::text), 1, 16), 'shared', left(w.name, 60), true
FROM workspaces w
WHERE NOT EXISTS (SELECT 1 FROM gateways g WHERE g.workspace_id = w.id AND g.is_default)
ON CONFLICT DO NOTHING;

-- Workspace connections are in their workspace's default gateway.
INSERT INTO gateway_connections (workspace_id, gateway_id, connection_id)
SELECT c.workspace_id, g.id, c.id
FROM connections c JOIN gateways g ON g.workspace_id = c.workspace_id AND g.is_default
WHERE c.scope = 'workspace'
ON CONFLICT DO NOTHING;

-- A share is an invitation for one email address that says what the person
-- may call once they accept: [{"connection_id": 1, "tool": ""}], where ""
-- means every tool on that connection.
ALTER TABLE invitations ADD COLUMN email TEXT CHECK (email IS NULL OR email = lower(email));
ALTER TABLE invitations ADD COLUMN tools JSONB NOT NULL DEFAULT '[]';
ALTER TABLE invitations ADD COLUMN daily_limit INT CHECK (daily_limit IS NULL OR daily_limit > 0);
ALTER TABLE invitations ADD COLUMN access_expires_at TIMESTAMPTZ;
ALTER TABLE invitations ADD COLUMN declined_at TIMESTAMPTZ;
CREATE INDEX invitations_open_email ON invitations (email) WHERE accepted_at IS NULL AND declined_at IS NULL;

-- Calls a person may make per day (UTC) through the workspace's gateways.
-- NULL means no limit.
ALTER TABLE principals ADD COLUMN daily_call_limit INT CHECK (daily_call_limit IS NULL OR daily_call_limit > 0);

-- Counting today's calls per person, for the limit and the People page.
CREATE INDEX invocations_principal_day ON invocations (workspace_id, principal_id, created_at);
