-- Reviewer P2/P3 fixes: owner-gateway lookups by id for the OAuth exchange
-- and for resolving the owner's principal in a workspace.

CREATE OR REPLACE FUNCTION mcpkg_owner_gateway_account_for_id(p_id bigint)
RETURNS bigint
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT owner_account_id FROM owner_gateways WHERE id = p_id;
$$;

CREATE OR REPLACE FUNCTION mcpkg_owner_gateway_public_for_id(p_id bigint)
RETURNS text
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
  SELECT public_id FROM owner_gateways WHERE id = p_id;
$$;
