package e2e

import (
	"context"
	"database/sql"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// N3 gate (fix list), owned by the reviewer. It failed on main until
// catalogue tokens belonged to an account. It runs in the go job, which the
// deploy gate requires. If it fails, fix the code, not the gate.

// catalogueRevokeForm matches a form on the account page that revokes one
// catalogue connection.
var catalogueRevokeForm = regexp.MustCompile(`(?s)<form[^>]*action="/account/catalogue/revoke"[^>]*>.*?</form>`)

// TestM2_CatalogueTokensBelongToAnAccount checks catalogue connector tokens
// (ADR-0013) against the account that approved them. Each token records that
// account. The account page lists the account's own connections, by client
// name, with a form that revokes one: after it, the access token gets 401
// and the refresh token is refused. Another account can't revoke them, and
// deleting the account deletes its tokens.
func TestM2_CatalogueTokensBelongToAnAccount(t *testing.T) {
	a := newWebApp(t)
	ctx := context.Background()
	db := a.h.store.DB
	resource := a.site + "/mcp/catalogue"
	alice, bob := a.h.signIn("alice"), a.h.signIn("bob")
	var aliceID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM accounts WHERE idp = 'github' AND subject = 'alice'`).Scan(&aliceID); err != nil {
		t.Fatal(err)
	}
	tok := a.oauthToken(alice, resource)
	access, _ := tok["access_token"].(string)
	refresh, _ := tok["refresh_token"].(string)
	if code := postToolsList(t, resource, access); code != http.StatusOK {
		t.Fatalf("setup: alice's new catalogue token got HTTP %d at /mcp/catalogue", code)
	}
	var clientID string
	if err := db.QueryRowContext(ctx, `SELECT client_id FROM oauth_tokens WHERE resource = 'catalogue'`).Scan(&clientID); err != nil {
		t.Fatal(err)
	}

	// The token records its account.
	var owner sql.NullInt64
	err := db.QueryRowContext(ctx, `SELECT account_id FROM oauth_tokens WHERE resource = 'catalogue'`).Scan(&owner)
	switch {
	case err != nil && strings.Contains(err.Error(), "account_id"):
		t.Errorf("NOT BUILT (M2, fix list N3): catalogue tokens belong to no account; oauth_tokens has no account_id: %v", err)
	case err != nil:
		t.Fatal(err)
	case !owner.Valid || owner.Int64 != aliceID:
		t.Errorf("NOT BUILT (M2, fix list N3): alice's catalogue token has account_id %v; want %d, the account that approved it", owner, aliceID)
	}

	// Only alice's account page lists her connection, with a revoke form.
	if _, body := a.do(http.MethodGet, "/account", bob, "", ""); catalogueRevokeForm.Match(body) {
		t.Errorf("bob's account page offers to revoke a catalogue connection, but only alice has one")
	}
	resp, body := a.do(http.MethodGet, "/account", alice, "", "")
	form := catalogueRevokeForm.Find(body)
	if resp.StatusCode != http.StatusOK || form == nil || !strings.Contains(string(body), "Acceptance") {
		t.Errorf("NOT BUILT (M2, fix list N3): alice's account page (HTTP %d) doesn't list her catalogue connection by client name with a form that posts to /account/catalogue/revoke, so nobody can see or revoke catalogue tokens", resp.StatusCode)
	} else {
		fields := url.Values{}
		for _, m := range hiddenInput.FindAllStringSubmatch(string(form), -1) {
			fields.Set(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
		}
		a.do(http.MethodPost, "/account/catalogue/revoke", bob, "application/x-www-form-urlencoded", fields.Encode())
		if code := postToolsList(t, resource, access); code != http.StatusOK {
			t.Errorf("after bob posted alice's revoke form, her catalogue token got HTTP %d; another account must not revoke it", code)
		}
		if resp, _ := a.do(http.MethodPost, "/account/catalogue/revoke", alice, "application/x-www-form-urlencoded", fields.Encode()); resp.StatusCode >= 400 {
			t.Errorf("alice revoking her catalogue connection: HTTP %d", resp.StatusCode)
		}
		if code := postToolsList(t, resource, access); code != http.StatusUnauthorized {
			t.Errorf("after alice revoked her catalogue connection, its access token got HTTP %d; want 401", code)
		}
		renew := url.Values{}
		renew.Set("grant_type", "refresh_token")
		renew.Set("refresh_token", refresh)
		renew.Set("client_id", clientID)
		if resp, body := a.do(http.MethodPost, "/oauth/token", "", "application/x-www-form-urlencoded", renew.Encode()); resp.StatusCode == http.StatusOK {
			t.Errorf("after alice revoked her catalogue connection, its refresh token still renewed it: %s", body)
		}
		if _, body := a.do(http.MethodGet, "/account", alice, "", ""); catalogueRevokeForm.Match(body) {
			t.Errorf("alice's account page still lists the catalogue connection she revoked")
		}
	}

	// Deleting the account deletes its tokens: a fresh connection first.
	a.oauthToken(alice, resource)
	if _, err := db.ExecContext(ctx, `DELETE FROM workspaces WHERE created_by = $1`, aliceID); err != nil {
		t.Fatalf("delete alice's workspaces: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM accounts WHERE id = $1`, aliceID); err != nil {
		t.Fatalf("delete alice's account: %v", err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM oauth_tokens WHERE resource = 'catalogue'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("NOT BUILT (M2, fix list N3): alice's account is deleted, but %d catalogue token(s) she approved remain; give oauth_tokens an account_id that references accounts ON DELETE CASCADE", left)
	}
}
