// Gate for P7 (ADR-0014): an owner gateway, and the OAuth tokens that act for
// it, go with the account that owns it.
package e2e

import (
	"context"
	"testing"
)

func TestM3_OwnerGatewayGoesWithItsAccount(t *testing.T) {
	a := newM3App(t)
	alice := a.h.signIn("alice")
	ws, _ := a.m3Workspace(alice, "Mine")
	pub := a.m3Provision(alice)
	a.m3OwnerToken(alice, pub)

	ctx := context.Background()
	conn := a.h.store.DB
	var account, gateway int64
	if err := conn.QueryRowContext(ctx, `SELECT owner_account_id, id FROM owner_gateways WHERE public_id = $1`, pub).Scan(&account, &gateway); err != nil {
		t.Fatal(err)
	}
	var tokens int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM oauth_tokens WHERE owner_gateway_id = $1`, gateway).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if tokens == 0 {
		t.Fatalf("setup: no OAuth token in oauth_tokens acts for owner gateway %s", pub)
	}

	// Delete the account as an operator would: its workspace first, since a
	// workspace records the account that created it.
	if _, err := conn.ExecContext(ctx, `DELETE FROM workspaces WHERE id = $1`, ws); err != nil {
		t.Fatalf("delete the account's workspace: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM accounts WHERE id = $1`, account); err != nil {
		t.Fatalf("delete the account: %v", err)
	}

	var gateways int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM owner_gateways WHERE id = $1`, gateway).Scan(&gateways); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM oauth_tokens WHERE owner_gateway_id = $1`, gateway).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if gateways != 0 || tokens != 0 {
		t.Errorf("NOT BUILT (M3, P7): the account is deleted, but %d owner gateway row(s) and %d OAuth token(s) acting for it remain; owner_gateways.owner_account_id needs a foreign key to accounts with ON DELETE CASCADE", gateways, tokens)
	}
}
