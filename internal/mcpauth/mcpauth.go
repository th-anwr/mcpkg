// Package mcpauth is the OAuth 2.1 authorization server for MCP clients
// (ADR-0005). It follows the MCP authorization spec:
//   - protected-resource metadata (RFC 9728) for each gateway;
//   - authorization-server metadata (RFC 8414);
//   - dynamic client registration (RFC 7591) for public clients;
//   - the authorization-code flow with PKCE S256;
//   - resource indicators (RFC 8707), which bind every code and token to one
//     gateway.
//
// People approve a client with their website session (ADR-0003). Only hashes
// of codes and tokens are stored.
package mcpauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/console"
	"github.com/mcpkg/mcpkg/internal/plan"
	"github.com/mcpkg/mcpkg/internal/ratelimit"
)

const (
	AccessPrefix  = "mcpkg_oat_"
	refreshPrefix = "mcpkg_ort_"
	accessTTL     = 15 * time.Minute // handoff S5: down from one hour; refresh rotation is the long-lived path
	refreshTTL    = 30 * 24 * time.Hour
	codeTTL       = 10 * time.Minute
	scope         = "mcp"
)

// ErrInvalidToken means an access token is unknown, expired or revoked.
var ErrInvalidToken = errors.New("mcpauth: invalid token")

// Consent is what the approval page shows. Error, when set, replaces the
// approval form.
type Consent struct {
	ClientName, GatewayName, WorkspaceName, AccountName string
	Params                                              map[string]string
	Error                                               string
	// RedirectOrigin is the CSP source for the client's redirect URI. The
	// page's form-action must allow it, because browsers block a redirect
	// after a form submission to any origin form-action doesn't list.
	RedirectOrigin string
}

// Server serves the discovery documents and the OAuth endpoints.
type Server struct {
	DB      *sql.DB
	Auth    *authn.Service
	SiteURL string
	Log     *slog.Logger
	Now     func() time.Time
	Render  func(w http.ResponseWriter, r *http.Request, c Consent)

	// Per client IP: registrations are cheap to abuse, so they get the
	// tightest limit.
	regLimit, tokenLimit, authLimit *ratelimit.Limiter
}

// New returns a Server, or nil without a database or sign-in.
func New(db *sql.DB, auth *authn.Service, siteURL string, log *slog.Logger, render func(http.ResponseWriter, *http.Request, Consent)) *Server {
	if db == nil || auth == nil {
		return nil
	}
	return &Server{DB: db, Auth: auth, SiteURL: strings.TrimRight(siteURL, "/"), Log: log, Now: time.Now, Render: render,
		regLimit: ratelimit.New(20/3600.0, 20), tokenLimit: ratelimit.New(1, 60), authLimit: ratelimit.New(1, 60)}
}

// Routes registers the endpoints.
func (s *Server) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.cors(s.asMetadata))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp/{gateway}", s.cors(s.prMetadata))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp/owner/{gateway}", s.cors(s.prOwnerMetadata))
	mux.HandleFunc("POST /oauth/register", s.cors(limited(s.regLimit, s.register)))
	mux.HandleFunc("POST /oauth/token", s.cors(limited(s.tokenLimit, s.token)))
	mux.HandleFunc("GET /oauth/authorize", limited(s.authLimit, s.authorize))
	mux.HandleFunc("POST /oauth/authorize", limited(s.authLimit, s.approve))
	for _, p := range []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource/mcp/{gateway}", "/.well-known/oauth-protected-resource/mcp/owner/{gateway}", "/oauth/register", "/oauth/token"} {
		mux.HandleFunc("OPTIONS "+p, s.cors(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	}
}

// limited applies a per-client-IP limit.
func limited(l *ratelimit.Limiter, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, wait := l.Allow(ratelimit.Key(r)); !ok {
			ratelimit.RetryAfter(w, wait, "too many requests; try again shortly")
			return
		}
		h(w, r)
	}
}

// ResourceURL is a gateway's MCP URL, which is also its OAuth resource.
func ResourceURL(siteURL, publicID string) string {
	return strings.TrimRight(siteURL, "/") + "/mcp/" + publicID
}

// MetadataURL is where a gateway's protected-resource metadata lives.
func MetadataURL(siteURL, publicID string) string {
	return strings.TrimRight(siteURL, "/") + "/.well-known/oauth-protected-resource/mcp/" + publicID
}

