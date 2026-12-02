package stages

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mcpkg/mcpkg/internal/model"
	"github.com/mcpkg/mcpkg/internal/queue"
	"github.com/mcpkg/mcpkg/internal/sandbox"
)

func TestMCP1Only(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{"ModuleNotFoundError: No module named 'mcp.server.fastmcp'. This is mcp 2.x, where FastMCP was renamed to MCPServer", true},
		{"AttributeError: 'Server' object has no attribute 'list_tools'", true},
		{"ImportError: cannot import name 'FastMCP' from 'mcp.server' (/work/venv/lib/python3.11/site-packages/mcp/server/__init__.py)", true},
		{"ImportError: cannot import name 'McpError' from 'mcp.shared.exceptions' (/work/venv/lib/python3.11/site-packages/mcp/shared/exceptions.py)", true},
		{"ModuleNotFoundError: No module named 'httpx'", false},
		{"ImportError: cannot import name 'eval_type_backport' from 'pydantic._internal._typing_extra'", false},
		{"ImportError: cannot import name 'x' from 'mcpx'", false},
	}
	for _, c := range cases {
		if got := mcp1Only.MatchString(c.line); got != c.want {
			t.Errorf("%q: got %v, want %v", c.line, got, c.want)
		}
	}
}

func TestSiteOf(t *testing.T) {
	cases := []struct{ url, want string }{
		{"https://abby.usefulapi.io/mcp", "usefulapi.io"},
		{"https://7shifts.usefulapi.io/mcp", "usefulapi.io"},
		{"https://example.com/mcp", "example.com"},
		{"http://127.0.0.1:8080/mcp", "127.0.0.1"},
	}
	for _, c := range cases {
		if got := siteOf(c.url); got != c.want {
			t.Errorf("siteOf(%s) = %s, want %s", c.url, got, c.want)
		}
	}
}

// fakeRunner stands in for the Docker sandbox. For each job, start says what
// the server prints on stderr and whether it then speaks MCP or exits at once.
type fakeRunner struct {
	mu    sync.Mutex
	jobs  []sandbox.Job
	start func(job sandbox.Job) (stderr string, speaksMCP bool)
}

func (f *fakeRunner) Name() string { return "fake" }

func (f *fakeRunner) PathPlaceholder(sandbox.Job) string { return "/tmp/mcpkg-smoke" }

func (f *fakeRunner) Cleanup(sandbox.Job) {}

func (f *fakeRunner) Install(_ context.Context, job sandbox.Job) (string, string, error) {
	f.mu.Lock()
	f.jobs = append(f.jobs, job)
	f.mu.Unlock()
	return "demo-server", "", nil
}

func (f *fakeRunner) Start(_ context.Context, job sandbox.Job, _ string) (*sandbox.Process, error) {
	text, speaks := f.start(job)
	stderr := sandbox.NewLimitedBuffer(4096)
	_, _ = io.WriteString(stderr, text)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer outW.Close()
		if !speaks {
			_ = inR.Close() // exits at once, like a server that fails to import
			return
		}
		serveMCP(inR, outW)
	}()
	stop := func() { _ = inR.Close(); _ = outW.Close() }
	return sandbox.NewProcess(inW, outR, "demo-server", stderr, stop, func() error { <-done; return nil }), nil
}

