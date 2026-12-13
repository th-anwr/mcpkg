// Package web serves the npm-style site, agent install pages, the JSON API,
// a subregistry-compatible API (MCP Registry OpenAPI + _meta), and badges.
//
// Pages are a single template per page type filled from the database, so a new
// tool never needs a hand-written page: the pipeline fills the data, the
// template renders it.
package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	ttemplate "text/template"
	"time"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/broker"
	"github.com/mcpkg/mcpkg/internal/catalogue"
	"github.com/mcpkg/mcpkg/internal/config"
	"github.com/mcpkg/mcpkg/internal/console"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/custody/awskms"
	"github.com/mcpkg/mcpkg/internal/egress"
	"github.com/mcpkg/mcpkg/internal/gateway"
	"github.com/mcpkg/mcpkg/internal/mcpauth"
	"github.com/mcpkg/mcpkg/internal/model"
	"github.com/mcpkg/mcpkg/internal/ratelimit"
	"github.com/mcpkg/mcpkg/internal/store"
	"github.com/mcpkg/mcpkg/internal/submit"
)

//go:embed templates/*.html templates/*.tmpl
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

// staticVersions holds a short hash of each static file. Pages link to
// /static/name?v=hash, so a release reaches browsers at once although
// /static/ is cached for a day.
var staticVersions = func() map[string]string {
	out := map[string]string{}
	entries, _ := staticFS.ReadDir("static")
	for _, e := range entries {
		if b, err := staticFS.ReadFile("static/" + e.Name()); err == nil {
			sum := sha256.Sum256(b)
			out[e.Name()] = hex.EncodeToString(sum[:6])
		}
	}
	return out
}()

// staticURL is the versioned URL of one static file.
func staticURL(name string) string {
	if v, ok := staticVersions[name]; ok {
		return "/static/" + name + "?v=" + v
	}
	return "/static/" + name
}

// Server is the HTTP application.
type Server struct {
	Cfg       config.Config
	Store     *store.Store
	Resolver  *submit.Resolver
	Log       *slog.Logger
	pages     map[string]*template.Template
	text      *ttemplate.Template
	Auth      *authn.Service // nil while sign-in is off (ADR-0003)
	Console   http.Handler   // the /api/v1/ management API; nil while sign-in is off
	Gateway   *gateway.Gateway
	Catalogue *catalogue.Server
	OAuth     *mcpauth.Server

	searchMu     sync.Mutex
	searchCache  map[store.SearchParams]searchEntry
	snapMu       sync.Mutex
	snap         *catalogSnapshot
	snapBuilding bool       // a background rebuild is running
	buildMu      sync.Mutex // builds never overlap

	// Per-address limits on the public, unauthenticated surfaces (handoff S4,
	// gate TestM1_RateLimitsOnPublicEndpoints). In-memory per process; keyed by
	// ratelimit.Key (IPv6 by /64), which trusts the last X-Forwarded-For hop — correct
	// only while Caddy is the sole edge (issue N26 in ISSUES-NEW).
	searchLimit *ratelimit.Limiter // /api/search: bursts of scrapers
	startLimit  *ratelimit.Limiter // /auth/{provider}/start: sign-in brute force
	submitLimit *ratelimit.Limiter // POST /submit: submission spam

	// pageSearchLimit limits GET /search, the HTML search page (M2).
	pageSearchLimit *ratelimit.Limiter

	// catalogueLimit limits /mcp/catalogue, the catalogue connector (N4).
	catalogueLimit *ratelimit.Limiter

	srcMu       sync.Mutex
	srcCounts   map[string]int // tools per discovery source; nil until the first count
	srcAt       time.Time
	srcCounting bool
}

// catalogSnapshot holds the catalog-wide numbers and lists shown by the home
// page, /api/stats and /llms.txt. Computing them scans the whole tools table
// (about 2 seconds of database time with 185k tools, N34), so they are built
// at most once per snapshotTTL and shared by every visitor.
type catalogSnapshot struct {
	at          time.Time
	stats       store.Stats
	top, recent []*model.Tool
	categories  []store.CategoryCount
}

const snapshotTTL = time.Minute

// The per-source breakdown is refreshed in the background at most once an
// hour, and snapshots never wait for it. It used to read every tool's sources
// document (44 s on a cold cache, N40); since migration 010 it reads only the
// small source_keys column.
const (
	sourceCountsTTL     = time.Hour
	sourceCountsTimeout = 5 * time.Minute
)

