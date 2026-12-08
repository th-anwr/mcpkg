-- ADR-0011: durable audit events and a transactional outbox.
-- Audit and outbox rows are written in the same transaction as the change they
-- describe; if that write fails, the operation fails. The runtime role appends
-- audit rows only through mcpkg_audit_append and can never UPDATE or DELETE
-- them (the gate TestM1_DurableAuditAndOutbox checks the privilege).

CREATE TABLE audit_events (
  id               BIGSERIAL PRIMARY KEY,
  event_id         TEXT NOT NULL UNIQUE,
  at               TIMESTAMPTZ NOT NULL DEFAULT now(),
  actor_kind       TEXT NOT NULL DEFAULT 'system',  -- account | principal | service | system
  actor_id         BIGINT NOT NULL DEFAULT 0,       -- the acting principal or account (0 for system)
  account_id       BIGINT NOT NULL DEFAULT 0,       -- the acting human's account (0 for system)
  workspace_id     BIGINT,                          -- NULL for platform events
  gateway_id       BIGINT,
  owner_account_id BIGINT,                          -- gateway/workspace owner, never substituted for the actor
  action           TEXT NOT NULL,                   -- e.g. grant.create, member.remove, gateway.call.admit
  decision         TEXT NOT NULL DEFAULT '',
  stage            TEXT NOT NULL DEFAULT '',        -- admitted | dispatched | succeeded | failed | ...
  outcome          TEXT NOT NULL DEFAULT '',
  error_class      TEXT NOT NULL DEFAULT '',
  payload          JSONB NOT NULL DEFAULT '{}',     -- allowlisted metadata only: never tokens, DEKs, scripts, tool args or results
  policy_version   BIGINT NOT NULL DEFAULT 0,
  schema_version   BIGINT NOT NULL DEFAULT 1,
  request_id       TEXT NOT NULL DEFAULT '',
  trace_id         TEXT NOT NULL DEFAULT ''
);
CREATE INDEX audit_events_ws ON audit_events (workspace_id, at DESC);
CREATE INDEX audit_events_account ON audit_events (account_id, at DESC);

CREATE TABLE outbox (
  id              BIGSERIAL PRIMARY KEY,
  event_id        TEXT NOT NULL REFERENCES audit_events(event_id),
  topic           TEXT NOT NULL,
  payload         JSONB NOT NULL DEFAULT '{}',
  dedupe_key      TEXT UNIQUE,
  attempts        INT NOT NULL DEFAULT 0,
  next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  delivered_at    TIMESTAMPTZ,
  locked_by       TEXT,
  locked_until    TIMESTAMPTZ
);
CREATE INDEX outbox_due ON outbox (next_attempt_at) WHERE delivered_at IS NULL;

-- Appends one audit row. SECURITY DEFINER so the restricted runtime role can
-- write events without a direct INSERT grant; the JSON carries only the
-- allowlisted fields listed above.
CREATE OR REPLACE FUNCTION mcpkg_audit_append(p_event jsonb)
RETURNS text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
  v_id text;
BEGIN
  v_id := COALESCE(p_event->>'event_id', 'evt_' || substr(md5(random()::text || clock_timestamp()::text), 1, 24));
  INSERT INTO audit_events (event_id, actor_kind, actor_id, account_id, workspace_id, gateway_id,
      owner_account_id, action, decision, stage, outcome, error_class, payload,
      policy_version, schema_version, request_id, trace_id)
  VALUES (v_id,
      COALESCE(p_event->>'actor_kind', 'system'),
      COALESCE((p_event->>'actor_id')::bigint, 0),
      COALESCE((p_event->>'account_id')::bigint, 0),
      NULLIF(p_event->>'workspace_id', '')::bigint,
      NULLIF(p_event->>'gateway_id', '')::bigint,
      NULLIF(p_event->>'owner_account_id', '')::bigint,
      COALESCE(p_event->>'action', ''),
      COALESCE(p_event->>'decision', ''),
      COALESCE(p_event->>'stage', ''),
      COALESCE(p_event->>'outcome', ''),
      COALESCE(p_event->>'error_class', ''),
      COALESCE(p_event->'payload', '{}'::jsonb),
      COALESCE((p_event->>'policy_version')::bigint, 0),
      COALESCE((p_event->>'schema_version')::bigint, 1),
      COALESCE(p_event->>'request_id', ''),
      COALESCE(p_event->>'trace_id', ''))
  RETURNING event_id INTO v_id;
  RETURN v_id;
END $$;

-- Append-only for the runtime role: the migration 013 default privileges
-- granted full DML, so take UPDATE/DELETE back on these two tables.
REVOKE UPDATE, DELETE ON audit_events FROM mcpkg_app;
REVOKE UPDATE, DELETE ON outbox FROM mcpkg_app;

-- Scoped transactions run as mcpkg_tenant, which writes outbox rows directly
-- and will read audit rows for the workspace views. The audit_events INSERT
-- goes through the SECURITY DEFINER helper, so no direct grant is needed.
GRANT INSERT ON outbox TO mcpkg_tenant;
GRANT SELECT ON audit_events, outbox TO mcpkg_tenant;
GRANT USAGE, SELECT ON SEQUENCE outbox_id_seq, audit_events_id_seq TO mcpkg_tenant;
