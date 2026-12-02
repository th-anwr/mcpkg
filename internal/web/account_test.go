package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/config"
	"github.com/mcpkg/mcpkg/internal/mcpauth"
	"github.com/mcpkg/mcpkg/internal/policy"
)

// noSessions is an authn.Store with nobody signed in.
type noSessions struct{}

func (noSessions) UpsertAccount(context.Context, authn.Identity) (authn.Account, error) {
	return authn.Account{}, nil
}
func (noSessions) CreateSession(context.Context, int64, []byte, time.Time, string) error { return nil }
func (noSessions) SessionAccount(context.Context, []byte, time.Time) (authn.Account, error) {
	return authn.Account{}, authn.ErrNoSession
}
func (noSessions) DeleteSession(context.Context, []byte) error { return nil }

func TestSignInPages(t *testing.T) {
	cfg := config.Config{SiteName: "mcpkg", SiteURL: "https://mcpkg.test"}
	s, err := New(cfg, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	do := func(h http.Handler, method, path, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	off := s.Handler()
	for _, p := range []string{"/signin", "/account", "/auth/github/start"} {
		if rec := do(off, http.MethodGet, p, ""); rec.Code != http.StatusNotFound {
			t.Errorf("sign-in off: GET %s = %d, want 404", p, rec.Code)
		}
	}
	if strings.Contains(do(off, http.MethodGet, "/agents", "").Body.String(), `href="/account"`) {
		t.Error("the Account link must stay hidden while sign-in is off")
	}

	s.Auth = authn.New([]*authn.Provider{authn.GitHub("id", "secret")}, noSessions{}, cfg.SiteURL, "key", nil)
	on := s.Handler()
	page := do(on, http.MethodGet, "/signin?next=/account", "").Body.String()
	if !strings.Contains(page, "Continue with GitHub") || !strings.Contains(page, `href="/auth/github/start?next=%2faccount"`) ||
		strings.Contains(page, "Continue with Google") {
		t.Errorf("sign-in page offers the wrong providers:\n%s", page)
	}
	if rec := do(on, http.MethodGet, "/account", ""); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/signin?next=/account" {
		t.Errorf("signed-out /account: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := do(on, http.MethodPost, "/signout", "https://evil.example"); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site sign-out: %d, want 403", rec.Code)
	}
	if !strings.Contains(do(on, http.MethodGet, "/agents", "").Body.String(), `href="/account"`) {
		t.Error("the Account link should show while sign-in is on")
	}
}

func TestPrivacyPage(t *testing.T) {
	s, err := New(config.Config{SiteName: "mcpkg", SiteURL: "https://mcpkg.test"}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/privacy", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "mcpkg_session") || !strings.Contains(body, `href="/privacy"`) {
		t.Errorf("privacy page: HTTP %d\n%s", rec.Code, body)
	}
}

func TestConsolePages(t *testing.T) {
	cfg := config.Config{SiteName: "mcpkg", SiteURL: "https://mcpkg.test"}
	s, err := New(cfg, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	for _, p := range []string{"/console", "/invite"} {
		if rec := get(p); rec.Code != http.StatusNotFound {
			t.Errorf("sign-in off: GET %s = %d, want 404", p, rec.Code)
		}
	}
	s.Auth = authn.New([]*authn.Provider{authn.GitHub("id", "secret")}, noSessions{}, cfg.SiteURL, "key", nil)
	s.Console = http.NotFoundHandler() // any non-nil API turns the pages on
	if rec := get("/console"); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/signin?next=/console" {
		t.Errorf("signed-out console: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := get("/invite"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `src="/static/console.js?v=`+staticVersions["console.js"]+`"`) {
		t.Errorf("invite page: %d (the script URL must carry the file's version)", rec.Code)
	}
	js := get("/static/console.js")
	if js.Code != http.StatusOK || strings.Contains(js.Body.String(), "innerHTML") {
		t.Errorf("console.js: %d (and it must never use innerHTML)", js.Code)
	}
	// Check access explains every denial in words, with the rule that fixes it.
	for _, reason := range append([]string{"plan_required"}, policy.DenyReasons...) {
		if !strings.Contains(js.Body.String(), reason+": ") {
			t.Errorf("console.js does not explain the denial reason %s", reason)
		}
	}
}

func TestConsentWidensFormAction(t *testing.T) {
	s, err := New(config.Config{SiteName: "mcpkg", SiteURL: "https://mcpkg.test"}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Security-Policy", cspHeader("'self'"))
	s.renderConsent(rec, httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil),
		mcpauth.Consent{ClientName: "Claude", GatewayName: "Eng", WorkspaceName: "Acme", RedirectOrigin: "https://claude.ai"})
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' https://claude.ai") || !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("consent CSP: %q", csp)
	}
	if !strings.Contains(rec.Body.String(), `action="/oauth/authorize"`) {
		t.Error("consent form missing")
	}
}