// sourceCounts returns the latest per-source counts (nil before the first
// count finishes) and starts a background refresh when they are stale.
func (s *Server) sourceCounts() map[string]int {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	if (s.srcCounts == nil || time.Since(s.srcAt) >= sourceCountsTTL) && !s.srcCounting && s.Store != nil {
		s.srcCounting = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), sourceCountsTimeout)
			defer cancel()
			m, err := s.Store.SourceCounts(ctx)
			s.srcMu.Lock()
			defer s.srcMu.Unlock()
			s.srcCounting = false
			if err != nil {
				if s.Log != nil {
					s.Log.Warn("source counts failed", "err", err)
				}
				return
			}
			s.srcCounts, s.srcAt = m, time.Now()
		}()
	}
	return s.srcCounts
}

// catalog returns the current snapshot. Once one exists, a stale snapshot is
// served at once while a single background rebuild runs: rebuilding inside a
// visitor's request made the home page take about 4.8 s once a minute (N35).
// Only the very first request waits for a build.
func (s *Server) catalog() (*catalogSnapshot, error) {
	s.snapMu.Lock()
	snap := s.snap
	if snap != nil && time.Since(snap.at) >= snapshotTTL && !s.snapBuilding {
		s.snapBuilding = true
		go func() {
			defer func() {
				if r := recover(); r != nil && s.Log != nil { // no request to fail; keep the server up
					s.Log.Error("catalog snapshot rebuild panicked", "panic", r)
				}
				s.snapMu.Lock()
				s.snapBuilding = false
				s.snapMu.Unlock()
			}()
			_, _ = s.rebuildSnapshot()
		}()
	}
	s.snapMu.Unlock()
	if snap != nil {
		return snap, nil
	}
	return s.rebuildSnapshot()
}

type searchEntry struct {
	at    time.Time
	res   []*model.Tool
	total int
}

const (
	searchTTL     = 5 * time.Minute
	searchEntries = 500
)

// searchCached serves repeated public searches from memory for a few minutes:
// broad terms rank tens of thousands of rows (about 1.3 s each time). The
// key is the normalized parameters, and the cache is bounded.
func (s *Server) searchCached(ctx context.Context, p store.SearchParams) ([]*model.Tool, int, error) {
	p.Query = strings.ToLower(strings.Join(strings.Fields(p.Query), " "))
	s.searchMu.Lock()
	e, ok := s.searchCache[p]
	s.searchMu.Unlock()
	if ok && time.Since(e.at) < searchTTL {
		return e.res, e.total, nil
	}
	res, total, err := s.Store.Search(ctx, p)
	if err != nil {
		return nil, 0, err
	}
	s.searchMu.Lock()
	if s.searchCache == nil || len(s.searchCache) >= searchEntries {
		s.searchCache = map[store.SearchParams]searchEntry{} // crude but bounded
	}
	s.searchCache[p] = searchEntry{at: time.Now(), res: res, total: total}
	s.searchMu.Unlock()
	return res, total, nil
}

// Warm builds the first catalog snapshot in the background when the server
// starts, so the first visitor after a restart doesn't wait for it (it took
// 17-19 s after the v0.1.8 and v0.1.9 restarts).
func (s *Server) Warm() {
	if s.Store == nil {
		return
	}
	go func() {
		if _, err := s.rebuildSnapshot(); err != nil && s.Log != nil {
			s.Log.Warn("catalog snapshot warm-up failed", "err", err)
		}
	}()
}

// rebuildSnapshot builds and stores a new snapshot unless another caller has
// just done so. If a rebuild fails, the previous snapshot is kept.
func (s *Server) rebuildSnapshot() (*catalogSnapshot, error) {
	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	s.snapMu.Lock()
	cur := s.snap
	s.snapMu.Unlock()
	if cur != nil && time.Since(cur.at) < snapshotTTL {
		return cur, nil
	}
	// Not a request's context: a visitor who leaves must not cancel the
	// rebuild that everyone else relies on.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	n, err := s.buildSnapshot(ctx)
	if err != nil {
		if cur != nil {
			if s.Log != nil {
				s.Log.Warn("catalog snapshot rebuild failed; serving the previous one", "err", err, "age", time.Since(cur.at).Round(time.Second))
			}
			return cur, nil
		}
		return nil, err
	}
	s.snapMu.Lock()
	s.snap = n
	s.snapMu.Unlock()
	return n, nil
}

