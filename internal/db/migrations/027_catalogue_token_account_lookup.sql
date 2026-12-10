-- N4, second half (fix list: "limit per address now, per account after N3"):
-- the catalogue connector limits each account, so the access-token lookup
-- also returns the token's account. A function's result columns can't change
-- in place, so it's dropped and created again with the same grants as
-- before: runtime role only, search_path pinned. The columns the previous
-- release reads are unchanged, so it keeps working until it's replaced.
-- Gate: TestM2_CatalogueIsRateLimitedPerAccount.
DROP FUNCTION mcpkg_catalogue_access_token(bytea);
CREATE FUNCTION mcpkg_catalogue_access_token(p_hash bytea)
RETURNS TABLE (access_expires_at timestamptz, revoked boolean, account_id bigint)
LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT access_expires_at, revoked_at IS NOT NULL, account_id
  FROM oauth_tokens WHERE access_hash = p_hash AND resource = 'catalogue';
$$;
REVOKE EXECUTE ON FUNCTION mcpkg_catalogue_access_token(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION mcpkg_catalogue_access_token(bytea) TO mcpkg_app;
