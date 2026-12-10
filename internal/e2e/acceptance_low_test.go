package e2e

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lib/pq"
)

// Low-severity gates (fix list section 6), owned by the reviewer. They failed
// on main until N6, N7, N8 and L1 were fixed. They run in the go job, which
// the deploy gate requires. If one fails, fix the code, not the gate.

// TestM2_ForeignTokensGet401AtAGateway (N6): a catalogue or owner OAuth
// token presented at a workspace gateway is refused with 401, not a 500.
func TestM2_ForeignTokensGet401AtAGateway(t *testing.T) {
	a := newM3App(t)
	alice := a.h.signIn("alice")
	wsID, base := a.m3Workspace(alice, "Mine")
	_, gateway := a.m3GatewayToken(alice, base, wsID)
	catalogue, _ := a.oauthToken(alice, a.site+"/mcp/catalogue")["access_token"].(string)
	owner := a.m3OwnerToken(alice, a.m3Provision(alice))
	if code := postToolsList(t, gateway, catalogue); code != http.StatusUnauthorized {
		t.Errorf("NOT BUILT (M2, fix list N6): a catalogue token at the workspace gateway got HTTP %d; want 401. mcpkg_oauth_access_token must match gateway tokens only (resource = '')", code)
	}
	if code := postToolsList(t, gateway, owner); code != http.StatusUnauthorized {
		t.Errorf("NOT BUILT (M2, fix list N6): an owner gateway token at the workspace gateway got HTTP %d; want 401. mcpkg_oauth_access_token must match gateway tokens only (resource = '')", code)
	}
}

// TestM2_OAuthRowsMatchTheirResource (N7): the database refuses an OAuth code
// or token whose columns don't fit its resource. A gateway row (empty
// resource) names a workspace, gateway and principal; a catalogue row names
// an account and no workspace; an owner row names an owner gateway; no other
// resource exists.
func TestM2_OAuthRowsMatchTheirResource(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, `INSERT INTO oauth_clients (client_id, redirect_uris) VALUES ('n7-client', '{}')`); err != nil {
		t.Fatal(err)
	}
	// Each row: what is wrong with it, then the columns and values it adds.
	rows := [][3]string{
		{"a gateway row (resource '') with no workspace, gateway or principal", "resource", "''"},
		{"a catalogue row that names a workspace", "resource, workspace_id", "'catalogue', 7"},
		{"an owner row with no owner gateway", "resource", "'owner'"},
		{"a row for an unknown resource", "resource", "'elsewhere'"},
	}
	n := 0
	for _, row := range rows {
		for _, table := range []string{"oauth_codes", "oauth_tokens"} {
			n++
			var err error
			if table == "oauth_codes" {
				_, err = conn.ExecContext(ctx, `INSERT INTO oauth_codes (code_hash, client_id, redirect_uri, code_challenge, expires_at, `+row[1]+`)
					VALUES ($1, 'n7-client', 'http://127.0.0.1:9/cb', 'x', now(), `+row[2]+`)`, []byte(fmt.Sprintf("n7-code-%d", n)))
			} else {
				_, err = conn.ExecContext(ctx, `INSERT INTO oauth_tokens (client_id, access_hash, refresh_hash, access_expires_at, refresh_expires_at, `+row[1]+`)
					VALUES ('n7-client', $1, $2, now(), now(), `+row[2]+`)`, []byte(fmt.Sprintf("n7-access-%d", n)), []byte(fmt.Sprintf("n7-refresh-%d", n)))
			}
			var pe *pq.Error
			switch {
			case err == nil:
				t.Errorf("NOT BUILT (M2, fix list N7): %s accepted %s; add a CHECK that ties resource to its columns", table, row[0])
			case !errors.As(err, &pe) || pe.Code != "23514":
				t.Errorf("NOT BUILT (M2, fix list N7): %s refused %s, but not with a CHECK violation: %v", table, row[0], err)
			}
		}
	}
}