func (s *Server) buildSnapshot(ctx context.Context) (*catalogSnapshot, error) {
	n := &catalogSnapshot{at: time.Now()}
	var err error
	if n.stats, err = s.Store.Counts(ctx); err != nil {
		return nil, err
	}
	n.stats.BySource = s.sourceCounts()
	if n.top, _, err = s.Store.Search(ctx, store.SearchParams{Sort: "score", Limit: 8, SmokeStatus: "works"}); err != nil {
		return nil, err
	}
	if n.recent, _, err = s.Store.Search(ctx, store.SearchParams{Sort: "recent", Limit: 8}); err != nil {
		return nil, err
	}
	n.categories, _ = s.Store.CategoryCounts(ctx)
	return n, nil
}

// New parses templates.
func New(cfg config.Config, st *store.Store, res *submit.Resolver, log *slog.Logger) (*Server, error) {
	s := &Server{
		Cfg: cfg, Store: st, Resolver: res, Log: log, pages: map[string]*template.Template{},
		// Handoff S4: per-address limits on the public surfaces. Bursts are
		// local overload protection; they reset on restart and multiply with
		// replicas (handoff section 6).
		searchLimit: ratelimit.New(120/3600.0, 120), // search: 2/min sustained, bursts of 120
		startLimit:  ratelimit.New(60/3600.0, 30),   // sign-in start: 60/hour per address, shared by offices and carrier NAT (M2)
		submitLimit: ratelimit.New(10/3600.0, 10),   // submit: matches the DB cap of 10/hour per client
	}
	// The HTML search page: 5/min sustained, bursts of 60 (M2). The catalogue
	// connector, which agents call in bursts: 10/min sustained, bursts of 120 (N4).
	s.pageSearchLimit = ratelimit.New(300/3600.0, 60)
	s.catalogueLimit = ratelimit.New(600/3600.0, 120)
	if st != nil {
		s.Auth = authn.New([]*authn.Provider{authn.GitHub(cfg.GitHubClientID, cfg.GitHubClientSecret), authn.Google(cfg.GoogleClientID, cfg.GoogleClientSecret)},
			authn.DBStore{DB: st.DB}, cfg.SiteURL, cfg.SessionSecret, log)
		if api := console.New(st.DB, s.Auth, cfg.SiteURL, log); api != nil {
			// A malformed CUSTODY_KEY stops startup; a missing one only turns off
			// credential storage (ADR-0004).
			key, err := custody.NewServerKey(cfg.CustodyKey)
			if err != nil && !errors.Is(err, custody.ErrNoKey) {
				return nil, err
			}
			api.Custody = key
			s.Console = api
			s.Gateway = gateway.New(st.DB, key, egress.Client(egress.Options{Timeout: 60 * time.Second}), log)
			s.Gateway.SiteURL = cfg.SiteURL
			s.Catalogue = catalogue.New(st.DB, cfg.SiteURL, log)
			s.Catalogue.RankedSearch = cfg.CatalogueSearch == "ranked"
			// ADR-0010/0015: envelope-v2 credentials unwrap through the
			// broker's key service, and the console seals shared and member
			// credentials through the same broker (H2). KMS_KEY_ID turns on
			// the managed KMS adapter. BROKER_KEY_MASTER is the dev software
			// service, which Validate refuses on https sites. With neither,
			// the broker seals v1 with CUSTODY_KEY, as before.
			bk := broker.New(st.DB, nil, key, log)
			switch {
			case strings.TrimSpace(cfg.KMSKeyID) != "":
				kctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				kk, err := awskms.New(kctx, cfg.KMSKeyID)
				if err == nil {
					err = kk.Check(kctx)
				}
				cancel()
				if err != nil {
					return nil, fmt.Errorf("KMS_KEY_ID: %w", err)
				}
				bk = broker.New(st.DB, kk, key, log)
			case cfg.BrokerKeyMaster != "":
				sw, err := custody.NewSoftwareKeys(cfg.BrokerKeyMaster)
				if err != nil {
					return nil, err
				}
				bk = broker.New(st.DB, sw, key, log)
			}
			s.Gateway.Broker = bk
			api.Broker = bk
			api.ListTools = s.Gateway.ToolInfos
			// Strict call dispatch is off unless GATEWAY_DISPATCH=strict.
			if cfg.GatewayDispatch == "strict" {
				dk, err := cfg.DigestKey()
				if err != nil {
					return nil, err
				}
				s.Gateway.Strict, s.Gateway.ArgumentKey = true, dk
				api.StrictDispatch, api.RefreshSchema = true, s.Gateway.RefreshSchema
			}
			api.HTTP = s.Gateway.HTTP // upstream OAuth sign-in goes through the same egress guard (ADR-0008)
			s.OAuth = mcpauth.New(st.DB, s.Auth, cfg.SiteURL, log, s.renderConsent)
		}
	}
	for _, page := range []string{"home", "search", "tool", "submit", "review", "error", "agents", "signin", "privacy", "console", "invite", "oauth"} {
		t, err := template.New("layout.html").Funcs(funcs()).ParseFS(templateFS, "templates/layout.html", "templates/partials.html", "templates/"+page+".html")
		if err != nil {
			return nil, fmt.Errorf("template %s: %w", page, err)
		}
		s.pages[page] = t
	}
	tt, err := ttemplate.New("install.md.tmpl").Funcs(funcs()).ParseFS(templateFS, "templates/install.md.tmpl", "templates/llms.txt.tmpl")
	if err != nil {
		return nil, fmt.Errorf("text templates: %w", err)
	}
	s.text = tt
	return s, nil
}

