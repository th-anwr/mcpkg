package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mcpkg/mcpkg/internal/config"
)

// TestSearchRemoteParam: /api/search?remote=streamable-http keeps only
// servers reachable at a URL over that transport, and other values are
// ignored. The dashboard's add-server dialog searches the catalogue this
// way and won't save a URL that still has a {placeholder}.
func TestSearchRemoteParam(t *testing.T) {
	for raw, want := range map[string]string{
		"/api/search?q=x&remote=streamable-http": "streamable-http",
		"/api/search?q=x&remote=sse":             "sse",
		"/api/search?q=x&remote=stdio":           "",
		"/api/search?q=x":                        "",
	} {
		if got := searchParams(httptest.NewRequest(http.MethodGet, raw, nil)).Remote; got != want {
			t.Errorf("%s: Remote = %q, want %q", raw, got, want)
		}
	}
	s, err := New(config.Config{SiteName: "mcpkg", SiteURL: "https://mcpkg.test"}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/console.js", nil))
	js := rec.Body.String()
	for _, want := range []string{"/api/search?remote=streamable-http", "setCustomValidity", "Custom URL"} {
		if !strings.Contains(js, want) {
			t.Errorf("console.js lacks %q: the add-server dialog should search the catalogue first", want)
		}
	}
}
