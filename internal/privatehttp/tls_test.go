package privatehttp

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNoTLSCannotImpersonateWorkload(t *testing.T) {
	called := false
	h := OnlyURI("spiffe://mcpkg/gateway", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	r := httptest.NewRequest("POST", "http://broker.invalid/mcp/x", nil)
	r.Header.Set("X-Workload-Identity", "spiffe://mcpkg/gateway")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 || called {
		t.Fatal("header impersonation accepted")
	}
}