// Handler returns the router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheFor(http.FileServerFS(static), 24*time.Hour)))
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /search", s.search)
	mux.HandleFunc("GET /tool/{slug}", s.tool)
	mux.HandleFunc("GET /tool/{slug}/install.md", s.installMD)
	mux.HandleFunc("GET /api/tools/{slug}/manifest.json", s.manifestJSON)
	mux.HandleFunc("GET /api/tools/{slug}", s.toolJSON)
	mux.HandleFunc("GET /api/bench/{slug}", s.benchJSON)
	mux.HandleFunc("GET /api/search", s.searchJSON)
	mux.HandleFunc("GET /api/stats", s.statsJSON)
	mux.HandleFunc("GET /v0.1/servers", s.subregistryList)
	mux.HandleFunc("GET /v0.1/servers/{name}/versions/{version}", s.subregistryGet)
	mux.HandleFunc("GET /badge/{file}", s.badge)
	mux.HandleFunc("GET /llms.txt", s.llms)
	mux.HandleFunc("GET /agents", s.agents)
	mux.HandleFunc("GET /privacy", s.privacy)
	mux.HandleFunc("GET /submit", s.submitForm)
	mux.HandleFunc("POST /submit", s.submitPost)
	mux.HandleFunc("GET /signin", s.signin)
	mux.HandleFunc("GET /account", s.account)
	mux.HandleFunc("POST /account/catalogue/revoke", s.accountCatalogueRevoke)
	mux.HandleFunc("POST /signout", s.signout)
	mux.HandleFunc("GET /console", s.consolePage)
	mux.HandleFunc("GET /invite", s.invitePage)
	mux.HandleFunc("GET /auth/{provider}/start", s.authStart)
	mux.HandleFunc("GET /auth/{provider}/callback", s.authCallback)
	if s.Console != nil {
		mux.Handle("/api/v1/", s.Console) // signed-in management API; never under the open CORS rule
		if api, ok := s.Console.(*console.API); ok {
			api.UpstreamRoutes(mux) // the redirect back from upstream OAuth sign-in (ADR-0008)
		}
	}
	if s.Gateway != nil {
		// Catalogue connector first, then the owner gateway (M3, ADR-0014),
		// then workspace gateways with their tokens (ADR-0004).
		mux.Handle("/mcp/catalogue", s.Catalogue.Handler())
		mux.Handle("/mcp/owner/{gateway}", s.Gateway.OwnerHandler())
		mux.Handle("/mcp/{gateway}", s.Gateway.Handler())
	}
	if s.OAuth != nil {
		s.OAuth.Routes(mux)
	}
	mux.HandleFunc("GET /admin/review", s.adminOnly(s.review))
	mux.HandleFunc("POST /admin/review/{id}", s.adminOnly(s.reviewPost))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.Store.DB.PingContext(ctx); err != nil {
			http.Error(w, "db down", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	return s.middleware(mux)
}

// Submission caps: per client and for the whole site, per hour.
const (
	submitPerClientHour = 10
	submitGlobalHour    = 300
)

// cspHeader is the site's Content-Security-Policy with the given form-action
// sources. Browsers also apply form-action to redirects that follow a form
// submission, so the OAuth consent page widens it to the one client's
// redirect origin (ADR-0005).
func cspHeader(formAction string) string {
	return "default-src 'self'; img-src 'self' data: " + cspImgSrc + "; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
		"font-src https://fonts.gstatic.com; script-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action " + formAction
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", cspHeader("'self'"))
		// Per-address limits before any handler runs; the security headers are
		// already set so the 429 answers carry them (handoff S4).
		var lim *ratelimit.Limiter
		switch {
		case r.URL.Path == "/api/search":
			lim = s.searchLimit
		case r.Method == http.MethodGet && r.URL.Path == "/search":
			lim = s.pageSearchLimit
		case r.URL.Path == "/mcp/catalogue":
			lim = s.catalogueLimit
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/auth/") && strings.HasSuffix(r.URL.Path, "/start"):
			lim = s.startLimit
		case r.Method == http.MethodPost && r.URL.Path == "/submit":
			lim = s.submitLimit
		}
		if lim != nil {
			if ok, wait := lim.Allow(ratelimit.Key(r)); !ok {
				ratelimit.RetryAfter(w, wait, "too many requests from your address")
				return
			}
		}
		if (strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/api/v1/")) || strings.HasPrefix(r.URL.Path, "/v0.1/") || r.URL.Path == "/llms.txt" || strings.HasSuffix(r.URL.Path, "/install.md") {
			h.Set("Access-Control-Allow-Origin", "*")
		}
		rec := &statusRecorder{ResponseWriter: w, code: 200}
		next.ServeHTTP(rec, r)
		if s.Log != nil && r.URL.Path != "/healthz" && !strings.HasPrefix(r.URL.Path, "/static/") {
			s.Log.Debug("http", "method", r.Method, "path", r.URL.Path, "status", rec.code, "ms", time.Since(start).Milliseconds())
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(code int) { r.code = code; r.ResponseWriter.WriteHeader(code) }

// Flush and Unwrap keep streaming responses (MCP) working through the logger.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func cacheFor(h http.Handler, d time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(d.Seconds())))
		h.ServeHTTP(w, r)
	})
}

