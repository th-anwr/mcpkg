-- M1 (fix list): the SECURITY DEFINER helpers bypass row-level security, and
-- PUBLIC could execute them, so every role could, the tenant role a workspace
-- scope runs as included. Now:
--   - the runtime role mcpkg_app executes the helpers PUBLIC could, outside any
--     workspace scope, where the app calls them;
--   - inside a scope, the tenant role executes only mcpkg_audit_append;
--   - helpers that were already restricted stay that way
--     (mcpkg_member_credential_exists, R5);
--   - every helper pins search_path to public and then pg_temp, so a caller's
--     temporary tables can't stand in for the tables a helper reads.
-- Gate: TestM1_DefinerHelpersAreNotPublic.
DO $$
DECLARE
  f regprocedure;
  open_to_public boolean;
BEGIN
  FOR f, open_to_public IN
    SELECT p.oid::regprocedure,
      p.proacl IS NULL OR EXISTS (
        SELECT 1 FROM aclexplode(p.proacl) a WHERE a.grantee = 0 AND a.privilege_type = 'EXECUTE')
    FROM pg_proc p
    WHERE p.pronamespace = 'public'::regnamespace AND p.prosecdef
      AND NOT EXISTS (
        SELECT 1 FROM pg_depend d
        WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
  LOOP
    EXECUTE format('ALTER FUNCTION %s SET search_path = public, pg_temp', f);
    IF open_to_public THEN
      EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC', f);
      EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO mcpkg_app', f);
    END IF;
  END LOOP;
END $$;

GRANT EXECUTE ON FUNCTION mcpkg_audit_append(jsonb) TO mcpkg_tenant;
