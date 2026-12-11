-- Strict call dispatch (GATEWAY_DISPATCH=strict, off by default): schema
-- approval, argument checks against the approved schema, one-call
-- approvals, Idempotency-Key replay protection and logical daily call
-- budgets. Additive only: new tables, new nullable invocation columns, a
-- workspace call budget that only strict dispatch reads, and two helpers for
-- the runtime role. The default dispatch path reads none of it.

-- Logical call budgets. Units are calls, not model tokens or money.
ALTER TABLE workspaces ADD COLUMN logical_daily_limit BIGINT NOT NULL DEFAULT 10000
  CHECK (logical_daily_limit >= 0);
ALTER TABLE principals ADD COLUMN logical_daily_limit BIGINT
  CHECK (logical_daily_limit >= 0);

-- What strict dispatch authorized a call against, so the final gate can
-- refuse it if anything changed before dispatch.
ALTER TABLE invocations ADD COLUMN authorization_snapshot JSONB;
ALTER TABLE invocations ADD COLUMN dispatched_at TIMESTAMPTZ;
ALTER TABLE invocations ADD COLUMN argument_digest TEXT;
ALTER TABLE invocations ADD COLUMN schema_digest TEXT;
ALTER TABLE invocations ADD COLUMN oauth_token_id BIGINT;

-- Tool metadata as seen through one credential subject: 'owner' for a
-- shared credential, 'member:<principal id>' for a member's own. Snapshots
-- never change; the registry points at the observed and approved digests.
CREATE TABLE schema_snapshots (
  workspace_id  BIGINT NOT NULL,
  connection_id BIGINT NOT NULL,
  subject       TEXT NOT NULL CHECK (subject ~ '^(owner|member:[0-9]+)$'),
  digest        TEXT NOT NULL,
  definition    JSONB NOT NULL,
  observed_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, connection_id, subject, digest),
  FOREIGN KEY (workspace_id, connection_id) REFERENCES connections (workspace_id, id) ON DELETE CASCADE
);

CREATE TABLE schema_registry (
  workspace_id    BIGINT NOT NULL,
  connection_id   BIGINT NOT NULL,
  subject         TEXT NOT NULL,
  observed_digest TEXT NOT NULL,
  approved_digest TEXT,
  approved_by     BIGINT,
  approved_at     TIMESTAMPTZ,
  PRIMARY KEY (workspace_id, connection_id, subject),
  FOREIGN KEY (workspace_id, connection_id) REFERENCES connections (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, connection_id, subject, observed_digest)
    REFERENCES schema_snapshots (workspace_id, connection_id, subject, digest) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, connection_id, subject, approved_digest)
    REFERENCES schema_snapshots (workspace_id, connection_id, subject, digest) ON DELETE CASCADE
);

-- One approval for one exact call: the same principal, gateway, token,
-- connection, tool, canonical arguments, approved schema and policy epoch.
-- It is consumed by the call it lets through.
CREATE TABLE call_approvals (
  id               TEXT PRIMARY KEY,
  workspace_id     BIGINT NOT NULL,
  principal_id     BIGINT NOT NULL,
  gateway_id       BIGINT NOT NULL,
  connection_id    BIGINT NOT NULL,
  invocation_id    BIGINT NOT NULL,
  tool_name        TEXT NOT NULL,
  argument_digest  TEXT NOT NULL,
  schema_digest    TEXT NOT NULL,
  policy_epoch     BIGINT NOT NULL,
  oauth_token_id   BIGINT NOT NULL DEFAULT 0,
  gateway_token_id BIGINT NOT NULL DEFAULT 0,
  requested_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at       TIMESTAMPTZ NOT NULL,
  approved_by      BIGINT,
  approved_at      TIMESTAMPTZ,
  revoked_at       TIMESTAMPTZ,
  consumed_by      BIGINT,
  UNIQUE (workspace_id, invocation_id),
  FOREIGN KEY (workspace_id, principal_id) REFERENCES principals (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, gateway_id) REFERENCES gateways (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, connection_id) REFERENCES connections (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, invocation_id) REFERENCES invocations (workspace_id, id) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, consumed_by) REFERENCES invocations (workspace_id, id) ON DELETE CASCADE
);

-- The workspace-wide daily budget, next to the per-principal one in
-- usage_buckets (migration 029).
CREATE TABLE workspace_usage_buckets (
  workspace_id   BIGINT NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
  day            DATE NOT NULL,
  used_units     BIGINT NOT NULL DEFAULT 0 CHECK (used_units >= 0),
  reserved_units BIGINT NOT NULL DEFAULT 0 CHECK (reserved_units >= 0),
  PRIMARY KEY (workspace_id, day)
);