// pageData is shared by all HTML templates.
type pageData struct {
	Site        string
	SiteURL     string
	Title       string
	Description string
	Canonical   string
	Query       string
	Nav         string
	SignIn      bool // sign-in is configured (ADR-0003)
	Providers   []*authn.Provider
	Next        string
	Account     *authn.Account // who is signed in, for the account menu; nil when nobody is
	Contact     string         // privacy contact address, when configured
	OAuth       *mcpauth.Consent

	Tool       *model.Tool
	ReadmeHTML template.HTML
	Runs       []store.CheckRun
	Tab        string
	Method     *model.InstallMethod
	Benchmarks []store.BenchmarkRow

	Results    []*model.Tool
	Total      int
	Params     store.SearchParams
	Categories []store.CategoryCount
	PrevPage   string
	NextPage   string

	Stats   store.Stats
	StatsAt time.Time
	Top     []*model.Tool
	Recent  []*model.Tool

	Message string
	Error   string
	Form    string
	Reviews []store.ReviewItem
	Status  int

	// Catalogue lists the signed-in account's catalogue connections (N3),
	// for the dashboard's account settings page.
	Catalogue []mcpauth.CatalogueConnection
}

func (s *Server) base(title, desc string) pageData {
	return pageData{Site: s.Cfg.SiteName, SiteURL: s.Cfg.SiteURL, Title: title, Description: desc, SignIn: s.Auth != nil}
}

// render writes a page. With sign-in on, it looks up who is signed in, for
// the account menu in the top bar; a nil request skips that. A page that
// names the account is marked private, so no shared cache keeps it.
func (s *Server) render(w http.ResponseWriter, r *http.Request, page string, d pageData) {
	t, ok := s.pages[page]
	if !ok {
		http.Error(w, "unknown page", 500)
		return
	}
	if d.Account == nil && r != nil && s.Auth != nil {
		if a, signedIn := s.Auth.Current(r); signedIn {
			d.Account = &a
		}
	}
	var buf strings.Builder
	if err := t.ExecuteTemplate(&buf, "layout.html", d); err != nil {
		s.Log.Error("render", "page", page, "err", err)
		http.Error(w, "template error", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if d.Account != nil && w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "private")
	}
	if d.Status != 0 {
		w.WriteHeader(d.Status)
	}
	_, _ = w.Write([]byte(buf.String()))
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request, msg string) {
	d := s.base("Not found", msg)
	d.Error, d.Status = msg, http.StatusNotFound
	s.render(w, r, "error", d)
}

