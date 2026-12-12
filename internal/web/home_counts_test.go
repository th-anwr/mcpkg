package web

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/mcpkg/mcpkg/internal/config"
	"github.com/mcpkg/mcpkg/internal/store"
)

// TestHomeSplitsNotRun: the home page shows the servers the sandbox can't
// start and the ones still waiting for a start as two counts, instead of one
// "Not run" count that mixed them.
func TestHomeSplitsNotRun(t *testing.T) {
	s, err := New(config.Config{SiteName: "mcpkg", SiteURL: "http://x"}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	d := s.base("t", "")
	d.Nav = "home"
	d.Stats = store.Stats{Listed: 900, Verified: 805, Works: 300, NeedsKey: 40, Broken: 60, CantRun: 412, Waiting: 88, Pending: 95}
	var buf bytes.Buffer
	if err := s.pages["home"].ExecuteTemplate(&buf, "layout.html", d); err != nil {
		t.Fatal(err)
	}
	page := buf.String()
	for _, want := range []string{"Can't run</span><b>412</b>", "Waiting</span><b>88</b>", `class="skip"`, "95 not fully checked yet"} {
		if !strings.Contains(page, want) {
			t.Errorf("home page is missing %q", want)
		}
	}
	if strings.Contains(page, "Not run<") {
		t.Error("home page still shows the old combined Not run count")
	}
}
