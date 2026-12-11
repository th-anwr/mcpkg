CREATE TABLE usage_buckets (
  workspace_id bigint NOT NULL,
  principal_id bigint NOT NULL,
  period_start date NOT NULL,
  limit_units bigint NOT NULL CHECK(limit_units>=0),
  reserved_units bigint NOT NULL DEFAULT 0 CHECK(reserved_units>=0),
  used_units bigint NOT NULL DEFAULT 0 CHECK(used_units>=0),
  PRIMARY KEY(workspace_id,principal_id,period_start),
  FOREIGN KEY(workspace_id,principal_id) REFERENCES principals(workspace_id,id)
);
CREATE TABLE usage_reservations (
  workspace_id bigint NOT NULL,
  invocation_id bigint NOT NULL,
  principal_id bigint NOT NULL,
  period_start date NOT NULL,
  units bigint NOT NULL CHECK(units>0),
  state text NOT NULL CHECK(state IN ('reserved','settled','released')),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY(workspace_id,invocation_id),
  FOREIGN KEY(workspace_id,invocation_id) REFERENCES invocations(workspace_id,id),
  FOREIGN KEY(workspace_id,principal_id,period_start)
    REFERENCES usage_buckets(workspace_id,principal_id,period_start)
);
ALTER TABLE usage_buckets ENABLE ROW LEVEL SECURITY;
ALTER TABLE usage_reservations ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON usage_buckets USING(workspace_id=mcpkg_workspace()) WITH CHECK(workspace_id=mcpkg_workspace());
CREATE POLICY tenant ON usage_reservations USING(workspace_id=mcpkg_workspace()) WITH CHECK(workspace_id=mcpkg_workspace());
REVOKE ALL ON usage_buckets,usage_reservations FROM PUBLIC,mcpkg_app;
GRANT SELECT,INSERT,UPDATE ON usage_buckets,usage_reservations TO mcpkg_tenant;
