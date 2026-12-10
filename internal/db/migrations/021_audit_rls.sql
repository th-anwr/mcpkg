-- H3 (ADR-0011): audit rows are row-secured, only a service role reads the
-- outbox, and the runtime roles append audit rows only through
-- mcpkg_audit_append. Gate: TestM1_AuditRowsAreRowSecured.

-- A workspace scope reads its own workspace's audit rows. Other workspaces'
-- rows, platform events (workspace_id NULL) and reads with no scope return
-- nothing. mcpkg_audit_append is SECURITY DEFINER, and the table owner
-- bypasses the policy, so appends still work in and out of a scope.
ALTER TABLE audit_events ENABLE ROW LEVEL SECURITY;
CREATE POLICY audit_events_tenant ON audit_events FOR SELECT TO mcpkg_tenant
  USING (workspace_id = mcpkg_workspace());

-- 014 meant mcpkg_audit_append to be the only write path, but 013's default
-- privileges had already given mcpkg_app INSERT on the new table.
REVOKE INSERT ON audit_events FROM mcpkg_app, mcpkg_tenant;

-- The outbox has no workspace_id, so any reader would see every workspace's
-- events. The writers keep INSERT. Only the relay's role reads the outbox and
-- marks deliveries. The relay (not built yet, M4) logs in as its own role,
-- granted this one, never as mcpkg_app.
REVOKE SELECT ON outbox FROM mcpkg_app, mcpkg_tenant;

DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'mcpkg_outbox_relay') THEN
    CREATE ROLE mcpkg_outbox_relay NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
END $$;

GRANT USAGE ON SCHEMA public TO mcpkg_outbox_relay;
GRANT SELECT ON outbox TO mcpkg_outbox_relay;
GRANT UPDATE (attempts, next_attempt_at, delivered_at, locked_by, locked_until) ON outbox TO mcpkg_outbox_relay;
