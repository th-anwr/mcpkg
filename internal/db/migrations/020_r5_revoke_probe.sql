-- R5: the member-credential probe helper is no longer used (R1/R6 replaced it
-- with scoped queries). REVOKE removes the default PUBLIC grant, so after
-- this only the function's owner can call it — not mcpkg_app, not tenants.

REVOKE EXECUTE ON FUNCTION mcpkg_member_credential_exists(bigint, bigint, bigint) FROM PUBLIC;
