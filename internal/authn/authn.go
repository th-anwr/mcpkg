// Package authn signs people in to the website with GitHub or Google and
// keeps their sessions (ADR-0003). It never sees a password. This is website
// sign-in only: MCP clients authenticate to gateways separately.
package authn

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	SessionCookie = "mcpkg_session"
	SessionTTL    = 30 * 24 * time.Hour
	flowCookie    = "mcpkg_signin"
	flowTTL       = 10 * time.Minute
)

// Identity is who a provider says signed in.
type Identity struct {
	IDP     string // "github" or "google"
	Subject string // the provider's stable user ID
	Email   string // set only when the provider marks it verified
	Name    string
}

// Account is a signed-in person.
type Account struct {
	ID    int64
	IDP   string
	Email string
	Name  string
}

// Service runs sign-in for the configured providers.
type Service struct {
	Providers []*Provider // in display order
	Store     Store
	SiteURL   string
	Secure    bool // send cookies over HTTPS only
	Log       *slog.Logger
	Client    *http.Client
	Now       func() time.Time
	secret    []byte // signs the sign-in round-trip cookie
}

// New returns nil when no provider has both a client ID and a secret, which
// keeps sign-in off. An empty secret gets a random per-process key, so
// sign-ins in progress don't survive a restart.
func New(providers []*Provider, store Store, siteURL, secret string, log *slog.Logger) *Service {
	var ps []*Provider
	for _, p := range providers {
		if p != nil && p.ClientID != "" && p.ClientSecret != "" {
			ps = append(ps, p)
		}
	}
	if len(ps) == 0 {
		return nil
	}
	key := make([]byte, 32)
	if secret == "" {
		_, _ = rand.Read(key)
	} else {
		sum := sha256.Sum256([]byte(secret))
		key = sum[:]
	}
	siteURL = strings.TrimRight(siteURL, "/")
	return &Service{Providers: ps, Store: store, SiteURL: siteURL, Secure: strings.HasPrefix(siteURL, "https://"),
		Log: log, Client: &http.Client{Timeout: 10 * time.Second}, Now: time.Now, secret: key}
}

func (s *Service) provider(name string) *Provider {
	for _, p := range s.Providers {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// flow is the state of one sign-in round trip, kept in a signed cookie.
type flow struct {
	Provider string `json:"p"`
	State    string `json:"s"`
	Verifier string `json:"v,omitempty"`
	Next     string `json:"n"`
	Expires  int64  `json:"e"`
}

// Start sends the browser to the provider: GET /auth/{provider}/start?next=/path.
func (s *Service) Start(w http.ResponseWriter, r *http.Request) {
	p := s.provider(r.PathValue("provider"))
	if p == nil {
		http.NotFound(w, r)
		return
	}
	f := flow{Provider: p.Name, State: randomToken(), Next: SafeNext(r.URL.Query().Get("next")), Expires: s.Now().Add(flowTTL).Unix()}
	q := url.Values{
		"client_id":     {p.ClientID},
		"redirect_uri":  {s.callbackURL(p)},
		"response_type": {"code"},
		"scope":         {strings.Join(p.Scopes, " ")},
		"state":         {f.State},
	}
	if p.PKCE {
		f.Verifier = randomToken()
		sum := sha256.Sum256([]byte(f.Verifier))
		q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
		q.Set("code_challenge_method", "S256")
	}
	for k, v := range p.ExtraAuthParams {
		q.Set(k, v)
	}
	b, _ := json.Marshal(f)
	s.setCookie(w, flowCookie, s.sign(b), "/auth/", flowTTL)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, p.AuthURL+"?"+q.Encode(), http.StatusFound)
}

// Callback finishes sign-in: GET /auth/{provider}/callback?code=...&state=...
// Any failure sends the browser to /signin with a short error code.
func (s *Service) Callback(w http.ResponseWriter, r *http.Request) {
	p := s.provider(r.PathValue("provider"))
	if p == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.setCookie(w, flowCookie, "", "/auth/", -1)
	fail := func(why string, err error) {
		if s.Log != nil {
			s.Log.Warn("sign-in failed", "provider", p.Name, "why", why, "err", err)
		}
		http.Redirect(w, r, "/signin?error="+why, http.StatusFound)
	}
	var f flow
	c, err := r.Cookie(flowCookie)
	if err != nil {
		fail("expired", nil)
		return
	}
	if b, ok := s.verify(c.Value); !ok || json.Unmarshal(b, &f) != nil || f.Provider != p.Name || s.Now().Unix() > f.Expires {
		fail("expired", nil)
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
		fail("state", nil)
		return
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		fail("cancelled", nil)
		return
	}
	id, err := s.exchange(r.Context(), p, q.Get("code"), f.Verifier)
	if err != nil {
		fail("provider", err)
		return
	}
	acct, err := s.Store.UpsertAccount(r.Context(), id)
	if err != nil {
		fail("account", err)
		return
	}
	raw := randomToken()
	if err := s.Store.CreateSession(r.Context(), acct.ID, hashToken(raw), s.Now().Add(SessionTTL), r.UserAgent()); err != nil {
		fail("session", err)
		return
	}
	s.setCookie(w, SessionCookie, raw, "/", SessionTTL)
	http.Redirect(w, r, f.Next, http.StatusFound)
}

// Current returns the signed-in account, if any.
func (s *Service) Current(r *http.Request) (Account, bool) {
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return Account{}, false
	}
	a, err := s.Store.SessionAccount(r.Context(), hashToken(c.Value), s.Now())
	if err != nil {
		if err != ErrNoSession && s.Log != nil {
			s.Log.Warn("session lookup failed", "err", err)
		}
		return Account{}, false
	}
	return a, true
}

