-- P7 (ADR-0014): an owner gateway goes with its account. Deleting an account
-- deletes its owner gateway, and with it the gateway's attachments and the
-- OAuth codes and tokens that act for it (their owner_gateway_id cascades),
-- so no token outlives its account. Gate: TestM3_OwnerGatewayGoesWithItsAccount.

-- A gateway whose account is already gone acts for no one. Drop such
-- gateways first, or the constraint can't be added.
DELETE FROM owner_gateways g
WHERE NOT EXISTS (SELECT 1 FROM accounts a WHERE a.id = g.owner_account_id);

ALTER TABLE owner_gateways
  ADD CONSTRAINT owner_gateways_owner_account_id_fkey
  FOREIGN KEY (owner_account_id) REFERENCES accounts(id) ON DELETE CASCADE;
