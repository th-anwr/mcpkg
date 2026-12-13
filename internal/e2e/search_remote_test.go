package e2e

import (
	"context"
	"strings"
	"testing"

	"github.com/mcpkg/mcpkg/internal/discover"
	"github.com/mcpkg/mcpkg/internal/model"
	"github.com/mcpkg/mcpkg/internal/queue"
	"github.com/mcpkg/mcpkg/internal/sources"
	"github.com/mcpkg/mcpkg/internal/store"
)

// The dashboard's add-server dialog searches the catalogue for servers the
// gateway can reach: ones with a remote that speaks Streamable HTTP. The
// Remote filter keeps those, with their remotes, and leaves out SSE-only and
// package-only servers.
func TestSearchKeepsStreamableRemotes(t *testing.T) {
	conn := testDB(t)
	ctx := context.Background()
	st := store.New(conn)
	d := &discover.Discoverer{Store: st, Queue: queue.New(conn), EntryStage: "health", Log: quietLog()}
	for _, name := range []string{"remote-http", "remote-sse", "remote-none"} {
		if _, err := d.Upsert(ctx, sources.Candidate{Source: "pypi", Name: name, Version: "0.1", RepoURL: "https://github.com/acme/" + name,
			Packages: []model.Package{{RegistryType: "pypi", Identifier: name, Version: "0.1"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`UPDATE tools SET remotes = '[{"type":"sse","url":"https://sse.example.com/sse"},{"type":"streamable-http","url":"https://{tenant}.example.com/mcp"}]' WHERE name LIKE '%remote-http'`,
		`UPDATE tools SET remotes = '[{"type":"sse","url":"https://sse.example.com/sse"}]' WHERE name LIKE '%remote-sse'`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	got, total, err := st.Search(ctx, store.SearchParams{Remote: "streamable-http", Sort: "score"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range got {
		names = append(names, tool.Name)
	}
	if total != 1 || len(got) != 1 || !strings.HasSuffix(got[0].Name, "remote-http") {
		t.Fatalf("Search with Remote streamable-http = %v (total %d); want only the server with a Streamable HTTP remote", names, total)
	}
	if len(got[0].Remotes) != 2 || got[0].Remotes[1].URL != "https://{tenant}.example.com/mcp" {
		t.Errorf("the result's remotes = %+v; the dialog needs them to fill in the endpoint", got[0].Remotes)
	}
	if all, _, err := st.Search(ctx, store.SearchParams{Sort: "score"}); err != nil || len(all) != 3 {
		t.Errorf("Search without Remote = %d results (err %v); want all 3", len(all), err)
	}
}
