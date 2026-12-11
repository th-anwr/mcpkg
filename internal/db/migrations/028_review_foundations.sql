-- Review foundations (backend patch A). Apply under the migrator with old
-- web/worker writers stopped. Migrations 001-027 are not rewritten.

-- Credential versions come from one sequence, so a version is never reused
-- for a different credential of the same connection.
CREATE SEQUENCE credential_version_seq AS bigint MINVALUE 1;
SELECT setval('credential_version_seq', GREATEST(
  COALESCE((SELECT max(version) FROM connection_credentials), 0),
  COALESCE((SELECT max(version) FROM member_credentials), 0), 1));
GRANT USAGE ON SEQUENCE credential_version_seq TO mcpkg_tenant, mcpkg_app;

-- Lease fencing: a worker whose lease expired can't commit stale work.
ALTER TABLE jobs ADD COLUMN lease_epoch bigint NOT NULL DEFAULT 0;
ALTER TABLE outbox ADD COLUMN lease_epoch bigint NOT NULL DEFAULT 0;
GRANT UPDATE (lease_epoch) ON outbox TO mcpkg_outbox_relay;
GRANT SELECT ON audit_events TO mcpkg_outbox_relay;
CREATE POLICY audit_events_relay ON audit_events FOR SELECT TO mcpkg_outbox_relay USING (true);

-- Legal holds. Only the migrator/operations identity manages them.
CREATE TABLE audit_retention_holds (
  event_id text PRIMARY KEY REFERENCES audit_events(event_id),
  reason_code text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
REVOKE ALL ON audit_retention_holds FROM PUBLIC, mcpkg_app, mcpkg_tenant;

-- Retention keeps migration 024's behaviour (an event's outbox rows go with
-- it, delivered or not, because no relay runs yet) and now skips held events.
-- Requiring delivery first belongs in a later migration, once a relay runs.
CREATE OR REPLACE FUNCTION mcpkg_audit_prune(keep_days integer, batch integer)
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ids text[];
  n bigint;
BEGIN
  SELECT array_agg(event_id) INTO ids FROM (
    SELECT a.event_id FROM audit_events a
    WHERE a.at < now() - make_interval(days => GREATEST(keep_days, 90))
      AND NOT EXISTS (SELECT 1 FROM audit_retention_holds h WHERE h.event_id = a.event_id)
    ORDER BY a.at
    LIMIT LEAST(GREATEST(batch, 1), 10000)
  ) doomed;
  IF ids IS NULL THEN
    RETURN 0;
  END IF;
  DELETE FROM outbox WHERE event_id = ANY (ids);
  DELETE FROM audit_events WHERE event_id = ANY (ids);
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;

REVOKE EXECUTE ON FUNCTION mcpkg_audit_prune(integer, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mcpkg_audit_prune(integer, integer) TO mcpkg_app;
