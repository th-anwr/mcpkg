-- Low items from the fix list.
--
-- N6: mcpkg_oauth_access_token matched any token, so a catalogue or owner
-- token presented at a workspace gateway came back with NULL workspace
-- columns and the gateway answered 500. It now matches gateway tokens only
-- (resource ''), so those tokens get 401.
-- Gate: TestM2_ForeignTokensGet401AtAGateway.
CREATE OR REPLACE FUNCTION mcpkg_oauth_access_token(p_hash bytea)
RETURNS TABLE (id bigint, workspace_id bigint, gateway_id bigint, principal_id bigint,
               access_expires_at timestamptz, revoked boolean)
LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, workspace_id, gateway_id, principal_id, access_expires_at, revoked_at IS NOT NULL
  FROM oauth_tokens WHERE access_hash = p_hash AND resource = '';
$$;

-- N7: nothing tied resource to the columns each kind of code and token
-- needs. A gateway row ('') names a workspace, gateway and principal; a
-- catalogue row names an account and nothing else; an owner row names an
-- owner gateway and nothing else; no other resource exists. A row that
-- doesn't fit can't be used, so any such row is deleted first.
-- Gate: TestM2_OAuthRowsMatchTheirResource.
DELETE FROM oauth_codes WHERE NOT (
  (resource = '' AND workspace_id IS NOT NULL AND gateway_id IS NOT NULL AND principal_id IS NOT NULL
    AND owner_gateway_id IS NULL AND account_id IS NULL)
  OR (resource = 'catalogue' AND workspace_id IS NULL AND gateway_id IS NULL AND principal_id IS NULL
    AND owner_gateway_id IS NULL AND account_id IS NOT NULL)
  OR (resource = 'owner' AND workspace_id IS NULL AND gateway_id IS NULL AND principal_id IS NULL
    AND owner_gateway_id IS NOT NULL AND account_id IS NULL));
DELETE FROM oauth_tokens WHERE NOT (
  (resource = '' AND workspace_id IS NOT NULL AND gateway_id IS NOT NULL AND principal_id IS NOT NULL
    AND owner_gateway_id IS NULL AND account_id IS NULL)
  OR (resource = 'catalogue' AND workspace_id IS NULL AND gateway_id IS NULL AND principal_id IS NULL
    AND owner_gateway_id IS NULL AND account_id IS NOT NULL)
  OR (resource = 'owner' AND workspace_id IS NULL AND gateway_id IS NULL AND principal_id IS NULL
    AND owner_gateway_id IS NOT NULL AND account_id IS NULL));
ALTER TABLE oauth_codes ADD CONSTRAINT oauth_codes_resource_shape CHECK (
  (resource = '' AND workspace_id IS NOT NULL AND gateway_id IS NOT NULL AND principal_id IS NOT NULL
    AND owner_gateway_id IS NULL AND account_id IS NULL)
  OR (resource = 'catalogue' AND workspace_id IS NULL AND gateway_id IS NULL AND principal_id IS NULL
    AND owner_gateway_id IS NULL AND account_id IS NOT NULL)
  OR (resource = 'owner' AND workspace_id IS NULL AND gateway_id IS NULL AND principal_id IS NULL
    AND owner_gateway_id IS NOT NULL AND account_id IS NULL));
ALTER TABLE oauth_tokens ADD CONSTRAINT oauth_tokens_resource_shape CHECK (
  (resource = '' AND workspace_id IS NOT NULL AND gateway_id IS NOT NULL AND principal_id IS NOT NULL
    AND owner_gateway_id IS NULL AND account_id IS NULL)
  OR (resource = 'catalogue' AND workspace_id IS NULL AND gateway_id IS NULL AND principal_id IS NULL
    AND owner_gateway_id IS NULL AND account_id IS NOT NULL)
  OR (resource = 'owner' AND workspace_id IS NULL AND gateway_id IS NULL AND principal_id IS NULL
    AND owner_gateway_id IS NOT NULL AND account_id IS NULL));

-- L1: the helpers that make ws_, evt_ and own_ ids hashed random(), which
-- isn't a cryptographic source. They now hash gen_random_uuid(), which is.
-- Each keeps its definition otherwise, its grants and its pinned
-- search_path. (Migration 011's one-off backfill of gw_ ids has already run.)
-- Gate: TestM1_PublicIdsUseAStrongRandomSource.
DO $$
DECLARE
  f regprocedure;
BEGIN
  FOR f IN
    SELECT p.oid::regprocedure FROM pg_proc p
    WHERE p.pronamespace = 'public'::regnamespace AND p.prosrc LIKE '%md5(random()::text%'
  LOOP
    EXECUTE replace(pg_get_functiondef(f), 'md5(random()::text', 'md5(gen_random_uuid()::text');
  END LOOP;
END $$;