func (s *Server) serverError(w http.ResponseWriter, err error) {
	s.Log.Error("request failed", "err", err)
	d := s.base("Something went wrong", "")
	d.Error, d.Status = "Something went wrong on our side. Please try again.", http.StatusInternalServerError
	s.render(w, nil, "error", d) // no session lookup: the database may be what failed
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	d := s.base(s.Cfg.SiteName+": find MCP servers and see what was checked", "Search open-source MCP servers with repo health, security scan and sandbox start-up results, plus install steps for MCP clients.")
	snap, err := s.catalog()
	if err != nil {
		s.serverError(w, err)
		return
	}
	d.Stats, d.StatsAt, d.Top, d.Recent, d.Categories = snap.stats, snap.at, snap.top, snap.recent, snap.categories
	d.Nav = "home"
	s.render(w, r, "home", d)
}

func searchParams(r *http.Request) store.SearchParams {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	limit := 20
	if l, err := strconv.Atoi(q.Get("limit")); err == nil && l > 0 && l <= 100 {
		limit = l
	}
	// remote keeps servers reachable at a URL over that transport; the
	// dashboard's add-server search asks for streamable-http.
	remote := q.Get("remote")
	if remote != "streamable-http" && remote != "sse" {
		remote = ""
	}
	return store.SearchParams{Query: strings.TrimSpace(q.Get("q")), Category: q.Get("category"), MinGrade: q.Get("grade"),
		SmokeStatus: q.Get("status"), Remote: remote, Sort: q.Get("sort"), Limit: limit, Offset: (page - 1) * limit}
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	p := searchParams(r)
	res, total, err := s.searchCached(r.Context(), p)
	if err != nil {
		s.serverError(w, err)
		return
	}
	title := "Browse MCP servers"
	if p.Query != "" {
		title = fmt.Sprintf("Results for “%s”", p.Query)
	}
	d := s.base(title, "")
	d.Results, d.Total, d.Params, d.Query, d.Nav = res, total, p, p.Query, "search"
	d.Categories, _ = s.Store.CategoryCounts(r.Context())
	page := p.Offset/p.Limit + 1
	link := func(n int) string {
		q := r.URL.Query()
		q.Set("page", strconv.Itoa(n))
		return "/search?" + q.Encode()
	}
	if page > 1 {
		d.PrevPage = link(page - 1)
	}
	if p.Offset+len(res) < total {
		d.NextPage = link(page + 1)
	}
	s.render(w, r, "search", d)
}

func (s *Server) loadTool(w http.ResponseWriter, r *http.Request) *model.Tool {
	t, err := s.Store.GetToolBySlug(r.Context(), r.PathValue("slug"))
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r, "No tool with that name.")
		return nil
	}
	if err != nil {
		s.serverError(w, err)
		return nil
	}
	if t.Visibility != "listed" {
		s.notFound(w, r, "This tool is hidden: it failed a security check or was removed by its publisher.")
		return nil
	}
	return t
}

func (s *Server) tool(w http.ResponseWriter, r *http.Request) {
	t := s.loadTool(w, r)
	if t == nil {
		return
	}
	d := s.base(t.DisplayName(), t.Summary)
	d.Tool, d.Canonical = t, s.Cfg.SiteURL+"/tool/"+t.Slug
	d.Tab = r.URL.Query().Get("tab")
	switch d.Tab {
	case "tools", "install", "health", "benchmarks":
	default:
		d.Tab = "readme"
	}
	if d.Tab == "readme" {
		d.ReadmeHTML = RenderReadme(t)
	}
	if t.Install != nil && len(t.Install.Methods) > 0 {
		d.Method = &t.Install.Methods[0]
	}
	if d.Tab == "health" {
		d.Runs, _ = s.Store.CheckRuns(r.Context(), t.ID, 30)
	}
	// Loaded on every tab: the nav shows the Benchmarks tab only when rows exist.
	d.Benchmarks, _ = s.Store.BenchmarksForTool(r.Context(), t.ID)
	s.render(w, r, "tool", d)
}

