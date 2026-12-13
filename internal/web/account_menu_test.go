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
)

// oneSession is an authn.Store where every session cookie belongs to one
// account.
type oneSession struct{ a authn.Account }

func (o oneSession) UpsertAccount(context.Context, authn.Identity) (authn.Account, error) {
	return o.a, nil
}
func (oneSession) CreateSession(context.Context, int64, []byte, time.Time, string) error { return nil }
func (o oneSession) SessionAccount(context.Context, []byte, time.Time) (authn.Account, error) {
	return o.a, nil
}
func (oneSession) DeleteSession(context.Context, []byte) error { return nil }

// TestAccountMenu: signed in, the top bar has an account menu with the
// person's name and email, the dashboard, account settings, the privacy
// policy and sign-out, instead of an Account link. Signed out, it offers
// Sign in. /account opens the dashboard at its account settings page, which
// carries the catalogue connections (N3).
func TestAccountMenu(t *testing.T) {
	cfg := config.Config{SiteName: "mcpkg", SiteURL: "https://mcpkg.test"}
	s, err := New(cfg, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ada := authn.Account{ID: 7, IDP: "github", Email: "ada@example.com", Name: "Ada Lovelace"}
	s.Auth = authn.New([]*authn.Provider{authn.GitHub("id", "secret")}, oneSession{ada}, cfg.SiteURL, "key", nil)
	s.Console = http.NotFoundHandler() // any non-nil API turns the dashboard on
	get := func(path string, signedIn bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if signedIn {
			r.AddCookie(&http.Cookie{Name: authn.SessionCookie, Value: "session"})
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		return rec
	}

	page := get("/agents", true)
	body := page.Body.String()
	for _, want := range []string{"data-account-menu", "Ada Lovelace", "ada@example.com", `href="/console"`,
		`href="/console#account"`, `href="/privacy"`, `action="/signout"`} {
		if !strings.Contains(body, want) {
			t.Errorf("signed in, the top bar lacks %q", want)
		}
	}
	if strings.Contains(body, ">Account</a>") || strings.Contains(body, ">Sign in</a>") {
		t.Error("signed in, the top bar still shows an Account or Sign in link")
	}
	if cc := page.Header().Get("Cache-Control"); cc != "private" {
		t.Errorf("a page that names the signed-in account has Cache-Control %q; want private", cc)
	}

	out := get("/agents", false).Body.String()
	if strings.Contains(out, "data-account-menu") || !strings.Contains(out, `href="/account"`) || !strings.Contains(out, ">Sign in</a>") {
		t.Error("signed out, the top bar should offer Sign in, to /account, and no account menu")
	}

	acct := get("/account", true)
	b := acct.Body.String()
	if acct.Code != http.StatusOK || !strings.Contains(b, `<template id="catalogue-connections">`) || !strings.Contains(b, `src="/static/console.js?v=`) {
		t.Errorf("signed-in /account: HTTP %d; want the dashboard page with the catalogue connections list", acct.Code)
	}
	if cc := acct.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("/account has Cache-Control %q; want no-store", cc)
	}
	js := get("/static/console.js", false).Body.String()
	if !strings.Contains(js, "getElementById('catalogue-connections')") || !strings.Contains(js, "'/console#account'") {
		t.Error("console.js doesn't show the catalogue connections on its account settings page")
	}
}
