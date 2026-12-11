// Package upstream signs mcpkg in to remote MCP servers that use OAuth
// (ADR-0008). It follows the MCP authorization spec:
//   - protected resource metadata (RFC 9728);
//   - authorization server metadata (RFC 8414, or OpenID Connect discovery);
//   - a client ID metadata document, or dynamic client registration (RFC 7591);
//   - PKCE S256, resource indicators (RFC 8707) and iss checking (RFC 9207).
//
// Every request goes through the http.Client the caller passes, which must
// come from egress.Client.
package upstream

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxBody         = 256 << 10 // metadata, registration and token responses
	protocolVersion = "2025-06-18"
	// MaxToken bounds an access or refresh token, which is sent as a header.
	MaxToken = 16 << 10
)

var (
	// ErrNoOAuth means the server answered without asking for a credential.
	ErrNoOAuth = errors.New("this server doesn't ask for a sign-in")
	// ErrManualClient means the authorization server offers neither a client
	// ID metadata document nor registration: the owner must create a client
	// there and paste its ID (and secret).
	ErrManualClient = errors.New("this server needs a client ID from its owner")
	// ErrInvalidGrant means the authorization server refused the code or
	// refresh token; only a new sign-in helps.
	ErrInvalidGrant = errors.New("the authorization server refused the grant")
)

// ServerMetadata is the part of an authorization server's metadata mcpkg
// uses.
type ServerMetadata struct {
	RevocationEndpoint                string   `json:"revocation_endpoint"`
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	ClientIDMetadataDocumentSupported bool     `json:"client_id_metadata_document_supported"`
	IssParameterSupported             bool     `json:"authorization_response_iss_parameter_supported"`
}

// Discovery is how one MCP server wants its clients to sign in.
type Discovery struct {
	Resource string // the resource indicator tokens are asked for
	Scope    string // space-separated; empty lets the server choose
	Server   ServerMetadata
}

// Registration says how Register will get a client: "metadata_document",
// "registered" or "manual".
func (d Discovery) Registration(metadataDocument bool) string {
	switch {
	case d.Server.ClientIDMetadataDocumentSupported && metadataDocument:
		return "metadata_document"
	case d.Server.RegistrationEndpoint != "":
		return "registered"
	}
	return "manual"
}

// Client is mcpkg's client at one authorization server, for one MCP server.
type Client struct {
	RevocationEndpoint    string `json:"revocation_endpoint,omitempty"`
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	Resource              string `json:"resource,omitempty"`
	Scope                 string `json:"scope,omitempty"`
	IssParameter          bool   `json:"iss_parameter,omitempty"`
	ID                    string `json:"client_id"`
	Secret                string `json:"client_secret,omitempty"`
	AuthMethod            string `json:"auth_method"` // none, client_secret_basic or client_secret_post
	Source                string `json:"source"`      // metadata_document, registered or manual
}

// Tokens are what the token endpoint issued.
type Tokens struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"` // zero: the server didn't say
	Scope        string    `json:"scope,omitempty"`
}

// Expiring is true when the access token ends within a minute of now.
func (t Tokens) Expiring(now time.Time) bool {
	return !t.ExpiresAt.IsZero() && now.Add(time.Minute).After(t.ExpiresAt)
}

// Discover finds how the MCP server at endpoint wants clients to sign in. It
// returns ErrNoOAuth if the server answers an unsigned request.
func Discover(ctx context.Context, hc *http.Client, endpoint string) (Discovery, error) {
	server, ok := httpsURL(endpoint)
	if !ok {
		return Discovery{}, errors.New("the server's endpoint must be an https URL")
	}
	server.Fragment = ""
	hint, scope, err := challenge(ctx, hc, server.String())
	if err != nil {
		return Discovery{}, err
	}
	d := Discovery{Resource: server.String(), Scope: scope}
	prm, found, err := resourceMetadata(ctx, hc, server, hint)
	if err != nil {
		return Discovery{}, err
	}
	issuer := server.Scheme + "://" + server.Host // servers from before RFC 9728 are their own authorization server
	if found {
		if prm.Resource != "" {
			if !resourceCovers(prm.Resource, server) {
				return Discovery{}, errors.New("the server's resource metadata names a different resource")
			}
			d.Resource = prm.Resource
		}
		issuer = prm.AuthorizationServers[0]
		if d.Scope == "" {
			d.Scope = strings.Join(prm.ScopesSupported, " ")
		}
	}
	md, err := serverMetadata(ctx, hc, issuer)
	if err != nil {
		return Discovery{}, err
	}
	d.Server = md
	return d, nil
}

