package web

import (
	"net/http"
	"strconv"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/mcpauth"
)

// Website sign-in pages (ADR-0003). Every route answers 404 while sign-in is
// off, so the site behaves as before until OAuth credentials are configured.

func (s *Server) authStart(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		http.NotFound(w, r)
		return
	}
	s.Auth.Start(w, r)
}

func (s *Server) authCallback(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		http.NotFound(w, r)
		return
	}
	s.Auth.Callback(w, r)
}

func (s *Server) signin(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	next := authn.SafeNext(r.URL.Query().Get("next"))
	if _, ok := s.Auth.Current(r); ok {
		http.Redirect(w, r, next, http.StatusFound)
		return
	}
	d := s.base("Sign in", "Sign in to "+s.Cfg.SiteName+" with GitHub or Google.")
	d.Nav, d.Providers, d.Next = "account", s.Auth.Providers, next
	switch r.URL.Query().Get("error") {
	case "":
	case "cancelled":
		d.Error = "Sign-in was cancelled."
	default:
		d.Error = "Sign-in didn't complete. Please try again."
	}
	s.render(w, r, "signin", d)
}

// account is the dashboard opened at its account settings page: console.js
// sees the /account path and shows that page. Old links and sign-in's
// next=/account land there.
func (s *Server) account(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a, ok := s.Auth.Current(r)
	if !ok {
		http.Redirect(w, r, "/signin?next=/account", http.StatusFound)
		return
	}
	if s.Console == nil {
		http.NotFound(w, r)
		return
	}
	s.renderConsole(w, r, a, "Account settings")
}

// accountCatalogueRevoke revokes one of the signed-in account's catalogue
// connections (N3), then shows the account settings page again. A
// connection that isn't the account's own is left alone.
func (s *Server) accountCatalogueRevoke(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil || s.Store == nil {
		http.NotFound(w, r)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	a, ok := s.Auth.Current(r)
	if !ok {
		http.Redirect(w, r, "/signin?next=/account", http.StatusSeeOther)
		return
	}
	family, err := strconv.ParseInt(r.PostFormValue("family"), 10, 64)
	if err != nil {
		http.Error(w, "unknown connection", http.StatusBadRequest)
		return
	}
	if _, err := mcpauth.RevokeCatalogue(r.Context(), s.Store.DB, a.ID, family); err != nil {
		s.Log.Error("revoke catalogue connection", "err", err)
		http.Error(w, "Something went wrong. Please try again.", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

func (s *Server) signout(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		http.NotFound(w, r)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	s.Auth.SignOut(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// privacy is the privacy policy. Google requires one before it lets the
// sign-in client go into production.
func (s *Server) privacy(w http.ResponseWriter, r *http.Request) {
	d := s.base("Privacy", "What "+s.Cfg.SiteName+" collects and why.")
	d.Contact = s.Cfg.ContactEmail
	s.render(w, r, "privacy", d)
}

// consolePage is the workspace dashboard; console.js drives it through
// /api/v1/.
func (s *Server) consolePage(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil || s.Console == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a, ok := s.Auth.Current(r)
	if !ok {
		http.Redirect(w, r, "/signin?next=/console", http.StatusFound)
		return
	}
	s.renderConsole(w, r, a, "Dashboard")
}

// renderConsole writes the dashboard page. It carries the account's
// catalogue connections (N3) as plain forms that revoke one, which the
// account settings page shows; posting one comes back to /account.
func (s *Server) renderConsole(w http.ResponseWriter, r *http.Request, a authn.Account, title string) {
	d := s.base(title, "")
	d.Nav = "console" // the layout drops the footer and widens the top bar
	d.Account = &a
	if s.Store != nil {
		conns, err := mcpauth.CatalogueConnections(r.Context(), s.Store.DB, a.ID)
		if err != nil {
			s.Log.Error("list catalogue connections", "err", err)
			d.Error = "Your catalogue connections couldn't be loaded. Reload the page to try again."
		}
		d.Catalogue = conns
	}
	s.render(w, r, "console", d)
}

// invitePage accepts /invite#token. The token stays in the fragment, which
// browsers never send to the server, so it can't leak into logs.
func (s *Server) invitePage(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil || s.Console == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	d := s.base("Invitation", "")
	s.render(w, r, "invite", d)
}

// renderConsent shows the OAuth approval page (or why the app can't connect).
func (s *Server) renderConsent(w http.ResponseWriter, r *http.Request, c mcpauth.Consent) {
	d := s.base("Connect an app", "")
	d.OAuth = &c
	if c.RedirectOrigin != "" {
		w.Header().Set("Content-Security-Policy", cspHeader("'self' "+c.RedirectOrigin))
	}
	if c.Error != "" {
		d.Status = http.StatusBadRequest
	}
	s.render(w, r, "oauth", d)
}
