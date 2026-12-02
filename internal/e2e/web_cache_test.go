package e2e

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/mcpkg/mcpkg/internal/config"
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