// challenge sends an unsigned initialize and reads the Bearer challenge of
// the 401 answer: the resource metadata URL and the scope, either of which
// may be empty.
func challenge(ctx context.Context, hc *http.Client, endpoint string) (metadataURL, scope string, err error) {
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + protocolVersion +
		`","capabilities":{},"clientInfo":{"name":"mcpkg-gateway","version":"1"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	// OAuth requests may carry client secrets, codes or refresh tokens.
	// A 307/308 redirect can resend that body to another origin.
	noRedirect := *hc
	noRedirect.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirect.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("couldn't reach the server: %w", err)
	}
	_ = resp.Body.Close() // an answer without a challenge may be a stream that never ends
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
	case resp.StatusCode < 300:
		return "", "", ErrNoOAuth
	default:
		return "", "", fmt.Errorf("the server answered %d to a request without a credential", resp.StatusCode)
	}
	for _, h := range resp.Header.Values("WWW-Authenticate") {
		if p, ok := bearerParams(h); ok {
			return p["resource_metadata"], p["scope"], nil
		}
	}
	return "", "", nil
}

// bearerParams returns the parameters of the Bearer challenge in a
// WWW-Authenticate value, which may hold several challenges (RFC 9110
// §11.6.1).
func bearerParams(h string) (map[string]string, bool) {
	var params map[string]string
	inBearer := false
	s := h
	for {
		s = strings.TrimLeft(s, " \t,")
		if s == "" {
			return params, params != nil
		}
		end := strings.IndexAny(s, " \t=,")
		if end < 0 {
			end = len(s)
		}
		name := s[:end]
		s = strings.TrimLeft(s[end:], " \t")
		if !strings.HasPrefix(s, "=") || name == "" {
			// A new scheme. A token68 after it is skipped as a scheme too.
			inBearer = strings.EqualFold(name, "Bearer")
			if inBearer && params == nil {
				params = map[string]string{}
			}
			if name == "" && s != "" {
				s = s[1:]
			}
			continue
		}
		s = strings.TrimLeft(s[1:], " \t")
		var value string
		if strings.HasPrefix(s, `"`) {
			var b strings.Builder
			i := 1
			for ; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				b.WriteByte(s[i])
			}
			value, s = b.String(), s[min(i+1, len(s)):]
		} else {
			end := strings.IndexAny(s, " \t,")
			if end < 0 {
				end = len(s)
			}
			value, s = s[:end], s[end:]
		}
		if inBearer {
			params[strings.ToLower(name)] = value
		}
	}
}

type resourceDoc struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

// resourceMetadata fetches the protected resource metadata: from the
// challenge's URL first, then the well-known URLs for the server's path and
// its root.
func resourceMetadata(ctx context.Context, hc *http.Client, server *url.URL, hint string) (resourceDoc, bool, error) {
	origin := server.Scheme + "://" + server.Host
	var urls []string
	if hint != "" {
		if _, ok := httpsURL(hint); !ok {
			return resourceDoc{}, false, errors.New("the server's resource_metadata URL is not https")
		}
		urls = append(urls, hint)
	}
	if p := strings.TrimSuffix(server.EscapedPath(), "/"); p != "" {
		urls = append(urls, origin+"/.well-known/oauth-protected-resource"+p)
	}
	urls = append(urls, origin+"/.well-known/oauth-protected-resource")
	for _, u := range urls {
		var doc resourceDoc
		ok, err := getJSON(ctx, hc, u, &doc)
		if err != nil {
			return resourceDoc{}, false, err
		}
		if ok && len(doc.AuthorizationServers) > 0 {
			return doc, true, nil
		}
	}
	return resourceDoc{}, false, nil
}