// TestM2_CatalogueSearchIsLiteralAndLabelled (N8): the catalogue connector
// matches "_" literally, cuts long text between characters, and labels the
// descriptions that publishers wrote.
func TestM2_CatalogueSearchIsLiteralAndLabelled(t *testing.T) {
	a := newWebApp(t)
	ctx := context.Background()
	db := a.h.store.DB
	e := string(rune(0xe9)) // a character two bytes long in UTF-8
	// 299 one-byte characters, then two-byte characters across bytes 300 and
	// 500, where search and describe cut descriptions.
	long := strings.Repeat("a", 299) + e + strings.Repeat("b", 198) + e + " tail"
	for _, tool := range [][2]string{{"uscore-a_b", "underscore probe"}, {"uscore-axb", "wildcard probe"}, {"longdesc-probe", long}} {
		if _, err := db.ExecContext(ctx, `INSERT INTO tools (slug, name, description, repo_url, visibility) VALUES ($1, $1, $2, $3, 'listed')`,
			tool[0], tool[1], "https://github.com/example/"+tool[0]); err != nil {
			t.Fatal(err)
		}
	}
	resource := a.site + "/mcp/catalogue"
	access, _ := a.oauthToken(a.h.signIn("carol"), resource)["access_token"].(string)
	s := mcpSession(t, resource, access)

	text, failed := callTool(ctx, s, "catalogue_search", map[string]any{"query": "a_b"})
	if failed || !strings.Contains(text, "uscore-a_b") {
		t.Fatalf("catalogue_search for \"a_b\" should find uscore-a_b: %q (failed=%v)", text, failed)
	}
	if strings.Contains(text, "uscore-axb") {
		t.Errorf("NOT BUILT (M2, fix list N8): catalogue_search for \"a_b\" also found uscore-axb; escape _ in the LIKE pattern")
	}

	publisher := regexp.MustCompile(`(?i)publisher`)
	text, failed = callTool(ctx, s, "catalogue_search", map[string]any{"query": "longdesc"})
	if failed || !strings.Contains(text, "longdesc-probe") {
		t.Fatalf("catalogue_search for \"longdesc\" should find longdesc-probe: %q (failed=%v)", text, failed)
	}
	if strings.ContainsRune(text, utf8.RuneError) {
		t.Errorf("NOT BUILT (M2, fix list N8): catalogue_search cut a description inside a character, which reached the client as U+FFFD; cut between characters")
	}
	if !publisher.MatchString(text) {
		t.Errorf("NOT BUILT (M2, fix list N8): catalogue_search returns descriptions without saying that the publisher wrote them: %.200q", text)
	}
	text, failed = callTool(ctx, s, "catalogue_server", map[string]any{"name": "longdesc-probe"})
	if failed || !strings.Contains(text, "longdesc-probe") {
		t.Fatalf("catalogue_server for longdesc-probe: %q (failed=%v)", text, failed)
	}
	if strings.ContainsRune(text, utf8.RuneError) {
		t.Errorf("NOT BUILT (M2, fix list N8): catalogue_server cut a description inside a character, which reached the client as U+FFFD; cut between characters")
	}
	if !publisher.MatchString(text) {
		t.Errorf("NOT BUILT (M2, fix list N8): catalogue_server returns a description without saying that the publisher wrote it: %.200q", text)
	}

	// A query longer than the 200 bytes searched is cut between characters too.
	if text, failed := callTool(ctx, s, "catalogue_search", map[string]any{"query": strings.Repeat("q", 199) + e}); failed {
		t.Errorf("NOT BUILT (M2, fix list N8): a 201-byte query whose last character crosses byte 200 failed: %q", text)
	}
}

// TestM1_PublicIdsUseAStrongRandomSource (L1): no database function makes
// ids from md5(random()), which isn't a cryptographic source, and the audit
// helper still makes distinct evt_ ids.
func TestM1_PublicIdsUseAStrongRandomSource(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	rows, err := conn.QueryContext(ctx, `SELECT p.proname FROM pg_proc p
		WHERE p.pronamespace = 'public'::regnamespace AND p.prosrc LIKE '%md5(random()%' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var weak []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		weak = append(weak, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if len(weak) > 0 {
		t.Errorf("NOT BUILT (M1, fix list L1): %s make ids from md5(random()), which isn't a cryptographic source; use gen_random_uuid() or crypto/rand", strings.Join(weak, ", "))
	}

	format := regexp.MustCompile(`^evt_[0-9a-f]{24}$`)
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		var id string
		if err := conn.QueryRowContext(ctx, `SELECT mcpkg_audit_append('{"action": "l1.gate"}'::jsonb)`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if !format.MatchString(id) || seen[id] {
			t.Errorf("mcpkg_audit_append made the id %q; want a new evt_ and 24 hex digits each time", id)
		}
		seen[id] = true
	}
}
