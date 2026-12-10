-- M4 (fix list): audit events and outbox rows were never deleted. ADR-0011
-- keeps customer audit 90 days. The scheduler now calls mcpkg_audit_prune as
-- the runtime role in its housekeeping pass (AUDIT_RETENTION_DAYS, default 90).
--   - The runtime role still can't UPDATE or DELETE audit_events itself, and
--     the helper never deletes an event younger than 90 days, so a compromised
--     app can't erase recent history through it.
--   - An event's outbox rows go with it, delivered or not: the foreign key
--     needs them gone first, and no relay reads the outbox yet.
--   - Each call deletes at most 10000 events, oldest first, in the caller's
--     short transaction; the scheduler calls it again while it fills a batch.
-- Gate: TestM1_AuditAndOutboxRowsExpire.
CREATE INDEX IF NOT EXISTS audit_events_at ON audit_events (at);
CREATE INDEX IF NOT EXISTS outbox_event ON outbox (event_id);

CREATE OR REPLACE FUNCTION mcpkg_audit_prune(keep_days integer, batch integer)
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ids text[];
  n bigint;
BEGIN
  SELECT array_agg(event_id) INTO ids FROM (
    SELECT event_id FROM audit_events
    WHERE at < now() - make_interval(days => GREATEST(keep_days, 90))
    ORDER BY at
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