// resourceCovers is true when the metadata's resource has the server's
// origin and its path is a prefix of the server's path.
func resourceCovers(resource string, server *url.URL) bool {
	r, ok := httpsURL(resource)
	if !ok || !strings.EqualFold(r.Host, server.Host) || r.RawQuery != "" {
		return false
	}
	rp, sp := strings.TrimSuffix(r.Path, "/"), strings.TrimSuffix(server.Path, "/")
	return rp == "" || sp == rp || strings.HasPrefix(sp, rp+"/")
}

// serverMetadata fetches an authorization server's metadata in the order
// the MCP spec gives, and checks it.
func serverMetadata(ctx context.Context, hc *http.Client, issuer string) (ServerMetadata, error) {
	u, ok := httpsURL(issuer)
	if !ok || u.RawQuery != "" {
		return ServerMetadata{}, errors.New("the authorization server's URL is not https")
	}
	origin := u.Scheme + "://" + u.Host
	var urls []string
	if p := strings.TrimSuffix(u.EscapedPath(), "/"); p != "" {
		urls = []string{origin + "/.well-known/oauth-authorization-server" + p, origin + "/.well-known/openid-configuration" + p, origin + p + "/.well-known/openid-configuration"}
	} else {
		urls = []string{origin + "/.well-known/oauth-authorization-server", origin + "/.well-known/openid-configuration"}
	}
	for _, mu := range urls {
		var md ServerMetadata
		found, err := getJSON(ctx, hc, mu, &md)
		if err != nil {
			return ServerMetadata{}, err
		}
		if !found || md.Issuer == "" {
			continue
		}
		if strings.TrimSuffix(md.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
			return ServerMetadata{}, errors.New("the authorization server's metadata names a different issuer")
		}
		if _, ok := httpsURL(md.AuthorizationEndpoint); !ok {
			return ServerMetadata{}, errors.New("the authorization server has no https authorization endpoint")
		}
		if _, ok := httpsURL(md.TokenEndpoint); !ok {
			return ServerMetadata{}, errors.New("the authorization server has no https token endpoint")
		}
		if md.RegistrationEndpoint != "" {
			if _, ok := httpsURL(md.RegistrationEndpoint); !ok {
				md.RegistrationEndpoint = ""
			}
		}
		if !slices.Contains(md.CodeChallengeMethodsSupported, "S256") {
			return ServerMetadata{}, errors.New("the authorization server doesn't support PKCE with S256")
		}
		return md, nil
	}
	return ServerMetadata{}, errors.New("the authorization server publishes no OAuth metadata")
}