// CatalogueResourceID is the catalogue connector's resource name (ADR-0013).
const CatalogueResourceID = "catalogue"

// CatalogueResourceURL is the catalogue connector's MCP URL, which is also
// its OAuth resource.
func CatalogueResourceURL(siteURL string) string {
	return strings.TrimRight(siteURL, "/") + "/mcp/" + CatalogueResourceID
}

// OwnerResourceURL is an owner gateway's MCP URL, which is also its OAuth
// resource (ADR-0014).
func OwnerResourceURL(siteURL, publicID string) string {
	return strings.TrimRight(siteURL, "/") + "/mcp/owner/" + publicID
}

// OwnerMetadataURL is where an owner gateway's protected-resource metadata
// lives.
func OwnerMetadataURL(siteURL, publicID string) string {
	return strings.TrimRight(siteURL, "/") + "/.well-known/oauth-protected-resource/mcp/owner/" + publicID
}

// cors lets browser-based MCP clients use the public endpoints. None of
// them reads cookies.
func (s *Server) cors(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Access-Control-Allow-Origin", "*")
		hd.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		hd.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, MCP-Protocol-Version")
		h(w, r)
	}
}

func (s *Server) asMetadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                s.SiteURL,
		"authorization_endpoint":                s.SiteURL + "/oauth/authorize",
		"token_endpoint":                        s.SiteURL + "/oauth/token",
		"registration_endpoint":                 s.SiteURL + "/oauth/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      []string{scope},
		"service_documentation":                 s.SiteURL + "/agents",
	})
}

func (s *Server) prMetadata(w http.ResponseWriter, r *http.Request) {
	pub := r.PathValue("gateway")
	// The catalogue connector is a platform resource with no workspace row
	// behind it (ADR-0013).
	if pub == CatalogueResourceID {
		writeJSON(w, http.StatusOK, map[string]any{
			"resource":                 CatalogueResourceURL(s.SiteURL),
			"authorization_servers":    []string{s.SiteURL},
			"scopes_supported":         []string{scope},
			"bearer_methods_supported": []string{"header"},
			"resource_name":            "mcpkg catalogue",
		})
		return
	}
	var exists bool
	// SECURITY DEFINER helper (ADR-0009): gateways is row-level secured and
	// this lookup has no workspace scope.
	if err := s.DB.QueryRowContext(r.Context(), `SELECT mcpkg_gateway_exists($1)`, pub).Scan(&exists); err != nil {
		s.fail(w, err)
		return
	}
	if !exists {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 ResourceURL(s.SiteURL, pub),
		"authorization_servers":    []string{s.SiteURL},
		"scopes_supported":         []string{scope},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "mcpkg gateway",
	})
}

// prOwnerMetadata serves RFC 9728 metadata for an owner gateway (ADR-0014).
func (s *Server) prOwnerMetadata(w http.ResponseWriter, r *http.Request) {
	pub := r.PathValue("gateway")
	var exists bool
	if err := s.DB.QueryRowContext(r.Context(), `SELECT mcpkg_owner_gateway_exists($1)`, pub).Scan(&exists); err != nil {
		s.fail(w, err)
		return
	}
	if !exists {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 OwnerResourceURL(s.SiteURL, pub),
		"authorization_servers":    []string{s.SiteURL},
		"scopes_supported":         []string{scope},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "mcpkg owner gateway",
	})
}

var customScheme = regexp.MustCompile(`^[a-z][a-z0-9+.-]{1,40}$`)

var cspHost = regexp.MustCompile(`^([A-Za-z0-9.-]+|\[::1\])(:[0-9]{1,5})?$`)

// cspSource turns a registered redirect URI into a CSP source: its origin
// for http(s), or "scheme:" for an app's own scheme. Anything unusual gives
// "", which keeps form-action at 'self'.
func cspSource(redirect string) string {
	u, err := url.Parse(redirect)
	if err != nil {
		return ""
	}
	switch u.Scheme {
	case "https", "http":
		if cspHost.MatchString(u.Host) {
			return u.Scheme + "://" + u.Host
		}
		return ""
	}
	if customScheme.MatchString(u.Scheme) {
		return u.Scheme + ":"
	}
	return ""
}