// serveMCP answers initialize and tools/list like a minimal MCP server.
func serveMCP(r io.Reader, w io.Writer) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || len(req.ID) == 0 {
			continue // a notification
		}
		result := `{}`
		switch req.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"demo","version":"1.0.0"}}`
		case "tools/list":
			result = `{"tools":[{"name":"ping","inputSchema":{"type":"object"}}]}`
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", req.ID, result)
	}
}

func quietDeps() *Deps { return &Deps{Log: slog.New(slog.NewTextHandler(io.Discard, nil))} }

func TestSmokeRetriesWithMCP1(t *testing.T) {
	const mcp2 = "Traceback (most recent call last):\nModuleNotFoundError: No module named 'mcp.server.fastmcp'. This is mcp 2.x, where FastMCP was renamed to MCPServer"
	cases := []struct {
		name       string
		firstErr   string
		pinnedOK   bool
		wantStatus string
		wantPins   []string
		wantJobs   int
	}{
		{"starts with mcp<2", mcp2, true, "works", []string{"mcp<2"}, 2},
		{"fails either way", mcp2, false, "broken", nil, 2},
		{"another failure is not retried", "ModuleNotFoundError: No module named 'httpx'", true, "broken", nil, 1},
	}
	for _, c := range cases {
		f := &fakeRunner{start: func(job sandbox.Job) (string, bool) {
			if len(job.Extra) > 0 {
				return "", c.pinnedOK
			}
			return c.firstErr, false
		}}
		s := &Smoke{D: quietDeps(), Runner: f}
		tool := &model.Tool{ID: 42, Slug: "demo", Version: "1.0.0", Packages: []model.Package{{
			RegistryType: "pypi", Identifier: "demo-server", Version: "1.0.0", Transport: model.Transport{Type: "stdio"}}}}
		res := s.one(context.Background(), tool)
		sm, _ := res.Fields["smoke"].(*model.Smoke)
		if res.Err != nil || sm == nil {
			t.Fatalf("%s: err %v", c.name, res.Err)
		}
		if sm.Status != c.wantStatus || !slices.Equal(sm.Pins, c.wantPins) || len(f.jobs) != c.wantJobs {
			t.Errorf("%s: status %s, pins %v, %d installs; want %s, %v, %d", c.name, sm.Status, sm.Pins, len(f.jobs), c.wantStatus, c.wantPins, c.wantJobs)
		}
		if c.wantJobs == 2 && !slices.Equal(f.jobs[1].Extra, []string{"mcp<2"}) {
			t.Errorf("%s: the retry installed extra %v", c.name, f.jobs[1].Extra)
		}
		if c.wantStatus == "broken" && !strings.Contains(sm.LogTail, c.firstErr[strings.LastIndex(c.firstErr, "\n")+1:]) {
			t.Errorf("%s: the first failure should be kept, got log %q", c.name, sm.LogTail)
		}
	}
}

func TestSmokeDefersRateLimitedRemotes(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"title":"Error 1015: You are being rate limited"}`)
	}))
	defer srv.Close()
	s := &Smoke{D: quietDeps(), AllowPrivate: true, RemoteGap: time.Millisecond}
	tool := &model.Tool{ID: 7, Slug: "demo-remote", Remotes: []model.Remote{{Type: "streamable-http", URL: srv.URL + "/mcp"}}}
	for i := 1; i <= maxRateLimitRetries; i++ {
		res := s.one(context.Background(), tool)
		if _, ok := queue.AsRateLimited(res.Err); !ok {
			t.Fatalf("check %d: want a deferral, got err %v, status %v", i, res.Err, res.Fields["smoke_status"])
		}
		s.turns().next = map[string]time.Time{} // forget the pause so the next check calls the host
	}
	res := s.one(context.Background(), tool)
	sm, _ := res.Fields["smoke"].(*model.Smoke)
	if res.Err != nil || sm == nil || sm.Status != "skipped" || !strings.Contains(sm.Error, "429") {
		t.Fatalf("after %d deferrals: err %v, smoke %+v", maxRateLimitRetries, res.Err, sm)
	}
	if n := calls.Load(); n != maxRateLimitRetries+1 {
		t.Errorf("host called %d times, want %d", n, maxRateLimitRetries+1)
	}
	// While a site is paused, its other checks give the slot back without calling it.
	other := &model.Tool{ID: 8, Slug: "demo-remote-2", Remotes: []model.Remote{{Type: "streamable-http", URL: srv.URL + "/other"}}}
	if _, ok := queue.AsRateLimited(s.one(context.Background(), other).Err); !ok || calls.Load() != maxRateLimitRetries+1 {
		t.Errorf("a paused site was called again (%d calls)", calls.Load())
	}
}