// getJSON fetches u into v. A 4xx answer, or a page that isn't JSON, is "not
// here" rather than an error.
func getJSON(ctx context.Context, hc *http.Client, u string, v any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("MCP-Protocol-Version", protocolVersion)
	// OAuth requests may carry client secrets, codes or refresh tokens.
	// A 307/308 redirect can resend that body to another origin.
	noRedirect := *hc
	noRedirect.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirect.Do(req)
	if err != nil {
		return false, fmt.Errorf("couldn't fetch OAuth metadata: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return false, nil
	case resp.StatusCode != http.StatusOK:
		return false, fmt.Errorf("OAuth metadata at %s answered %d", u, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(v) == nil, nil
}

// Register gets mcpkg a client at the discovered authorization server:
// metadataURL as a client ID metadata document when the server supports
// one, else a new dynamically registered client. It returns ErrManualClient
// when the server offers neither.
func Register(ctx context.Context, hc *http.Client, d Discovery, metadataURL, redirectURI string) (Client, error) {
	c := d.client()
	switch d.Registration(metadataURL != "") {
	case "metadata_document":
		c.ID, c.AuthMethod, c.Source = metadataURL, "none", "metadata_document"
		return c, nil
	case "manual":
		return Client{}, ErrManualClient
	}
	method := pickAuthMethod(d.Server.TokenEndpointAuthMethodsSupported, false)
	if method == "" {
		return Client{}, errors.New("the authorization server supports no client authentication mcpkg can use")
	}
	reg := map[string]any{
		"client_name":                "mcpkg",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": method,
	}
	if d.Scope != "" {
		reg["scope"] = d.Scope
	}
	body, _ := json.Marshal(reg)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Server.RegistrationEndpoint, bytes.NewReader(body))
	if err != nil {
		return Client{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	// OAuth requests may carry client secrets, codes or refresh tokens.
	// A 307/308 redirect can resend that body to another origin.
	noRedirect := *hc
	noRedirect.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirect.Do(req)
	if err != nil {
		return Client{}, fmt.Errorf("couldn't register with the authorization server: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return Client{}, fmt.Errorf("the authorization server refused registration (%d%s)", resp.StatusCode, oauthError(raw))
	}
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		AuthMethod   string `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ClientID == "" {
		return Client{}, errors.New("the authorization server's registration answer has no client_id")
	}
	if out.AuthMethod == "" {
		out.AuthMethod = method
		if out.ClientSecret != "" && method == "none" {
			out.AuthMethod = "client_secret_basic"
		}
	}
	c.ID, c.Secret, c.AuthMethod, c.Source = out.ClientID, out.ClientSecret, out.AuthMethod, "registered"
	if err := c.check(); err != nil {
		return Client{}, err
	}
	return c, nil
}

// ManualClient uses a client the owner created at the authorization server.
func ManualClient(d Discovery, id, secret string) (Client, error) {
	c := d.client()
	c.ID, c.Secret, c.Source = id, secret, "manual"
	c.AuthMethod = pickAuthMethod(d.Server.TokenEndpointAuthMethodsSupported, secret != "")
	if c.AuthMethod == "" {
		return Client{}, errors.New("the authorization server supports no client authentication mcpkg can use with this client")
	}
	return c, c.check()
}

func (d Discovery) client() Client {
	return Client{RevocationEndpoint: d.Server.RevocationEndpoint, Issuer: d.Server.Issuer, AuthorizationEndpoint: d.Server.AuthorizationEndpoint, TokenEndpoint: d.Server.TokenEndpoint,
		Resource: d.Resource, Scope: d.Scope, IssParameter: d.Server.IssParameterSupported}
}

func (c Client) check() error {
	switch {
	case c.ID == "" || len(c.ID) > 2048 || len(c.Secret) > 2048:
		return errors.New("the client ID or secret is empty or too long")
	case c.AuthMethod != "none" && c.AuthMethod != "client_secret_basic" && c.AuthMethod != "client_secret_post":
		return fmt.Errorf("client authentication %q is not supported", c.AuthMethod)
	case c.AuthMethod != "none" && c.Secret == "":
		return errors.New("this client needs a secret")
	}
	return nil
}

// pickAuthMethod chooses how mcpkg authenticates at the token endpoint. An
// empty list means client_secret_basic (RFC 8414 §2).
func pickAuthMethod(supported []string, haveSecret bool) string {
	if len(supported) == 0 {
		supported = []string{"client_secret_basic"}
	}
	prefer := []string{"none", "client_secret_basic", "client_secret_post"}
	if haveSecret {
		prefer = prefer[1:]
	}
	for _, m := range prefer {
		if slices.Contains(supported, m) {
			return m
		}
	}
	return ""
}

// NewSecret returns a random value for a PKCE verifier or an OAuth state.
func NewSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// S256 is the PKCE code challenge for verifier.
func S256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// AuthorizeURL is where the browser goes to sign in.
func (c Client) AuthorizeURL(redirectURI, state, verifier string) (string, error) {
	u, err := url.Parse(c.AuthorizationEndpoint)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", c.ID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", S256(verifier))
	q.Set("code_challenge_method", "S256")
	if c.Resource != "" {
		q.Set("resource", c.Resource)
	}
	if c.Scope != "" {
		q.Set("scope", c.Scope)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// CheckIssuer applies RFC 9207 to the iss parameter of the redirect back.
func (c Client) CheckIssuer(iss string) error {
	if iss == "" && !c.IssParameter {
		return nil
	}
	if iss != c.Issuer {
		return errors.New("the sign-in came back from a different authorization server")
	}
	return nil
}

// Exchange trades an authorization code for tokens.
func (c Client) Exchange(ctx context.Context, hc *http.Client, code, verifier, redirectURI string, now time.Time) (Tokens, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI}, "code_verifier": {verifier}}
	return c.token(ctx, hc, form, now)
}

// Refresh gets a new access token. A server that doesn't rotate refresh
// tokens leaves the old one in use.
func (c Client) Refresh(ctx context.Context, hc *http.Client, refreshToken string, now time.Time) (Tokens, error) {
	t, err := c.token(ctx, hc, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}}, now)
	if err == nil && t.RefreshToken == "" {
		t.RefreshToken = refreshToken
	}
	return t, err
}

func (c Client) token(ctx context.Context, hc *http.Client, form url.Values, now time.Time) (Tokens, error) {
	if c.Resource != "" {
		form.Set("resource", c.Resource)
	}
	switch c.AuthMethod {
	case "client_secret_post":
		form.Set("client_id", c.ID)
		form.Set("client_secret", c.Secret)
	case "client_secret_basic":
	default:
		form.Set("client_id", c.ID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Tokens{}, err
	}
	if c.AuthMethod == "client_secret_basic" {
		req.SetBasicAuth(url.QueryEscape(c.ID), url.QueryEscape(c.Secret)) // RFC 6749 §2.3.1
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	// OAuth requests may carry client secrets, codes or refresh tokens.
	// A 307/308 redirect can resend that body to another origin.
	noRedirect := *hc
	noRedirect.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirect.Do(req)
	if err != nil {
		return Tokens{}, fmt.Errorf("couldn't reach the token endpoint: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error == "invalid_grant" {
			return Tokens{}, ErrInvalidGrant
		}
		return Tokens{}, fmt.Errorf("the token endpoint answered %d%s", resp.StatusCode, oauthError(raw))
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    any    `json:"expires_in"`
		RefreshToken string `json:"refresh_token"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Tokens{}, errors.New("the token endpoint's answer is not JSON")
	}
	switch {
	case !headerSafe(out.AccessToken) || out.AccessToken == "":
		return Tokens{}, errors.New("the token endpoint returned no usable access token")
	case !headerSafe(out.RefreshToken):
		return Tokens{}, errors.New("the token endpoint returned an unusable refresh token")
	case out.TokenType != "" && !strings.EqualFold(out.TokenType, "bearer"):
		return Tokens{}, fmt.Errorf("token type %q is not supported", out.TokenType)
	}
	t := Tokens{AccessToken: out.AccessToken, RefreshToken: out.RefreshToken, Scope: out.Scope}
	if s := seconds(out.ExpiresIn); s > 0 {
		t.ExpiresAt = now.Add(time.Duration(s) * time.Second)
	}
	return t, nil
}

// headerSafe is true for a value that can go in an HTTP header as is.
func headerSafe(s string) bool {
	if len(s) > MaxToken {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

func seconds(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}

// oauthError is ": <error code>" from an OAuth error body, or "".
func oauthError(raw []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Error == "" || len(e.Error) > 64 || !headerSafe(e.Error) {
		return ""
	}
	return ": " + e.Error
}

func httpsURL(s string) (*url.URL, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, false
	}
	return u, true
}
