-- ADR-0013: the catalogue connector (M2) is a first-class OAuth resource
-- with no workspace behind it. Codes and tokens for it carry resource
-- 'catalogue' and no workspace/gateway/principal; the composite foreign keys
-- pass on NULL (MATCH SIMPLE), so no constraint is dropped.

ALTER TABLE oauth_codes ADD COLUMN resource TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_codes ALTER COLUMN workspace_id DROP NOT NULL;
ALTER TABLE oauth_codes ALTER COLUMN gateway_id DROP NOT NULL;
ALTER TABLE oauth_codes ALTER COLUMN principal_id DROP NOT NULL;

ALTER TABLE oauth_tokens ADD COLUMN resource TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_tokens ALTER COLUMN workspace_id DROP NOT NULL;
ALTER TABLE oauth_tokens ALTER COLUMN gateway_id DROP NOT NULL;
ALTER TABLE oauth_tokens ALTER COLUMN principal_id DROP NOT NULL;

-- Catalogue access-token lookup, SECURITY DEFINER like the gateway one
-- (ADR-0009): the runtime role has no workspace scope here.
CREATE OR REPLACE FUNCTION mcpkg_catalogue_access_token(p_hash bytea)
RETURNS TABLE (access_expires_at timestamptz, revoked boolean)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT access_expires_at, revoked_at IS NOT NULL
  FROM oauth_tokens WHERE access_hash = p_hash AND resource = 'catalogue';
$$;
