// Gate for M1 in the fix list: the SECURITY DEFINER helpers bypass row-level
// security, so no role may execute them by default. The runtime role
// mcpkg_app executes them outside any workspace scope; inside a scope, the
// tenant role executes only mcpkg_audit_append. Each helper pins search_path
// to public and then pg_temp, so a caller's temporary tables can't stand in
// for the tables it reads.
package e2e

import (
	"context"
	"strings"
	"testing"
)

func TestM1_DefinerHelpersAreNotPublic(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	rows, err := conn.QueryContext(ctx, `SELECT p.proname, p.oid::regprocedure::text,
		p.proacl IS NULL OR EXISTS (SELECT 1 FROM aclexplode(p.proacl) a WHERE a.grantee = 0 AND a.privilege_type = 'EXECUTE'),
		EXISTS (SELECT 1 FROM unnest(p.proconfig) c WHERE replace(c, ' ', '') = 'search_path=public,pg_temp'),
		has_function_privilege('mcpkg_tenant', p.oid, 'EXECUTE'),
		has_function_privilege('mcpkg_app', p.oid, 'EXECUTE')
		FROM pg_proc p
		WHERE p.pronamespace = 'public'::regnamespace AND p.prosecdef
		AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
		ORDER BY 2`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var public, unpinned, tenant, app []string
	helpers := 0
	for rows.Next() {
		var name, signature string
		var isPublic, pinned, byTenant, byApp bool
		if err := rows.Scan(&name, &signature, &isPublic, &pinned, &byTenant, &byApp); err != nil {
			t.Fatal(err)
		}
		helpers++
		if isPublic {
			public = append(public, signature)
		}
		if !pinned {
			unpinned = append(unpinned, signature)
		}
		if byTenant != (name == "mcpkg_audit_append") {
			tenant = append(tenant, signature)
		}
		if !byApp && name != "mcpkg_member_credential_exists" {
			app = append(app, signature)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if helpers == 0 {
		t.Fatal("setup: no SECURITY DEFINER function in schema public")
	}
	if len(public) > 0 {
		t.Errorf("NOT BUILT (M1, fix list M1): PUBLIC, and so every role, can execute %d of the %d SECURITY DEFINER helpers: %s. Revoke EXECUTE from PUBLIC and grant it to mcpkg_app", len(public), helpers, strings.Join(public, ", "))
	}
	if len(unpinned) > 0 {
		t.Errorf("NOT BUILT (M1, fix list M1): %d SECURITY DEFINER helpers don't pin search_path to public, pg_temp, so a caller's temporary tables come first: %s", len(unpinned), strings.Join(unpinned, ", "))
	}
	if len(tenant) > 0 {
		t.Errorf("NOT BUILT (M1, fix list M1): inside a workspace scope the tenant role must execute mcpkg_audit_append and no other helper; these are wrong: %s", strings.Join(tenant, ", "))
	}
	if len(app) > 0 {
		t.Errorf("the runtime role mcpkg_app can't execute helpers the app calls: %s", strings.Join(app, ", "))
	}

	// The gate as the fix list states it: under the tenant role, calling a
	// helper that takes an account id fails.
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL ROLE mcpkg_tenant`); err != nil {
		t.Fatal(err)
	}
	_, err = tx.ExecContext(ctx, `SELECT mcpkg_owned_workspace_count(1)`)
	if err == nil {
		t.Errorf("NOT BUILT (M1, fix list M1): under SET ROLE mcpkg_tenant, mcpkg_owned_workspace_count(1) answered for account 1")
	} else if !strings.Contains(err.Error(), "permission denied for function") {
		t.Errorf("under SET ROLE mcpkg_tenant, mcpkg_owned_workspace_count(1) failed with %v; want permission denied", err)
	}
}