// validRedirect accepts https URLs, http on loopback (CLI and desktop
// clients), and a native app's own scheme. It refuses schemes that run code
// or read local data.
func validRedirect(u string) bool {
	p, err := url.Parse(u)
	if err != nil || len(u) > 512 || p.Fragment != "" || p.User != nil {
		return false
	}
	switch p.Scheme {
	case "https":
		return p.Host != ""
	case "http":
		h := p.Hostname()
		return h == "localhost" || h == "127.0.0.1" || h == "::1"
	case "", "javascript", "data", "file", "vbscript", "about", "blob", "ftp", "ws", "wss", "chrome", "chrome-extension":
		return false
	}
	return customScheme.MatchString(p.Scheme)
}

// register: POST /oauth/register (RFC 7591). Public clients only.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RedirectURIs            []string `json:"redirect_uris"`
		ClientName              string   `json:"client_name"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		regErr(w, "invalid_client_metadata", "body must be JSON client metadata")
		return
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > 5 {
		regErr(w, "invalid_redirect_uri", "give 1 to 5 redirect_uris")
		return
	}
	for _, u := range in.RedirectURIs {
		if !validRedirect(u) {
			regErr(w, "invalid_redirect_uri", "redirect_uris must be https, http on localhost, or an app's own scheme")
			return
		}
	}
	if m := in.TokenEndpointAuthMethod; m != "" && m != "none" {
		regErr(w, "invalid_client_metadata", "only public clients (token_endpoint_auth_method none) are supported")
		return
	}
	for _, g := range in.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			regErr(w, "invalid_client_metadata", "grant_types may be authorization_code and refresh_token")
			return
		}
	}
	for _, t := range in.ResponseTypes {
		if t != "code" {
			regErr(w, "invalid_client_metadata", "response_types may only be code")
			return
		}
	}
	name := strings.TrimSpace(in.ClientName)
	if name == "" {
		name = "MCP client"
	}
	if len(name) > 100 {
		name = name[:100]
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	id := "mcpc_" + hex.EncodeToString(b)
	now := s.Now()
	if _, err := s.DB.ExecContext(r.Context(), `INSERT INTO oauth_clients (client_id, client_name, redirect_uris) VALUES ($1, $2, $3)`,
		id, strings.ToValidUTF8(name, ""), pq.Array(in.RedirectURIs)); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id": id, "client_id_issued_at": now.Unix(), "client_name": name, "redirect_uris": in.RedirectURIs,
		"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
	})
}

// authRequest is a validated authorization request.
type authRequest struct {
	params                    url.Values
	clientID, clientName      string
	redirectURI, state        string
	challenge                 string
	workspaceID, gatewayID    int64
	principalID               int64
	gatewayName, workspace    string
	page                      string // error shown on our own page (never redirected)
	errCode, errDesc          string // error returned to the client's redirect_uri
	needSignIn                bool
	account                   authn.Account
	consentParams             map[string]string
	gatewayPlan               plan.Workspace
	gatewayPublicID, resource string
	isCatalogue               bool
	isOwner                   bool
	ownerGatewayID            int64
}

// check validates an authorization request, for both showing the consent
// page and approving it. Client and redirect URI problems are shown on our
// own page, never redirected (RFC 6749 4.1.2.1).
func (s *Server) check(r *http.Request, q url.Values) authRequest {
	ctx := r.Context()
	a := authRequest{params: q, clientID: q.Get("client_id"), redirectURI: q.Get("redirect_uri"), state: q.Get("state"),
		challenge: q.Get("code_challenge"), resource: q.Get("resource")}
	var redirects []string
	err := s.DB.QueryRowContext(ctx, `SELECT client_name, redirect_uris FROM oauth_clients WHERE client_id = $1`, a.clientID).
		Scan(&a.clientName, pq.Array(&redirects))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			s.logErr("client lookup", err)
		}
		a.page = "This app isn't registered with mcpkg. Ask it to connect again."
		return a
	}
	registered := false
	for _, u := range redirects {
		registered = registered || u == a.redirectURI
	}
	if !registered {
		a.page = "This app's return address doesn't match how it registered, so mcpkg won't send you back to it."
		return a
	}
	switch {
	case q.Get("response_type") != "code":
		a.errCode, a.errDesc = "unsupported_response_type", "only response_type=code is supported"
		return a
	case q.Get("code_challenge_method") != "S256" || !validVerifierLike(a.challenge):
		a.errCode, a.errDesc = "invalid_request", "PKCE with code_challenge_method=S256 is required"
		return a
	}
	// P2: an owner gateway is its own OAuth resource, and only its owner may
	// consent (ADR-0014). It must branch before the generic check, whose
	// prefix cut would reject the "owner/" segment.
	if opub, ok := strings.CutPrefix(a.resource, s.SiteURL+"/mcp/owner/"); ok && opub != "" && !strings.Contains(opub, "/") {
		var ogID, ownerAccountID int64
		var ogName string
		err := s.DB.QueryRowContext(ctx, `SELECT id, owner_account_id, name FROM mcpkg_owner_gateway_authorize_info($1)`, opub).
			Scan(&ogID, &ownerAccountID, &ogName)
		if errors.Is(err, sql.ErrNoRows) {
			a.errCode, a.errDesc = "invalid_target", "no such owner gateway"
			return a
		}
		if err != nil {
			s.logErr("owner gateway lookup", err)
			a.page = "Something went wrong. Please try again."
			return a
		}
		acct, signedIn := s.Auth.Current(r)
		if !signedIn {
			a.needSignIn = true
			return a
		}
		if acct.ID != ownerAccountID {
			a.page = "Only this gateway's owner can connect to it."
			return a
		}
		a.isOwner = true
		a.ownerGatewayID = ogID
		a.gatewayPublicID = opub
		a.gatewayName = ogName
		a.workspace = "mcpkg"
		a.account = acct
		a.consentParams = map[string]string{}
		for _, k := range []string{"response_type", "client_id", "redirect_uri", "state", "code_challenge", "code_challenge_method", "resource", "scope"} {
			if v := q.Get(k); v != "" {
				a.consentParams[k] = v
			}
		}
		return a
	}
	pub, ok := strings.CutPrefix(a.resource, s.SiteURL+"/mcp/")
	if !ok || pub == "" || strings.Contains(pub, "/") {
		a.errCode, a.errDesc = "invalid_target", "resource must be an mcpkg gateway URL"
		return a
	}
	// The catalogue connector has no workspace behind it: any signed-in
	// account may use it, the consent page just names the resource
	// (ADR-0013).
	if pub == CatalogueResourceID {
		a.isCatalogue = true
		a.gatewayPublicID = pub
		a.gatewayName = "mcpkg catalogue"
		a.workspace = "mcpkg"
		acct, signedIn := s.Auth.Current(r)
		if !signedIn {
			a.needSignIn = true
			return a
		}
		a.account = acct
		a.consentParams = map[string]string{}
		for _, k := range []string{"response_type", "client_id", "redirect_uri", "state", "code_challenge", "code_challenge_method", "resource", "scope"} {
			if v := q.Get(k); v != "" {
				a.consentParams[k] = v
			}
		}
		return a
	}
	var paidUntil sql.NullTime
	err = s.DB.QueryRowContext(ctx, `SELECT gateway_id, workspace_id, gateway_name, workspace_name, trial_ends_at, paid_seat_blocks, paid_until
		FROM mcpkg_gateway_authorize_info($1)`, pub).
		Scan(&a.gatewayID, &a.workspaceID, &a.gatewayName, &a.workspace, &a.gatewayPlan.TrialEndsAt, &a.gatewayPlan.PaidBlocks, &paidUntil)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			s.logErr("gateway lookup", err)
		}
		a.errCode, a.errDesc = "invalid_target", "no such gateway"
		return a
	}
	a.gatewayPlan.PaidUntil, a.gatewayPublicID = paidUntil.Time, pub
	acct, signedIn := s.Auth.Current(r)
	if !signedIn {
		a.needSignIn = true
		return a
	}
	a.account = acct
	var status string
	err = s.DB.QueryRowContext(ctx, `SELECT id, status FROM mcpkg_principal_for_account($1, $2)`,
		a.workspaceID, acct.ID).Scan(&a.principalID, &status)
	if err != nil || status != "active" {
		a.page = fmt.Sprintf("You're not a member of workspace %q, which owns gateway %q. If someone shared it with you, accept the invitation in your console first, then connect again.",
			a.workspace, a.gatewayName)
		return a
	}
	if !a.gatewayPlan.GatewayAllowed(s.Now()) {
		a.page = "This workspace's free month is over, so its gateways can't be used until it has a paid plan."
		return a
	}
	var allowed bool
	var reason string
	err = console.InWorkspace(ctx, s.DB, a.workspaceID, func(tx *sql.Tx) error {
		d, err := console.DecideGateway(ctx, tx, a.workspaceID, a.principalID, a.gatewayID, s.Now())
		allowed, reason = d.Allowed, d.Reason
		return err
	})
	if err != nil {
		s.logErr("gateway access", err)
		a.page = "Something went wrong. Please try again."
		return a
	}
	if !allowed {
		a.page = fmt.Sprintf("You don't have access to gateway %q in workspace %q (%s). Ask an owner or admin of %q to share it with you.",
			a.gatewayName, a.workspace, reason, a.workspace)
		return a
	}
	a.consentParams = map[string]string{}
	for _, k := range []string{"response_type", "client_id", "redirect_uri", "state", "code_challenge", "code_challenge_method", "resource", "scope"} {
		if v := q.Get(k); v != "" {
			a.consentParams[k] = v
		}
	}
	return a
}

func (s *Server) back(w http.ResponseWriter, r *http.Request, a authRequest, params url.Values) {
	u, _ := url.Parse(a.redirectURI)
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	if a.state != "" {
		q.Set("state", a.state)
	}
	q.Set("iss", s.SiteURL)
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// authorize: GET /oauth/authorize shows the consent page.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	a := s.check(r, r.URL.Query())
	switch {
	case a.page != "":
		s.Render(w, r, Consent{Error: a.page})
	case a.errCode != "":
		s.back(w, r, a, url.Values{"error": {a.errCode}, "error_description": {a.errDesc}})
	case a.needSignIn:
		http.Redirect(w, r, "/signin?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
	default:
		s.Render(w, r, Consent{ClientName: a.clientName, GatewayName: a.gatewayName, WorkspaceName: a.workspace,
			AccountName: a.account.Name, Params: a.consentParams, RedirectOrigin: cspSource(a.redirectURI)})
	}
}

// approve: POST /oauth/authorize. Everything is checked again; the form only
// carries the request.
func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !sameOrigin(r) {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	a := s.check(r, r.PostForm)
	switch {
	case a.page != "":
		s.Render(w, r, Consent{Error: a.page})
		return
	case a.errCode != "":
		s.back(w, r, a, url.Values{"error": {a.errCode}, "error_description": {a.errDesc}})
		return
	case a.needSignIn:
		s.Render(w, r, Consent{Error: "Your session ended. Start connecting again from the app."})
		return
	case r.PostForm.Get("decision") != "approve":
		s.back(w, r, a, url.Values{"error": {"access_denied"}, "error_description": {"the user declined"}})
		return
	}
	code := randomToken()
	if a.isOwner {
		// Owner-gateway code (ADR-0014): no workspace or principal behind it.
		if _, err := s.DB.ExecContext(r.Context(), `INSERT INTO oauth_codes (code_hash, client_id, redirect_uri, code_challenge, resource, owner_gateway_id, expires_at)
			VALUES ($1, $2, $3, $4, 'owner', $5, $6)`, hashOf(code), a.clientID, a.redirectURI, a.challenge, a.ownerGatewayID, s.Now().Add(codeTTL)); err != nil {
			s.logErr("store code", err)
			s.Render(w, r, Consent{Error: "Something went wrong. Please try again."})
			return
		}
		s.back(w, r, a, url.Values{"code": {code}})
		return
	}
	if a.isCatalogue {
		// No workspace or principal behind the catalogue (ADR-0013); the code
		// and its tokens belong to the approving account (N3).
		if _, err := s.DB.ExecContext(r.Context(), `INSERT INTO oauth_codes (code_hash, client_id, redirect_uri, code_challenge, resource, account_id, expires_at)
			VALUES ($1, $2, $3, $4, 'catalogue', $5, $6)`, hashOf(code), a.clientID, a.redirectURI, a.challenge, a.account.ID, s.Now().Add(codeTTL)); err != nil {
			s.logErr("store code", err)
			s.Render(w, r, Consent{Error: "Something went wrong. Please try again."})
			return
		}
		s.back(w, r, a, url.Values{"code": {code}})
		return
	}
	if _, err := s.DB.ExecContext(r.Context(), `INSERT INTO oauth_codes (code_hash, client_id, redirect_uri, code_challenge, workspace_id, gateway_id, principal_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, hashOf(code), a.clientID, a.redirectURI, a.challenge, a.workspaceID, a.gatewayID, a.principalID,
		s.Now().Add(codeTTL)); err != nil {
		s.logErr("store code", err)
		s.Render(w, r, Consent{Error: "Something went wrong. Please try again."})
		return
	}
	s.back(w, r, a, url.Values{"code": {code}})
}

