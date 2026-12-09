-- R5: the member-credential probe helper is no longer used (R1/R6 replaced it
-- with scoped queries). It stays for compatibility but nobody outside the app
-- role may call it, so it can't probe across tenants.

REVOKE EXECUTE ON FUNCTION mcpkg_member_credential_exists(bigint, bigint, bigint) FROM PUBLIC;
