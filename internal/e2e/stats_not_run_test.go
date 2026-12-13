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

// The home page splits the listed servers that weren't smoke-tested into two
// counts: the ones the sandbox can't start (smoke_status 'skipped') and the
// ones still queued for a start (smoke_status 'pending'). Both count listed
// servers only, and Pending keeps its meaning: checks not all finished.
func TestStatsSplitNotRun(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	st := store.New(conn)
	d := &discover.Discoverer{Store: st, Queue: queue.New(conn), EntryStage: "health", Log: quietLog()}
	for _, name := range []string{"split-works", "split-skipped", "split-waiting", "split-hidden-skipped", "split-hidden-waiting"} {
		if _, err := d.Upsert(ctx, sources.Candidate{Source: "pypi", Name: name, Version: "0.1", RepoURL: "https://github.com/acme/" + name,
			Packages: []model.Package{{RegistryType: "pypi", Identifier: name, Version: "0.1"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`UPDATE tools SET verified_at = now(), smoke_status = 'works' WHERE name LIKE '%split-works'`,
		`UPDATE tools SET verified_at = now(), smoke_status = 'skipped' WHERE name LIKE '%split-skipped' OR name LIKE '%split-hidden-skipped'`,
		`UPDATE tools SET visibility = 'hidden' WHERE name LIKE '%split-hidden-%'`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.Counts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Listed != 3 || got.Works != 1 || got.CantRun != 1 || got.Waiting != 1 || got.Pending != 1 {
		t.Errorf("counts = %+v; want listed 3, works 1, can't run 1, waiting 1, pending 1", got)
	}
	if sum := got.Works + got.NeedsKey + got.Broken + got.CantRun + got.Waiting; sum != got.Listed {
		t.Errorf("the five home page counts add up to %d; want every listed server, %d", sum, got.Listed)
	}
}