func (s *Server) installMD(w http.ResponseWriter, r *http.Request) {
	t := s.loadTool(w, r)
	if t == nil {
		return
	}
	if t.Install == nil {
		http.Error(w, "install instructions are not ready yet; this tool is still being checked", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	if err := s.text.ExecuteTemplate(w, "install.md.tmpl", map[string]any{"T": t, "M": t.Install, "Site": s.Cfg.SiteName, "SiteURL": s.Cfg.SiteURL}); err != nil {
		s.Log.Error("install.md", "err", err)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func (s *Server) manifestJSON(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.GetToolBySlug(r.Context(), r.PathValue("slug"))
	if err != nil || t.Visibility != "listed" {
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	if t.Install == nil {
		writeJSON(w, 404, map[string]string{"error": "not verified yet"})
		return
	}
	writeJSON(w, 200, t.Install)
}

// publicTool is the JSON shape of /api/tools/{slug}.
type publicTool struct {
	Slug        string          `json:"slug"`
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Summary     string          `json:"summary"`
	Description string          `json:"description,omitempty"`
	Version     string          `json:"version,omitempty"`
	Repository  string          `json:"repository,omitempty"`
	Categories  []string        `json:"categories"`
	Score       *model.Score    `json:"score,omitempty"`
	SmokeStatus string          `json:"smokeStatus"`
	Status      string          `json:"status"`
	Stars       int             `json:"stars"`
	Downloads   int64           `json:"weeklyDownloads"`
	Tools       []string        `json:"tools,omitempty"`
	VerifiedAt  *time.Time      `json:"verifiedAt,omitempty"`
	PageURL     string          `json:"pageUrl"`
	InstallMD   string          `json:"installMdUrl"`
	Manifest    string          `json:"manifestUrl"`
	Packages    []model.Package `json:"packages"`
	Remotes     []model.Remote  `json:"remotes"`
}

func (s *Server) public(t *model.Tool) publicTool {
	p := publicTool{Slug: t.Slug, Name: t.Name, Title: t.Title, Summary: t.Summary, Version: t.Version, Repository: t.RepoURL,
		Categories: t.Categories, Score: t.Score, SmokeStatus: t.SmokeStatus, Status: t.Status, Stars: t.Stars,
		Downloads: t.WeeklyDownloads, VerifiedAt: t.VerifiedAt, Packages: t.Packages, Remotes: t.Remotes,
		PageURL: s.Cfg.SiteURL + "/tool/" + t.Slug, InstallMD: s.Cfg.SiteURL + "/tool/" + t.Slug + "/install.md",
		Manifest: s.Cfg.SiteURL + "/api/tools/" + t.Slug + "/manifest.json"}
	if t.Enrich != nil {
		p.Description = t.Enrich.Description
	}
	if t.Smoke != nil {
		for _, tool := range t.Smoke.Tools {
			p.Tools = append(p.Tools, tool.Name)
		}
	}
	return p
}

func (s *Server) toolJSON(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.GetToolBySlug(r.Context(), r.PathValue("slug"))
	if err != nil || t.Visibility != "listed" {
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	writeJSON(w, 200, s.public(t))
}

func (s *Server) searchJSON(w http.ResponseWriter, r *http.Request) {
	p := searchParams(r)
	res, total, err := s.searchCached(r.Context(), p)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "search failed"})
		return
	}
	out := make([]publicTool, 0, len(res))
	for _, t := range res {
		out = append(out, s.public(t))
	}
	capped := total > store.SearchCountCap
	if capped {
		total = store.SearchCountCap
	}
	writeJSON(w, 200, map[string]any{"total": total, "total_is_lower_bound": capped, "results": out})
}

func (s *Server) statsJSON(w http.ResponseWriter, r *http.Request) {
	snap, err := s.catalog()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "stats failed"})
		return
	}
	writeJSON(w, 200, snap.stats)
}

