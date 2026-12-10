-- N3 (fix list): catalogue connector tokens (ADR-0013) belonged to no account.
-- Nobody could list or revoke them, and they outlived the account that
-- approved them. Now catalogue codes and tokens record that account, the
-- account page lists and revokes them, and deleting the account deletes them.
-- Catalogue codes and tokens issued before this name no account, so they're
-- deleted; their clients sign in again.
-- Gate: TestM2_CatalogueTokensBelongToAnAccount.
DELETE FROM oauth_codes WHERE resource = 'catalogue';
DELETE FROM oauth_tokens WHERE resource = 'catalogue';

ALTER TABLE oauth_codes ADD COLUMN account_id BIGINT REFERENCES accounts(id) ON DELETE CASCADE;
ALTER TABLE oauth_tokens ADD COLUMN account_id BIGINT REFERENCES accounts(id) ON DELETE CASCADE;
ALTER TABLE oauth_codes ADD CONSTRAINT oauth_codes_catalogue_account CHECK (resource <> 'catalogue' OR account_id IS NOT NULL);
ALTER TABLE oauth_tokens ADD CONSTRAINT oauth_tokens_catalogue_account CHECK (resource <> 'catalogue' OR account_id IS NOT NULL);
CREATE INDEX oauth_tokens_account ON oauth_tokens (account_id) WHERE account_id IS NOT NULL;