// SignOut ends the current session. Callers must refuse cross-site requests
// first.
func (s *Service) SignOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookie); err == nil && c.Value != "" {
		if err := s.Store.DeleteSession(r.Context(), hashToken(c.Value)); err != nil && s.Log != nil {
			s.Log.Warn("sign-out failed", "err", err)
		}
	}
	s.setCookie(w, SessionCookie, "", "/", -1)
}

// exchange trades the authorization code for an access token and asks the
// provider who signed in. The token is used once and never stored.
func (s *Service) exchange(ctx context.Context, p *Provider, code, verifier string) (Identity, error) {
	form := url.Values{
		"client_id":     {p.ClientID},
		"client_secret": {p.ClientSecret},
		"code":          {code},
		"redirect_uri":  {s.callbackURL(p)},
		"grant_type":    {"authorization_code"},
	}
	if verifier != "" {
		form.Set("code_verifier", verifier)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var tok struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := s.doJSON(req, &tok); err != nil {
		return Identity{}, fmt.Errorf("token: %w", err)
	}
	if tok.AccessToken == "" {
		return Identity{}, fmt.Errorf("token: none issued (%s)", tok.Error)
	}
	return p.Identify(ctx, s, p, tok.AccessToken)
}

// apiGet fetches a JSON document with a bearer token.
func (s *Service) apiGet(ctx context.Context, u, token string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return s.doJSON(req, v)
}

func (s *Service) doJSON(req *http.Request, v any) error {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mcpkg")
	resp, err := s.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: HTTP %d", req.URL.Host, resp.StatusCode)
	}
	return json.Unmarshal(body, v)
}

func (s *Service) callbackURL(p *Provider) string { return s.SiteURL + "/auth/" + p.Name + "/callback" }

func (s *Service) setCookie(w http.ResponseWriter, name, value, path string, ttl time.Duration) {
	maxAge := int(ttl.Seconds())
	if ttl < 0 {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, Secure: s.Secure, SameSite: http.SameSiteLaxMode})
}

func (s *Service) sign(b []byte) string {
	m := hmac.New(sha256.New, s.secret)
	m.Write(b)
	return base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *Service) verify(v string) ([]byte, bool) {
	payload, mac, ok := strings.Cut(v, ".")
	if !ok {
		return nil, false
	}
	b, err1 := base64.RawURLEncoding.DecodeString(payload)
	got, err2 := base64.RawURLEncoding.DecodeString(mac)
	if err1 != nil || err2 != nil {
		return nil, false
	}
	m := hmac.New(sha256.New, s.secret)
	m.Write(b)
	return b, hmac.Equal(got, m.Sum(nil))
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

// SafeNext keeps the after-sign-in redirect on this site: a path that starts
// with exactly one slash and has no backslash or line break (browsers treat a
// backslash after the first slash like a second slash).
func SafeNext(next string) string {
	const backslash, cr, lf = 92, 13, 10
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.IndexByte(next, backslash) >= 0 || strings.IndexByte(next, cr) >= 0 || strings.IndexByte(next, lf) >= 0 {
		return "/account"
	}
	return next
}