CREATE TABLE workspace_usage_reservations (
  workspace_id  BIGINT NOT NULL,
  invocation_id BIGINT NOT NULL,
  day           DATE NOT NULL,
  state         TEXT NOT NULL DEFAULT 'reserved' CHECK (state IN ('reserved', 'settled', 'released')),
  PRIMARY KEY (workspace_id, invocation_id),
  FOREIGN KEY (workspace_id, day) REFERENCES workspace_usage_buckets (workspace_id, day) ON DELETE CASCADE,
  FOREIGN KEY (workspace_id, invocation_id) REFERENCES invocations (workspace_id, id) ON DELETE CASCADE
);

-- Idempotency-Key: keyed digests only, never the raw key. A repeat of an
-- admitted call is answered from here and not sent again.
CREATE TABLE invocation_idempotency (
  workspace_id   BIGINT NOT NULL,
  principal_id   BIGINT NOT NULL,
  gateway_scope  TEXT NOT NULL,
  client_scope   TEXT NOT NULL,
  key_digest     TEXT NOT NULL,
  binding_digest TEXT NOT NULL,
  invocation_id  BIGINT NOT NULL,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, principal_id, gateway_scope, client_scope, key_digest),
  FOREIGN KEY (workspace_id, invocation_id) REFERENCES invocations (workspace_id, id) ON DELETE CASCADE
);

ALTER TABLE schema_snapshots ENABLE ROW LEVEL SECURITY;
ALTER TABLE schema_registry ENABLE ROW LEVEL SECURITY;
ALTER TABLE call_approvals ENABLE ROW LEVEL SECURITY;
ALTER TABLE workspace_usage_buckets ENABLE ROW LEVEL SECURITY;
ALTER TABLE workspace_usage_reservations ENABLE ROW LEVEL SECURITY;
ALTER TABLE invocation_idempotency ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON schema_snapshots USING (workspace_id = mcpkg_workspace()) WITH CHECK (workspace_id = mcpkg_workspace());
CREATE POLICY tenant ON schema_registry USING (workspace_id = mcpkg_workspace()) WITH CHECK (workspace_id = mcpkg_workspace());
CREATE POLICY tenant ON call_approvals USING (workspace_id = mcpkg_workspace()) WITH CHECK (workspace_id = mcpkg_workspace());
CREATE POLICY tenant ON workspace_usage_buckets USING (workspace_id = mcpkg_workspace()) WITH CHECK (workspace_id = mcpkg_workspace());
CREATE POLICY tenant ON workspace_usage_reservations USING (workspace_id = mcpkg_workspace()) WITH CHECK (workspace_id = mcpkg_workspace());
CREATE POLICY tenant ON invocation_idempotency USING (workspace_id = mcpkg_workspace()) WITH CHECK (workspace_id = mcpkg_workspace());
REVOKE ALL ON schema_snapshots, schema_registry, call_approvals, workspace_usage_buckets,
  workspace_usage_reservations, invocation_idempotency FROM PUBLIC, mcpkg_app;
-- Snapshots and idempotency records are written once.
GRANT SELECT, INSERT ON schema_snapshots, invocation_idempotency TO mcpkg_tenant;
GRANT SELECT, INSERT, UPDATE ON schema_registry, call_approvals, workspace_usage_buckets,
  workspace_usage_reservations TO mcpkg_tenant;

-- Runtime-role helpers (never the tenant role, like the other SECURITY
-- DEFINER helpers but mcpkg_audit_append). Strict dispatch calls them in
-- the admission and dispatch transactions before it takes the tenant scope.
-- The client of a live OAuth access token (workspace or owner gateway), or
-- NULL once it is revoked or has expired.
CREATE FUNCTION mcpkg_oauth_token_client(p_token BIGINT) RETURNS TEXT
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT client_id FROM oauth_tokens
  WHERE id = p_token AND revoked_at IS NULL AND access_expires_at > now()
$$;

-- The row id of a live owner-gateway access token, by its hash.
CREATE FUNCTION mcpkg_owner_access_token_id(p_hash BYTEA) RETURNS BIGINT
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id FROM oauth_tokens
  WHERE access_hash = p_hash AND resource = 'owner' AND revoked_at IS NULL AND access_expires_at > now()
$$;

REVOKE ALL ON FUNCTION mcpkg_oauth_token_client(BIGINT), mcpkg_owner_access_token_id(BYTEA) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mcpkg_oauth_token_client(BIGINT), mcpkg_owner_access_token_id(BYTEA) TO mcpkg_app;
