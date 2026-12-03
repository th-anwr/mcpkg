// Package oauthtest is a fake remote MCP server with its own OAuth
// authorization server, for tests of upstream sign-in (ADR-0008).
//
// The MCP endpoint is URL + "/mcp". It answers an unsigned request with 401
// and a Bearer challenge, and its one tool, "whoami", returns the access
// token it was called with. The authorization server is at URL + "/as":
// metadata with path insertion, dynamic registration, PKCE S256, resource
// checks and refresh tokens that rotate.
package oauthtest

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Server is the fake. Change its options only before the first request.
type Server struct {
	*httptest.Server
	Pool *x509.CertPool // trusts the server

	NoRegistration    bool // no registration endpoint: clients are added with AddClient
	MetadataDocuments bool // accept https client IDs ending in /client.json
	IssParameter      bool // advertise iss in the redirect back, and send it
	Deny              bool // the person declines at the authorization server

	mu        sync.Mutex
	expiresIn int
	clients   map[string]client
	codes     map[string]grant
	access    map[string]bool
	refresh   map[string]bool
	issued    int
	refreshes int
	seen      []string
}

type client struct {
	secret, method string
	redirectURIs   []string
}

type grant struct {
	clientID, redirectURI, challenge string
}

// New starts a fake that stops when the test ends.
func New(t testing.TB) *Server {
	s := &Server{clients: map[string]client{}, codes: map[string]grant{}, access: map[string]bool{}, refresh: map[string]bool{}}
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		up := mcp.NewServer(&mcp.Implementation{Name: "fake-oauth-upstream", Version: "1"}, nil)
		up.AddTool(&mcp.Tool{Name: "whoami", Description: "Say which access token was used.", InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: token}}}, nil
			})
		return up
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})

	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		valid := ok && s.access[token]
		if ok {
			s.seen = append(s.seen, token)
		}
		s.mu.Unlock()
		if !valid {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error="invalid_token", resource_metadata="%s/.well-known/oauth-protected-resource/mcp", scope="read"`, s.URL))
			http.Error(w, "sign in first", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"resource": s.URL + "/mcp", "authorization_servers": []string{s.URL + "/as"},
			"scopes_supported": []string{"read", "write"}})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server/as", func(w http.ResponseWriter, r *http.Request) {
		md := map[string]any{
			"issuer":                                         s.URL + "/as",
			"authorization_endpoint":                         s.URL + "/as/authorize",
			"token_endpoint":                                 s.URL + "/as/token",
			"response_types_supported":                       []string{"code"},
			"code_challenge_methods_supported":               []string{"S256"},
			"token_endpoint_auth_methods_supported":          []string{"none", "client_secret_basic", "client_secret_post"},
			"client_id_metadata_document_supported":          s.MetadataDocuments,
			"authorization_response_iss_parameter_supported": s.IssParameter,
		}
		if !s.NoRegistration {
			md["registration_endpoint"] = s.URL + "/as/register"
		}
		writeJSON(w, http.StatusOK, md)
	})
	mux.HandleFunc("POST /as/register", s.register)
	mux.HandleFunc("GET /as/authorize", s.authorize)
	mux.HandleFunc("POST /as/token", s.token)

	s.Server = httptest.NewTLSServer(mux)
	s.Pool = x509.NewCertPool()
	s.Pool.AddCert(s.Certificate())
	t.Cleanup(s.Close)
	return s
}

// SetExpiresIn sets the lifetime, in seconds, of access tokens issued from
// now on; 0 leaves it out.
func (s *Server) SetExpiresIn(seconds int) {
	s.mu.Lock()
	s.expiresIn = seconds
	s.mu.Unlock()
}

// AddClient adds a client made by hand at the authorization server.
func (s *Server) AddClient(id, secret, method, redirectURI string) {
	s.mu.Lock()
	s.clients[id] = client{secret: secret, method: method, redirectURIs: []string{redirectURI}}
	s.mu.Unlock()
}

// RevokeAccess ends every access token issued so far; refresh tokens still
// work.
func (s *Server) RevokeAccess() {
	s.mu.Lock()
	clear(s.access)
	s.mu.Unlock()
}

// RevokeAll ends every token issued so far, as when the person disconnects
// the app at the server.
func (s *Server) RevokeAll() {
	s.mu.Lock()
	clear(s.access)
	clear(s.refresh)
	s.mu.Unlock()
}

// Refreshes counts refresh grants that succeeded.
func (s *Server) Refreshes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshes
}

// Seen lists the access tokens the MCP endpoint was sent, valid or not.
func (s *Server) Seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.RedirectURIs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := fmt.Sprintf("client-%d", len(s.clients)+1)
	c := client{method: in.AuthMethod, redirectURIs: in.RedirectURIs}
	out := map[string]any{"client_id": id, "redirect_uris": in.RedirectURIs, "token_endpoint_auth_method": in.AuthMethod}
	if in.AuthMethod != "none" {
		c.secret = "secret-" + id
		out["client_secret"] = c.secret
	}
	s.clients[id] = c
	writeJSON(w, http.StatusCreated, out)
}

// clientFor finds a client, including one named by a metadata document URL.
// The caller holds s.mu.
func (s *Server) clientFor(id string) (client, bool) {
	if c, ok := s.clients[id]; ok {
		return c, true
	}
	if base, ok := strings.CutSuffix(id, "/oauth/upstream/client.json"); ok && s.MetadataDocuments && strings.HasPrefix(id, "https://") {
		return client{method: "none", redirectURIs: []string{base + "/oauth/upstream/callback"}}, true
	}
	return client{}, false
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clientFor(q.Get("client_id"))
	redirect := q.Get("redirect_uri")
	if !ok || !slices.Contains(c.redirectURIs, redirect) {
		http.Error(w, "unknown client or redirect URI", http.StatusBadRequest)
		return
	}
	back, _ := url.Parse(redirect)
	out := url.Values{"state": {q.Get("state")}}
	switch {
	case s.Deny:
		out.Set("error", "access_denied")
	case q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("resource") != s.URL+"/mcp":
		out.Set("error", "invalid_request")
	default:
		code := fmt.Sprintf("code-%d", len(s.codes)+1)
		s.codes[code] = grant{clientID: q.Get("client_id"), redirectURI: redirect, challenge: q.Get("code_challenge")}
		out.Set("code", code)
	}
	if s.IssParameter {
		out.Set("iss", s.URL+"/as")
	}
	back.RawQuery = out.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	f := r.PostForm
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.authenticate(r, f)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	}
	if f.Get("resource") != s.URL+"/mcp" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_target"})
		return
	}
	switch f.Get("grant_type") {
	case "authorization_code":
		g, ok := s.codes[f.Get("code")]
		delete(s.codes, f.Get("code"))
		if !ok || g.clientID != id || g.redirectURI != f.Get("redirect_uri") || s256(f.Get("code_verifier")) != g.challenge {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
	case "refresh_token":
		if !s.refresh[f.Get("refresh_token")] {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		delete(s.refresh, f.Get("refresh_token")) // rotation: each refresh token works once
		s.refreshes++
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	s.issued++
	access, refresh := fmt.Sprintf("access-%d", s.issued), fmt.Sprintf("refresh-%d", s.issued)
	s.access[access], s.refresh[refresh] = true, true
	out := map[string]any{"access_token": access, "token_type": "Bearer", "refresh_token": refresh, "scope": "read"}
	if s.expiresIn > 0 {
		out["expires_in"] = s.expiresIn
	}
	writeJSON(w, http.StatusOK, out)
}

// authenticate checks client authentication at the token endpoint. The
// caller holds s.mu.
func (s *Server) authenticate(r *http.Request, f url.Values) (string, bool) {
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = f.Get("client_id"), f.Get("client_secret")
	}
	c, ok := s.clientFor(id)
	if !ok {
		return "", false
	}
	switch c.method {
	case "none":
		return id, !basic && secret == ""
	case "client_secret_basic":
		return id, basic && secret == c.secret
	case "client_secret_post":
		return id, !basic && secret == c.secret
	}
	return "", false
}

func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