// token: POST /oauth/token.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		tokenErr(w, "invalid_request", "form body required")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		s.exchangeCode(w, r)
	case "refresh_token":
		s.refresh(w, r)
	default:
		tokenErr(w, "unsupported_grant_type", "use authorization_code or refresh_token")
	}
}

func (s *Server) exchangeCode(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	// P2: one DELETE returns the resource kind; branch on it. Gateway codes
	// carry workspace/gateway/principal, catalogue and owner codes carry
	// resource + owner_gateway_id only.
	var clientID, redirect, challenge, resource string
	var ws, gw, principal, ownerID, account sql.NullInt64
	var expires time.Time
	err = tx.QueryRowContext(ctx, `DELETE FROM oauth_codes WHERE code_hash = $1
		RETURNING client_id, redirect_uri, code_challenge, resource, workspace_id, gateway_id, principal_id, owner_gateway_id, account_id, expires_at`,
		hashOf(f.Get("code"))).Scan(&clientID, &redirect, &challenge, &resource, &ws, &gw, &principal, &ownerID, &account, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		tokenErr(w, "invalid_grant", "unknown, expired or already used code")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if clientID != f.Get("client_id") || redirect != f.Get("redirect_uri") || !s.Now().Before(expires) {
		tokenErr(w, "invalid_grant", "the code doesn't match this client, redirect_uri or time")
		return
	}
	if !pkceOK(f.Get("code_verifier"), challenge) {
		tokenErr(w, "invalid_grant", "code_verifier doesn't match the code_challenge")
		return
	}
	var issueResource string
	var issueOwner, issueAccount any
	switch resource {
	case "":
		var pub string
		var trial sql.NullTime
		var blocks sql.NullInt64
		var paid sql.NullTime
		err = tx.QueryRowContext(ctx, `SELECT public_id, trial_ends_at, paid_seat_blocks, paid_until
			FROM mcpkg_gateway_public_and_plan($1, $2)`, ws, gw).
			Scan(&pub, &trial, &blocks, &paid)
		if errors.Is(err, sql.ErrNoRows) {
			tokenErr(w, "invalid_grant", "the authorized gateway is gone")
			return
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		if f.Get("resource") != "" && f.Get("resource") != ResourceURL(s.SiteURL, pub) {
			tokenErr(w, "invalid_target", "resource doesn't match the authorized gateway")
			return
		}
		issueResource = ""
	case "catalogue":
		if f.Get("resource") != "" && f.Get("resource") != CatalogueResourceURL(s.SiteURL) {
			tokenErr(w, "invalid_target", "resource doesn't match the catalogue connector")
			return
		}
		if !account.Valid {
			tokenErr(w, "invalid_grant", "the code belongs to no account")
			return
		}
		issueResource = CatalogueResourceID
		issueAccount = account
	case "owner":
		// P2: the presented resource must name this exact owner gateway.
		var opub string
		if err := tx.QueryRowContext(ctx, `SELECT mcpkg_owner_gateway_public_for_id($1)`, ownerID).Scan(&opub); err != nil {
			s.fail(w, err)
			return
		}
		if f.Get("resource") != "" && f.Get("resource") != OwnerResourceURL(s.SiteURL, opub) {
			tokenErr(w, "invalid_target", "resource doesn't match the owner gateway")
			return
		}
		issueResource = "owner"
		issueOwner = ownerID
	default:
		tokenErr(w, "invalid_grant", "unknown code kind")
		return
	}
	out, err := s.issue(ctx, tx, 0, clientID, ws, gw, principal, issueResource, issueOwner, issueAccount)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// refresh rotates a refresh token. Presenting a refresh token that was
// already used revokes its whole chain, because only a thief would do that.
func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	var id, family int64
	var ws, gw, principal, ownerID, account sql.NullInt64
	var clientID, resource string
	var expires time.Time
	var rotated, revoked bool
	err = tx.QueryRowContext(ctx, `SELECT id, COALESCE(family_id, id), client_id, workspace_id, gateway_id, principal_id, resource, owner_gateway_id, account_id, refresh_expires_at,
			rotated_at IS NOT NULL, revoked_at IS NOT NULL
		FROM oauth_tokens WHERE refresh_hash = $1 FOR UPDATE`, hashOf(f.Get("refresh_token"))).
		Scan(&id, &family, &clientID, &ws, &gw, &principal, &resource, &ownerID, &account, &expires, &rotated, &revoked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		tokenErr(w, "invalid_grant", "unknown refresh token")
		return
	case err != nil:
		s.fail(w, err)
		return
	case rotated || revoked:
		if _, err := tx.ExecContext(ctx, `UPDATE oauth_tokens SET revoked_at = now() WHERE COALESCE(family_id, id) = $1 AND revoked_at IS NULL`, family); err != nil {
			s.fail(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			s.fail(w, err)
			return
		}
		tokenErr(w, "invalid_grant", "this refresh token was already used; its access has been revoked")
		return
	case clientID != f.Get("client_id") || !s.Now().Before(expires):
		tokenErr(w, "invalid_grant", "the refresh token doesn't match this client or has expired")
		return
	case resource == CatalogueResourceID && !account.Valid:
		// N3: a catalogue token must belong to an account; the foreign key
		// deletes it with the account.
		tokenErr(w, "invalid_grant", "the refresh token belongs to no account")
		return
	}
	if _, err := tx.ExecContext(ctx, `UPDATE oauth_tokens SET rotated_at = now() WHERE id = $1`, id); err != nil {
		s.fail(w, err)
		return
	}
	out, err := s.issue(ctx, tx, family, clientID, ws, gw, principal, resource, ownerID, account)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) issue(ctx context.Context, tx *sql.Tx, family int64, clientID string, ws, gw, principal any, resource string, ownerGatewayID, account any) (map[string]any, error) {
	access, refresh := AccessPrefix+randomToken(), refreshPrefix+randomToken()
	now := s.Now()
	var fam any
	if family != 0 {
		fam = family
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_tokens (family_id, client_id, workspace_id, gateway_id, principal_id, resource, owner_gateway_id, account_id, access_hash, refresh_hash,
			access_expires_at, refresh_expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		fam, clientID, ws, gw, principal, resource, ownerGatewayID, account, hashOf(access), hashOf(refresh), now.Add(accessTTL), now.Add(refreshTTL)); err != nil {
		return nil, err
	}
	return map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(accessTTL.Seconds()),
		"refresh_token": refresh, "scope": scope}, nil
}

// Caller is who an access token speaks for.
type Caller struct {
	TokenID, WorkspaceID, GatewayID, PrincipalID int64
	GatewayPublicID                              string
	Plan                                         plan.Workspace
}

// VerifyAccessToken looks up an OAuth access token for the gateway. The
// token row and the gateway/plan join go through SECURITY DEFINER helpers
// (ADR-0009): the runtime role has no workspace scope at this point.
func VerifyAccessToken(ctx context.Context, db *sql.DB, token string, now time.Time) (Caller, error) {
	var c Caller
	var expires time.Time
	var revoked bool
	var paidUntil sql.NullTime
	err := db.QueryRowContext(ctx, `SELECT id, workspace_id, gateway_id, principal_id, access_expires_at, revoked
		FROM mcpkg_oauth_access_token($1)`, hashOf(token)).
		Scan(&c.TokenID, &c.WorkspaceID, &c.GatewayID, &c.PrincipalID, &expires, &revoked)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (revoked || !now.Before(expires))) {
		return Caller{}, ErrInvalidToken
	}
	if err != nil {
		return Caller{}, err
	}
	err = db.QueryRowContext(ctx, `SELECT public_id, trial_ends_at, paid_seat_blocks, paid_until
		FROM mcpkg_gateway_public_and_plan($1, $2)`, c.WorkspaceID, c.GatewayID).
		Scan(&c.GatewayPublicID, &c.Plan.TrialEndsAt, &c.Plan.PaidBlocks, &paidUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return Caller{}, ErrInvalidToken
	}
	if err != nil {
		return Caller{}, err
	}
	c.Plan.PaidUntil = paidUntil.Time
	return c, nil
}

// VerifyCatalogueToken checks an access token for the catalogue connector
// (ADR-0013) and returns the account it belongs to (N3). There is no
// workspace or plan behind it.
func VerifyCatalogueToken(ctx context.Context, db *sql.DB, token string, now time.Time) (int64, error) {
	var expires time.Time
	var revoked bool
	var account sql.NullInt64
	err := db.QueryRowContext(ctx, `SELECT access_expires_at, revoked, account_id FROM mcpkg_catalogue_access_token($1)`, hashOf(token)).
		Scan(&expires, &revoked, &account)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (revoked || !now.Before(expires) || !account.Valid)) {
		return 0, ErrInvalidToken
	}
	if err != nil {
		return 0, err
	}
	return account.Int64, nil
}

// CatalogueConnection is one live catalogue connector authorization of an
// account (N3): a refresh chain that is neither revoked nor expired.
type CatalogueConnection struct {
	// Family identifies the refresh chain: its first token's id.
	Family int64

	// Client is the name the client registered with.
	Client string

	// Since is when the account approved it.
	Since time.Time
}

// CatalogueConnections lists an account's live catalogue connections,
// newest first.
func CatalogueConnections(ctx context.Context, db *sql.DB, accountID int64) ([]CatalogueConnection, error) {
	rows, err := db.QueryContext(ctx, `SELECT COALESCE(t.family_id, t.id), c.client_name, f.created_at
		FROM oauth_tokens t
		JOIN oauth_clients c ON c.client_id = t.client_id
		JOIN oauth_tokens f ON f.id = COALESCE(t.family_id, t.id)
		WHERE t.account_id = $1 AND t.resource = 'catalogue'
		  AND t.rotated_at IS NULL AND t.revoked_at IS NULL AND t.refresh_expires_at > now()
		ORDER BY f.created_at DESC`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CatalogueConnection
	for rows.Next() {
		var c CatalogueConnection
		if err := rows.Scan(&c.Family, &c.Client, &c.Since); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RevokeCatalogue revokes one of an account's catalogue connections: every
// token in the chain, so its access token stops at once and its refresh
// token is refused. It reports whether the account had that connection;
// another account's chain is left alone.
func RevokeCatalogue(ctx context.Context, db *sql.DB, accountID, family int64) (bool, error) {
	res, err := db.ExecContext(ctx, `UPDATE oauth_tokens SET revoked_at = now()
		WHERE account_id = $1 AND resource = 'catalogue' AND COALESCE(family_id, id) = $2 AND revoked_at IS NULL`, accountID, family)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// VerifyOwnerAccessToken checks an access token for one owner gateway
// (ADR-0014) and returns that gateway's id. Gateway tokens for workspace
// gateways never match: they aren't rows in oauth_tokens.
func VerifyOwnerAccessToken(ctx context.Context, db *sql.DB, token string, now time.Time) (int64, error) {
	var ownerID int64
	var expires time.Time
	var revoked bool
	err := db.QueryRowContext(ctx, `SELECT owner_gateway_id, access_expires_at, revoked FROM mcpkg_owner_access_token($1)`, hashOf(token)).
		Scan(&ownerID, &expires, &revoked)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (revoked || !now.Before(expires))) {
		return 0, ErrInvalidToken
	}
	if err != nil {
		return 0, err
	}
	return ownerID, nil
}

var verifierChars = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func validVerifierLike(s string) bool { return verifierChars.MatchString(s) }

func pkceOK(verifier, challenge string) bool {
	if !validVerifierLike(verifier) {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashOf(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

func sameOrigin(r *http.Request) bool {
	src := r.Header.Get("Origin")
	if src == "" {
		src = r.Header.Get("Referer")
	}
	u, err := url.Parse(src)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func regErr(w http.ResponseWriter, code, desc string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": desc})
}

func tokenErr(w http.ResponseWriter, code, desc string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": desc})
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.logErr("oauth", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
}

func (s *Server) logErr(what string, err error) {
	if s.Log != nil {
		s.Log.Error("mcpauth: "+what, "err", err)
	}
}
