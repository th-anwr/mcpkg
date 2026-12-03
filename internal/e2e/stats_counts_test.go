package e2e

import (
	"context"
	"testing"

	"github.com/mcpkg/mcpkg/internal/discover"
	"github.com/mcpkg/mcpkg/internal/model"
	"github.com/mcpkg/mcpkg/internal/queue"
	"github.com/mcpkg/mcpkg/internal/sources"
	"github.com/mcpkg/mcpkg/internal/store"
)

// The home page cards count listed servers only. A hidden entry that was
// checked must not make "fully checked" exceed "servers listed", and a hidden
// one still waiting must not count as waiting.
func TestStatsCountListedTools(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	st := store.New(conn)
	d := &discover.Discoverer{Store: st, Queue: queue.New(conn), EntryStage: "health", Log: quietLog()}
	for _, name := range []string{"acme-shown", "acme-waiting", "acme-hidden-checked", "acme-hidden-waiting"} {
		if _, err := d.Upsert(ctx, sources.Candidate{Source: "pypi", Name: name, Version: "0.1", RepoURL: "https://github.com/acme/" + name,
			Packages: []model.Package{{RegistryType: "pypi", Identifier: name, Version: "0.1"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`UPDATE tools SET verified_at = now(), smoke_status = 'works' WHERE name LIKE '%acme-shown' OR name LIKE '%acme-hidden-checked'`,
		`UPDATE tools SET visibility = 'hidden' WHERE name LIKE '%acme-hidden-%'`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.Counts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != 4 || got.Listed != 2 || got.Verified != 1 || got.Works != 1 || got.Pending != 1 {
		t.Errorf("counts = %+v; want total 4, listed 2, verified 1, works 1, pending 1", got)
	}
}
