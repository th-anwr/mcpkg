package e2e

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/console"
)

// Row-level security must keep each workspace's rows invisible and
// unwritable from another workspace's scope.
func TestTenantRowLevelSecurity(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	one := func(q string, args ...any) int64 {
		t.Helper()
		var v int64
		if err := db.QueryRowContext(ctx, q, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return v
	}
	newWorkspace := func(name string) (ws, owner int64) {
		acct := one(`INSERT INTO accounts (idp, subject, display_name) VALUES ('test', $1, $1) RETURNING id`, name)
		ws = one(`INSERT INTO workspaces (public_id, name, created_by, trial_ends_at) VALUES ($1, $1, $2, now() + interval '30 days') RETURNING id`, "ws-"+name, acct)
		owner = one(`INSERT INTO principals (workspace_id, kind, account_id, role) VALUES ($1, 'member', $2, 'owner') RETURNING id`, ws, acct)
		return ws, owner
	}
	wa, _ := newWorkspace("a")
	wb, pb := newWorkspace("b")
	connB := one(`INSERT INTO connections (workspace_id, owner_id, scope, name, endpoint_url, custody_mode)
		VALUES ($1, $2, 'workspace', 'github', 'https://api.example.com/mcp', 'managed') RETURNING id`, wb, pb)
	count := func(tx *sql.Tx, q string, args ...any) int {
		t.Helper()
		var n int
		if err := tx.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}

	err := console.InWorkspace(ctx, db, wa, func(tx *sql.Tx) error {
		for q, want := range map[string]int{
			`SELECT count(*) FROM workspaces`:  1,
			`SELECT count(*) FROM principals`:  1,
			`SELECT count(*) FROM accounts`:    1,
			`SELECT count(*) FROM connections`: 0,
		} {
			if got := count(tx, q); got != want {
				t.Errorf("in workspace A, %s = %d, want %d", q, got, want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = console.InWorkspace(ctx, db, wa, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO member_groups (workspace_id, name) VALUES ($1, 'sneaky')`, wb)
		return err
	})
	if err == nil {
		t.Error("a row for workspace B was written from workspace A's scope")
	}
	err = console.InWorkspace(ctx, db, wa, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE connections SET name = 'stolen' WHERE id = $1`, connB)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 0 {
			t.Errorf("updated %d of workspace B's rows from A's scope", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = console.InWorkspace(ctx, db, wa, func(tx *sql.Tx) error {
		var n int
		return tx.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&n)
	})
	if err == nil {
		t.Error("the tenant role can read sessions")
	}
	err = console.InWorkspace(ctx, db, 0, func(tx *sql.Tx) error {
		if got := count(tx, `SELECT count(*) FROM principals`); got != 0 {
			t.Errorf("with no workspace in scope, %d principals are visible", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestConsoleWorkspacesAndInvites(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	store := authn.DBStore{DB: db}
	auth := authn.New([]*authn.Provider{authn.GitHub("id", "secret")}, store, "https://mcpkg.test", "key", nil)
	api := console.New(db, auth, "https://mcpkg.test", nil)

	signIn := func(name string) string {
		acct, err := store.UpsertAccount(ctx, authn.Identity{IDP: "github", Subject: name, Name: name, Email: name + "@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		raw := "session-" + name
		h := sha256.Sum256([]byte(raw))
		if err := store.CreateSession(ctx, acct.ID, h[:], time.Now().Add(time.Hour), ""); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	alice, bob, carol := signIn("alice"), signIn("bob"), signIn("carol")

	call := func(who, method, path, body, origin string) (int, map[string]any) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		r := httptest.NewRequest(method, "https://mcpkg.test"+path, rd)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if origin == "" {
			origin = "https://mcpkg.test"
		}
		r.Header.Set("Origin", origin)
		if who != "" {
			r.AddCookie(&http.Cookie{Name: authn.SessionCookie, Value: who})
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, r)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if code, _ := call("", http.MethodGet, "/api/v1/me", "", ""); code != http.StatusUnauthorized {
		t.Errorf("signed-out /me: %d, want 401", code)
	}
	code, ws := call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"Acme"}`, "")
	if code != http.StatusCreated {
		t.Fatalf("create workspace: %d %v", code, ws)
	}
	id, _ := ws["id"].(string)
	if p, _ := ws["plan"].(map[string]any); p["state"] != "trial" || p["seat_limit"] != float64(10) || p["monthly_price_cents"] != float64(500) {
		t.Errorf("a new workspace starts the free month with 10 seats: %v", ws["plan"])
	}
	if code, _ := call(alice, http.MethodPost, "/api/v1/workspaces", `{"name":"x"}`, "https://evil.example"); code != http.StatusForbidden {
		t.Errorf("cross-site create: %d, want 403", code)
	}

	code, inv := call(alice, http.MethodPost, "/api/v1/workspaces/"+id+"/invites", `{"role":"member"}`, "")
	link, _ := inv["url"].(string)
	token := link[strings.Index(link, "#")+1:]
	if code != http.StatusCreated || !strings.HasPrefix(link, "https://mcpkg.test/invite#") || token == "" {
		t.Fatalf("invite: %d %v", code, inv)
	}
	if code, _ := call(carol, http.MethodGet, "/api/v1/workspaces/"+id, "", ""); code != http.StatusNotFound {
		t.Errorf("a non-member can see the workspace: %d", code)
	}
	if code, out := call(bob, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+token+`"}`, ""); code != http.StatusOK || out["workspace"] != id {
		t.Fatalf("accept: %d %v", code, out)
	}
	if code, _ := call(carol, http.MethodPost, "/api/v1/invites/accept", `{"token":"`+token+`"}`, ""); code != http.StatusGone {
		t.Errorf("a used invitation worked again: %d, want 410", code)
	}
	if code, _ := call(bob, http.MethodPost, "/api/v1/workspaces/"+id+"/invites", `{}`, ""); code != http.StatusForbidden {
		t.Errorf("a plain member could invite: %d, want 403", code)
	}

	code, detail := call(bob, http.MethodGet, "/api/v1/workspaces/"+id, "", "")
	members, _ := detail["members"].([]any)
	invites, _ := detail["invites"].([]any)
	if code != http.StatusOK || len(members) != 2 || detail["role"] != "member" || len(invites) != 0 {
		t.Errorf("workspace as bob: %d %v", code, detail)
	}
	if _, me := call(bob, http.MethodGet, "/api/v1/me", "", ""); len(me["workspaces"].([]any)) != 1 {
		t.Errorf("bob's workspaces: %v", me)
	}

	// Fill the free month's 10 seats; the next invitation is refused.
	var wsID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM workspaces WHERE public_id = $1`, id).Scan(&wsID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		var acct int64
		if err := db.QueryRowContext(ctx, `INSERT INTO accounts (idp, subject) VALUES ('test', $1) RETURNING id`, fmt.Sprint("filler", i)).Scan(&acct); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO principals (workspace_id, kind, account_id) VALUES ($1, 'member', $2)`, wsID, acct); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := call(alice, http.MethodPost, "/api/v1/workspaces/"+id+"/invites", `{}`, ""); code != http.StatusConflict {
		t.Errorf("invitation past the seat limit: %d %v, want 409", code, out)
	}
}
