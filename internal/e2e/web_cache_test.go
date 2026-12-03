package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"testing"

	"github.com/mcpkg/mcpkg/internal/config"
	"github.com/mcpkg/mcpkg/internal/db"
	"github.com/mcpkg/mcpkg/internal/discover"
	"github.com/mcpkg/mcpkg/internal/model"
	"github.com/mcpkg/mcpkg/internal/queue"
	"github.com/mcpkg/mcpkg/internal/sources"
	"github.com/mcpkg/mcpkg/internal/store"
	"github.com/mcpkg/mcpkg/internal/web"
)

// N34: the home page, /api/stats and /llms.txt share one catalog snapshot that
// is rebuilt at most once a minute, instead of scanning the whole tools table
// on every visit (about 3 seconds per visit with 185k tools).
func TestCatalogSnapshotIsShared(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	st := store.New(conn)
	d := &discover.Discoverer{Store: st, Queue: queue.New(conn), EntryStage: "health", Log: quietLog()}
	add := func(name string) {
		t.Helper()
		if _, err := d.Upsert(ctx, sources.Candidate{Source: "pypi", Name: name, Version: "0.1", RepoURL: "https://github.com/acme/" + name,
			Packages: []model.Package{{RegistryType: "pypi", Identifier: name, Version: "0.1"}}}); err != nil {
			t.Fatal(err)
		}
	}
	add("acme-one")
	srv, err := web.New(config.Load(), st, nil, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	total := func() int {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/stats", nil))
		var s struct{ Total int }
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &s) != nil {
			t.Fatalf("GET /api/stats = %d: %s", rec.Code, rec.Body.String())
		}
		return s.Total
	}
	if got := total(); got != 1 {
		t.Fatalf("total = %d, want 1", got)
	}

	add("acme-two")
	for _, path := range []string{"/", "/llms.txt"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
	}
	if got := total(); got != 1 {
		t.Errorf("total = %d right after a new tool, want the cached 1: the snapshot was rebuilt early", got)
	}
	if got, err := st.Stats(ctx); err != nil || got.Total != 2 {
		t.Errorf("store total = %d (%v), want 2: the cache must not hide data from the store itself", got.Total, err)
	}
	// N40: the per-source breakdown is counted on its own, off the snapshot path.
	if m, err := st.SourceCounts(ctx); err != nil || m["pypi"] != 2 {
		t.Errorf("source counts = %v (%v), want pypi: 2", m, err)
	}
}

// N40: SourceCounts reads tools.source_keys instead of the sources documents,
// so every discovery write of sources must keep source_keys in step.
func TestSourceKeysFollowSources(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	st := store.New(conn)
	d := &discover.Discoverer{Store: st, Queue: queue.New(conn), EntryStage: "health", Log: quietLog()}
	upsert := func(c sources.Candidate) discover.UpsertResult {
		t.Helper()
		res, err := d.Upsert(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	pkg := func(registryType, id string) []model.Package {
		return []model.Package{{RegistryType: registryType, Identifier: id, Version: "1.0.0"}}
	}

	// A new tool gets its first key; crawling it again does not repeat it.
	one := sources.Candidate{Source: "pypi", Name: "acme-one", Version: "1.0.0", Packages: pkg("pypi", "acme-one")}
	upsert(one)
	upsert(one)
	checkSourceKeys(t, conn, st, map[string]int{"pypi": 1})

	// A second source for the same tool adds its key.
	res := upsert(sources.Candidate{Source: "registry", Name: "io.github.acme/one", Version: "1.0.0", Packages: pkg("pypi", "acme-one")})
	if res.Created {
		t.Fatalf("registry entry should update the pypi tool: %+v", res)
	}
	checkSourceKeys(t, conn, st, map[string]int{"pypi": 1, "registry": 1})

	// Merging two tools keeps the keys of both.
	upsert(sources.Candidate{Source: "npm", Name: "@acme/two", Version: "1.0.0", Packages: pkg("npm", "@acme/two")})
	upsert(sources.Candidate{Source: "pypi", Name: "acme-two", Version: "1.0.0", Packages: pkg("pypi", "acme-two")})
	checkSourceKeys(t, conn, st, map[string]int{"npm": 1, "pypi": 2, "registry": 1})
	both := append(pkg("npm", "@acme/two"), pkg("pypi", "acme-two")...)
	res = upsert(sources.Candidate{Source: "registry", Name: "io.github.acme/two", Version: "1.0.0", Packages: both})
	if res.Merged != 1 {
		t.Fatalf("registry entry should merge the npm and pypi tools: %+v", res)
	}
	checkSourceKeys(t, conn, st, map[string]int{"npm": 1, "pypi": 2, "registry": 2})
}

// Migration 010 fills source_keys for the tools that existed before it,
// one range of 1000 ids per transaction.
func TestSourceKeysBackfill(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	st := store.New(conn)
	const version = "migrations/010_tool_source_keys.sql"
	forget := func() {
		t.Helper()
		if _, err := conn.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=$1`, version); err != nil {
			t.Fatal(err)
		}
	}
	// Go back to the schema before 010, with tools written by the old discovery.
	if _, err := conn.ExecContext(ctx, `ALTER TABLE tools DROP COLUMN source_keys`); err != nil {
		t.Fatal(err)
	}
	forget()
	for id, src := range map[int64]string{ // three batches apart, with empty ranges between
		1:    `{"pypi": {"name": "a"}}`,
		1000: `{"npm": {"name": "b"}, "registry": {"name": "b"}}`,
		1001: `{"github": {"name": "c"}}`,
		5000: `{"npm": {"name": "d"}, "pypi": {"name": "d"}, "registry": {"name": "d"}}`,
		5001: `{}`,
	} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO tools (id, slug, name, sources) VALUES ($1, $2, $2, $3::jsonb)`,
			id, fmt.Sprintf("tool-%d", id), src); err != nil {
			t.Fatal(err)
		}
	}
	applied, err := db.Migrate(ctx, conn)
	if err != nil || len(applied) != 1 || applied[0] != version {
		t.Fatalf("migrate applied %v (%v), want only %s", applied, err, version)
	}
	want := map[string]int{"github": 1, "npm": 2, "pypi": 2, "registry": 2}
	checkSourceKeys(t, conn, st, want)

	// A run that stopped part way is not recorded, so the next migrate runs
	// the whole file again.
	forget()
	if applied, err := db.Migrate(ctx, conn); err != nil || len(applied) != 1 {
		t.Fatalf("second migrate applied %v (%v), want %s again", applied, err, version)
	}
	checkSourceKeys(t, conn, st, want)
}

// checkSourceKeys fails unless every tool's source_keys lists the keys of its
// sources document, in jsonb_object_keys order, and SourceCounts gives want.
func checkSourceKeys(t *testing.T, conn *sql.DB, st *store.Store, want map[string]int) {
	t.Helper()
	rows, err := conn.Query(`SELECT slug, source_keys::text, ARRAY(SELECT jsonb_object_keys(sources))::text FROM tools
		WHERE source_keys IS DISTINCT FROM ARRAY(SELECT jsonb_object_keys(sources))`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var slug, got, keys string
		if err := rows.Scan(&slug, &got, &keys); err != nil {
			t.Fatal(err)
		}
		t.Errorf("tool %s: source_keys = %s, want %s from sources", slug, got, keys)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got, err := st.SourceCounts(context.Background()); err != nil || !maps.Equal(got, want) {
		t.Errorf("source counts = %v (%v), want %v", got, err, want)
	}
}
