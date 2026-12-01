package authn

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"
)

type memStore struct {
	mu       sync.Mutex
	nextID   int64
	accounts map[string]Account // key: idp/subject
	sessions map[string]memSession
}

type memSession struct {
	account string
	expires time.Time
}

func newMemStore() *memStore {
	return &memStore{accounts: map[string]Account{}, sessions: map[string]memSession{}}
}

func (m *memStore) UpsertAccount(_ context.Context, id Identity) (Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := id.IdP + "/" + id.Subject
	a, ok := m.accounts[k]
	if !ok {
		m.nextID++
		a = Account{ID: m.nextID, IdP: id.IdP}
	}
	a.Email, a.Name = id.Email, id.Name
	m.accounts[k] = a
	return a, nil
}

func (m *memStore) CreateSession(_ context.Context, accountID int64, h []byte, exp time.Time, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, a := range m.accounts {
		if a.ID == accountID {
			m.sessions[string(h)] = memSession{k, exp}
			return nil
		}
	}
	return errors.New("no such account")
}

func (m *memStore) SessionAccount(_ context.Context, h []byte, now time.Time) (Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[string(h)]
	if !ok || !now.Before(s.expires) {
		return Account{}, ErrNoSession
	}
	return m.accounts[s.account], nil
}

func (m *memStore) DeleteSession(_ context.Context, h []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, string(h))
	return nil
}

// fakeIdP plays both providers' token and user endpoints and records the
// PKCE verifier of the last token request.
type fakeIdP struct {
	mu       sync.Mutex
	verifier string
}

func (f *fakeIdP) lastVerifier() string { f.mu.Lock(); defer f.mu.Unlock(); return f.verifier }

func newTestService(t *testing.T) (*Service, *memStore, *fakeIdP) {
	t.Helper()
	idp := &fakeIdP{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") != "good" || r.Form.Get("client_secret") != "secret" {
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad_verification_code"})
			return
		}
		idp.mu.Lock()
		idp.verifier = r.Form.Get("code_verifier")
		idp.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
	})
	user := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(body))
		}
	}
	mux.HandleFunc("GET /user", user(`{"id":42,"login":"octo","name":""}`))
	mux.HandleFunc("GET /user/emails", user(`[{"email":"old@example.com","primary":false,"verified":true},{"email":"octo@example.com","primary":true,"verified":true}]`))
	mux.HandleFunc("GET /v1/userinfo", user(`{"sub":"g-7","email":"gee@example.com","email_verified":false,"name":"Gee"}`))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	gh, gg := GitHub("gh-id", "secret"), Google("g-id", "secret")
	for _, p := range []*Provider{gh, gg} {
		p.TokenURL, p.APIBase = srv.URL+"/token", srv.URL
	}
	st := newMemStore()
	s := New([]*Provider{gh, gg}, st, "https://mcpkg.test/", "test-secret", nil)
	return s, st, idp
}

// signIn runs Start, lets between tamper with the round trip, then runs
// Callback. It returns the callback response and the authorize query.
func signIn(t *testing.T, s *Service, provider, code string, between func(state *string, flow **http.Cookie)) (*httptest.ResponseRecorder, url.Values) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/auth/"+provider+"/start?next=/account/x", nil)
	req.SetPathValue("provider", provider)
	rec := httptest.NewRecorder()
	s.Start(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("start: HTTP %d", rec.Code)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	q := loc.Query()
	state, flow := q.Get("state"), rec.Result().Cookies()[0]
	if between != nil {
		between(&state, &flow)
	}
	cb := httptest.NewRequest(http.MethodGet, "/auth/"+provider+"/callback?code="+code+"&state="+url.QueryEscape(state), nil)
	cb.SetPathValue("provider", provider)
	if flow != nil {
		cb.AddCookie(flow)
	}
	out := httptest.NewRecorder()
	s.Callback(out, cb)
	return out, q
}

func sessionCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookie && c.Value != "" {
			return c
		}
	}
	return nil
}