func (s *Server) llms(w http.ResponseWriter, r *http.Request) {
	var st store.Stats
	if snap, err := s.catalog(); err == nil {
		st = snap.stats
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_ = s.text.ExecuteTemplate(w, "llms.txt.tmpl", map[string]any{"Site": s.Cfg.SiteName, "SiteURL": s.Cfg.SiteURL, "Stats": st})
}

func (s *Server) agents(w http.ResponseWriter, r *http.Request) {
	d := s.base("For AI agents", "How agents find, verify and install MCP servers from "+s.Cfg.SiteName+".")
	d.Nav = "agents"
	s.render(w, r, "agents", d)
}

func (s *Server) submitForm(w http.ResponseWriter, r *http.Request) {
	d := s.base("Add your MCP server", "Register a GitHub repo, npm/PyPI package or remote endpoint.")
	d.Nav = "submit"
	s.render(w, r, "submit", d)
}

// clientKey identifies a submitter for rate limiting. Behind Caddy the last
// X-Forwarded-For entry is the address Caddy saw; earlier entries are
// client-supplied and can be forged, so they are ignored.
func clientKey(r *http.Request) string {
	ip := r.Header.Get("X-Forwarded-For")
	if i := strings.LastIndex(ip, ","); i >= 0 {
		ip = ip[i+1:]
	}
	if ip == "" {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	sum := sha256.Sum256([]byte("mcpkg-submit:" + strings.TrimSpace(ip)))
	return hex.EncodeToString(sum[:8])
}

func (s *Server) submitPost(w http.ResponseWriter, r *http.Request) {
	d := s.base("Add your MCP server", "")
	d.Nav = "submit"
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		d.Error = "Could not read the form."
		s.render(w, r, "submit", d)
		return
	}
	link := strings.TrimSpace(r.PostFormValue("url"))
	d.Form = link
	key := clientKey(r)
	if n, err := s.Store.RecentSubmissions(r.Context(), key); err == nil && n >= submitPerClientHour {
		d.Error, d.Status = "Too many submissions from your network in the last hour. Please try again later.", http.StatusTooManyRequests
		s.render(w, r, "submit", d)
		return
	}
	if n, err := s.Store.SubmissionsLastHour(r.Context()); err == nil && n >= submitGlobalHour {
		if s.Log != nil {
			s.Log.Warn("global submission cap reached", "last_hour", n)
		}
		d.Error, d.Status = "We are receiving a lot of submissions right now. Please try again in an hour.", http.StatusTooManyRequests
		s.render(w, r, "submit", d)
		return
	}
	if len(link) > 500 {
		d.Error = "That link is too long."
		s.render(w, r, "submit", d)
		return
	}
	if s.Resolver == nil || link == "" {
		d.Error = "Paste a link first."
		s.render(w, r, "submit", d)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, _, err := s.Resolver.Submit(ctx, link)
	if err != nil {
		_ = s.Store.RecordSubmission(r.Context(), link, key, 0, "rejected", err.Error())
		d.Error = err.Error()
		s.render(w, r, "submit", d)
		return
	}
	_ = s.Store.RecordSubmission(r.Context(), link, key, res.ToolID, "accepted", "")
	t, err := s.Store.GetTool(r.Context(), res.ToolID)
	if err == nil {
		d.Message = fmt.Sprintf("Thanks! %s is queued for checks (health → security → smoke test → page). Its page will be at %s/tool/%s within a few minutes.", t.Name, s.Cfg.SiteURL, t.Slug)
	} else {
		d.Message = "Thanks! Your server is queued for checks."
	}
	d.Form = ""
	s.render(w, r, "submit", d)
}

// sameOrigin reports whether a POST comes from this site: the Origin header
// (or, without it, the Referer) must name exactly this host. A substring test
// would accept https://example.com.attacker.net; a request with neither
// header is refused, since browsers send Origin on every form POST.
func sameOrigin(r *http.Request) bool {
	src := r.Header.Get("Origin")
	if src == "" || src == "null" {
		src = r.Header.Get("Referer")
	}
	if src == "" {
		return false
	}
	u, err := url.Parse(src)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (s *Server) adminOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Cfg.AdminPassword == "" {
			http.Error(w, "admin disabled (set ADMIN_PASSWORD)", http.StatusForbidden)
			return
		}
		// CSRF guard for state-changing admin requests: same-origin only. The
		// browser re-sends Basic auth on cross-site requests, so this is the only
		// thing stopping another site from posting review decisions.
		if r.Method == http.MethodPost && !sameOrigin(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		_, pass, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(pass), []byte(s.Cfg.AdminPassword)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="mcpkg admin"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

func (s *Server) review(w http.ResponseWriter, r *http.Request) {
	d := s.base("Review queue", "")
	var err error
	if d.Reviews, err = s.Store.OpenReviews(r.Context(), 200); err != nil {
		s.serverError(w, err)
		return
	}
	s.render(w, r, "review", d)
}

func (s *Server) reviewPost(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", 400)
		return
	}
	state := r.FormValue("state")
	if state != "approved" && state != "rejected" && state != "hidden" {
		http.Error(w, "bad state", 400)
		return
	}
	if err := s.Store.ResolveReview(r.Context(), id, state, "admin"); err != nil {
		s.serverError(w, err)
		return
	}
	http.Redirect(w, r, "/admin/review", http.StatusSeeOther)
}