func TestGitHubSignInAndOut(t *testing.T) {
	s, st, _ := newTestService(t)
	rec, q := signIn(t, s, "github", "good", nil)
	if q.Get("client_id") != "gh-id" || q.Get("redirect_uri") != "https://mcpkg.test/auth/github/callback" || q.Get("code_challenge") != "" {
		t.Errorf("authorize query: %v", q)
	}
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusFound || loc != "/account/x" {
		t.Fatalf("callback: HTTP %d to %q", rec.Code, loc)
	}
	c := sessionCookie(rec)
	if c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie: %+v", c)
	}
	if _, stored := st.sessions[c.Value]; stored {
		t.Error("the raw session token reached the store; only its hash may")
	}
	r := httptest.NewRequest(http.MethodGet, "/account", nil)
	r.AddCookie(c)
	a, ok := s.Current(r)
	if !ok || a.IdP != "github" || a.Email != "octo@example.com" || a.Name != "octo" {
		t.Errorf("current account: %+v, %v", a, ok)
	}
	s.SignOut(httptest.NewRecorder(), r)
	if _, ok := s.Current(r); ok {
		t.Error("session still valid after sign-out")
	}
}

func TestGooglePKCEAndUnverifiedEmail(t *testing.T) {
	s, _, idp := newTestService(t)
	rec, q := signIn(t, s, "google", "good", nil)
	if q.Get("code_challenge_method") != "S256" || q.Get("prompt") != "select_account" || q.Get("scope") != "openid email profile" {
		t.Errorf("authorize query: %v", q)
	}
	sum := sha256.Sum256([]byte(idp.lastVerifier()))
	if base64.RawURLEncoding.EncodeToString(sum[:]) != q.Get("code_challenge") {
		t.Error("the token request's code_verifier does not match the code_challenge")
	}
	r := httptest.NewRequest(http.MethodGet, "/account", nil)
	c := sessionCookie(rec)
	if c == nil {
		t.Fatalf("no session: %s", rec.Header().Get("Location"))
	}
	r.AddCookie(c)
	if a, ok := s.Current(r); !ok || a.Email != "" || a.Name != "Gee" {
		t.Errorf("an unverified email must not be stored: %+v", a)
	}
}

func TestCallbackRefusals(t *testing.T) {
	cases := []struct {
		name, provider, code, want string
		between                    func(state *string, flow **http.Cookie)
	}{
		{"wrong state", "github", "good", "state", func(s *string, _ **http.Cookie) { *s += "x" }},
		{"no round-trip cookie", "github", "good", "expired", func(_ *string, f **http.Cookie) { *f = nil }},
		{"tampered cookie", "github", "good", "expired", func(_ *string, f **http.Cookie) {
			c := **f
			c.Value = "x" + c.Value
			*f = &c
		}},
		{"bad code", "github", "bad", "provider", nil},
	}
	for _, c := range cases {
		s, st, _ := newTestService(t)
		rec, _ := signIn(t, s, c.provider, c.code, c.between)
		if loc := rec.Header().Get("Location"); loc != "/signin?error="+c.want || sessionCookie(rec) != nil || len(st.accounts) != 0 {
			t.Errorf("%s: redirected to %q, session %v, %d accounts", c.name, loc, sessionCookie(rec) != nil, len(st.accounts))
		}
	}

	s, st, _ := newTestService(t)
	rec, _ := signIn(t, s, "github", "good", func(_ *string, _ **http.Cookie) {
		later := time.Now().Add(flowTTL + time.Minute)
		s.Now = func() time.Time { return later }
	})
	if loc := rec.Header().Get("Location"); loc != "/signin?error=expired" || len(st.accounts) != 0 {
		t.Errorf("expired round trip: redirected to %q", loc)
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"/account/x": "/account/x", "": "/account", "//evil.example": "/account",
		"https://evil.example": "/account", "/" + string(rune(92)) + "evil.example": "/account", "/a" + string(rune(10)) + "b": "/account",
	} {
		if got := SafeNext(in); got != want {
			t.Errorf("SafeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSignInOffWithoutCredentials(t *testing.T) {
	if New([]*Provider{GitHub("", ""), Google("id", "")}, newMemStore(), "https://x.test", "", nil) != nil {
		t.Error("sign-in must stay off without a client ID and secret")
	}
	s := New([]*Provider{GitHub("", ""), Google("id", "secret")}, newMemStore(), "https://x.test", "", nil)
	if s == nil || len(s.Providers) != 1 || s.Providers[0].Name != "google" {
		t.Errorf("only configured providers are offered: %+v", s)
	}
}
