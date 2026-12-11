// Package config loads settings from environment variables (see .env.example).
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/mcpkg/mcpkg/internal/audit"
)

// Config is the full runtime configuration. Every field has a safe default
// except secrets, which are optional (features degrade gracefully without them).
type Config struct {
	DatabaseURL string
	// MigratorDatabaseURL is the owner/superuser connection used only by the
	// migrate step (ADR-0009). It defaults to DATABASE_URL for local
	// development; production points DATABASE_URL at the mcpkg_app role.
	MigratorDatabaseURL string

	SiteName      string // shown in the header and page titles
	SiteURL       string // absolute base URL, used in manifests and badges
	MetaNamespace string // reverse-DNS key for subregistry _meta, e.g. "dev.mcpkg"
	ContactEmail  string // sent in User-Agent (crates.io requires contact info)
	UserAgent     string

	// Upstream APIs (overridable for tests and mirrors).
	RegistryURL  string
	GitHubAPI    string
	GitHubToken  string
	RawGitHub    string
	NpmRegistry  string
	NpmAPI       string
	NpmAPIGapMs  int // minimum gap between npm downloads-API requests; 0 keeps the built-in 1s
	JsDelivr     string
	PyPIURL      string
	CratesAPI    string
	OSVAPI       string
	ScorecardAPI string

	// LLM (any OpenAI-compatible endpoint: vLLM, Ollama, DeepInfra, Together,
	// Groq, OpenRouter, Bedrock's OpenAI-compatible endpoint, ...).
	LLMBaseURL      string
	LLMAPIKey       string
	LLMModel        string
	LLMJSONMode     bool
	LLMReviewSample float64 // fraction of LLM outputs sent to the human review queue

	// Sandbox for smoke tests.
	Sandbox              string // docker | process | off
	SandboxImage         string
	SandboxRuntime       string // "" (runc) or "runsc" (gVisor)
	SandboxEgressNetwork string // docker network used during install only
	SandboxProxy         string // egress allowlist proxy used during install
	SandboxMemory        string
	SandboxCPUs          string

	// Benchmarks stage (docs/BENCH_GATE.md). Off until the gate is green;
	// the Benchmarks tab stays hidden without rows.
	BenchEnabled    bool   // BENCH_ENABLED
	BenchScanners   string // BENCH_SCANNERS comma list
	BenchTimeoutSec int    // BENCH_TIMEOUT_SEC per scanner
	BenchRepoDir    string // BENCH_REPO_DIR checkout cache for CLI scanners

	PipelineFile  string
	WorkerID      string
	WorkDir       string
	AdminPassword string
	// Website sign-in (ADR-0003). A provider is offered only when both its
	// client ID and secret are set.
	GitHubClientID, GitHubClientSecret string
	GoogleClientID, GoogleClientSecret string
	SessionSecret                      string // signs the sign-in round-trip cookie
	// CustodyKey seals connection credentials (ADR-0004): base64 of 32 random bytes.
	CustodyKey string
	// KMSKeyID turns on the managed KMS key service for envelope-v2
	// credentials (ADR-0010): the ARN or alias of a symmetric KMS key that the
	// owner provisions. Empty leaves it off.
	KMSKeyID string
	// BrokerKeyMaster is the DEV-ONLY software key service for envelope-v2
	// credentials (ADR-0010). Production uses the managed KMS adapter; a
	// https site configured with this is refused by Validate.
	BrokerKeyMaster string
	Addr            string
	LogLevel        string

	// AuditRetentionDays is how long audit events and their outbox rows stay
	// (ADR-0011); the scheduler deletes older ones. At least
	// audit.MinRetentionDays; zero means that minimum.
	AuditRetentionDays int

	// CatalogueSearch picks catalogue_search's matching (CATALOGUE_SEARCH):
	// literal (default), a substring match over listed entries, or ranked,
	// the website's search filters and ranking.
	CatalogueSearch string

	// GatewayDispatch picks how the gateway dispatches tool calls
	// (GATEWAY_DISPATCH): legacy (default), or strict, which adds schema
	// approval, argument checks, one-call approvals, Idempotency-Key and
	// daily call budgets.
	GatewayDispatch string
	// GatewayDigestKey keys strict dispatch's argument and Idempotency-Key
	// digests (GATEWAY_DIGEST_KEY): base64 of 32 random bytes, separate from
	// CUSTODY_KEY. GATEWAY_DISPATCH=strict needs it.
	GatewayDigestKey string
}

// Load reads the environment.
func Load() Config {
	c := Config{
		DatabaseURL:         env("DATABASE_URL", DefaultDatabaseURL),
		MigratorDatabaseURL: env("MIGRATOR_DATABASE_URL", env("DATABASE_URL", DefaultDatabaseURL)),
		SiteName:            env("SITE_NAME", "mcpkg"),
		SiteURL:             strings.TrimRight(env("SITE_URL", "http://localhost:8080"), "/"),
		MetaNamespace:       env("META_NAMESPACE", "dev.mcpkg"),
		ContactEmail:        os.Getenv("CONTACT_EMAIL"),

		RegistryURL:  strings.TrimRight(env("REGISTRY_URL", "https://registry.modelcontextprotocol.io"), "/"),
		GitHubAPI:    strings.TrimRight(env("GITHUB_API", "https://api.github.com"), "/"),
		GitHubToken:  os.Getenv("GITHUB_TOKEN"),
		RawGitHub:    strings.TrimRight(env("RAW_GITHUB", "https://raw.githubusercontent.com"), "/"),
		NpmRegistry:  strings.TrimRight(env("NPM_REGISTRY", "https://registry.npmjs.org"), "/"),
		NpmAPI:       strings.TrimRight(env("NPM_API", "https://api.npmjs.org"), "/"),
		NpmAPIGapMs:  envInt("NPM_API_GAP_MS", 0),
		JsDelivr:     strings.TrimRight(env("JSDELIVR", "https://cdn.jsdelivr.net"), "/"),
		PyPIURL:      strings.TrimRight(env("PYPI_URL", "https://pypi.org"), "/"),
		CratesAPI:    strings.TrimRight(env("CRATES_API", "https://crates.io"), "/"),
		OSVAPI:       strings.TrimRight(env("OSV_API", "https://api.osv.dev"), "/"),
		ScorecardAPI: strings.TrimRight(env("SCORECARD_API", "https://api.securityscorecards.dev"), "/"),

		LLMBaseURL:      strings.TrimRight(os.Getenv("LLM_BASE_URL"), "/"),
		LLMAPIKey:       os.Getenv("LLM_API_KEY"),
		LLMModel:        env("LLM_MODEL", "openai/gpt-oss-20b"),
		LLMJSONMode:     envBool("LLM_JSON_MODE", true),
		LLMReviewSample: envFloat("LLM_REVIEW_SAMPLE", 0.01),

		Sandbox:              env("SANDBOX", "docker"),
		SandboxImage:         env("SANDBOX_IMAGE", "mcpkg-runner:latest"),
		SandboxRuntime:       os.Getenv("SANDBOX_RUNTIME"),
		SandboxEgressNetwork: env("SANDBOX_EGRESS_NETWORK", "mcpkg-egress"),
		SandboxProxy:         env("SANDBOX_PROXY", "http://egress-proxy:3128"),
		SandboxMemory:        env("SANDBOX_MEMORY", "1g"),
		SandboxCPUs:          env("SANDBOX_CPUS", "1"),

		BenchEnabled:    envBool("BENCH_ENABLED", false),
		BenchScanners:   env("BENCH_SCANNERS", "scorecard,osv,mcp-handshake"),
		BenchTimeoutSec: envInt("BENCH_TIMEOUT_SEC", 90),
		BenchRepoDir:    os.Getenv("BENCH_REPO_DIR"),

		PipelineFile:   env("PIPELINE_FILE", "pipeline.json"),
		WorkerID:       env("WORKER_ID", hostname()),
		WorkDir:        env("WORK_DIR", os.TempDir()),
		AdminPassword:  os.Getenv("ADMIN_PASSWORD"),
		GitHubClientID: os.Getenv("GITHUB_CLIENT_ID"), GitHubClientSecret: os.Getenv("GITHUB_CLIENT_SECRET"),
		GoogleClientID: os.Getenv("GOOGLE_CLIENT_ID"), GoogleClientSecret: os.Getenv("GOOGLE_CLIENT_SECRET"),
		SessionSecret:   os.Getenv("SESSION_SECRET"),
		CustodyKey:      os.Getenv("CUSTODY_KEY"),
		KMSKeyID:        os.Getenv("KMS_KEY_ID"),
		BrokerKeyMaster: os.Getenv("BROKER_KEY_MASTER"),
		Addr:            env("ADDR", ":8080"),
		LogLevel:        env("LOG_LEVEL", "info"),

		AuditRetentionDays: envInt("AUDIT_RETENTION_DAYS", audit.MinRetentionDays),
		CatalogueSearch:    env("CATALOGUE_SEARCH", "literal"),
		GatewayDispatch:    env("GATEWAY_DISPATCH", "legacy"),
		GatewayDigestKey:   os.Getenv("GATEWAY_DIGEST_KEY"),
	}
	contact := "+" + c.SiteURL
	if c.ContactEmail != "" {
		contact += "; " + c.ContactEmail
	}
	c.UserAgent = env("USER_AGENT", c.SiteName+"-indexer/0.1 ("+contact+")")
	return c
}

// DigestKey decodes GATEWAY_DIGEST_KEY: base64 of exactly 32 bytes.
func (c Config) DigestKey() ([]byte, error) {
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(c.GatewayDigestKey))
	if err != nil || len(k) != 32 {
		return nil, errors.New("GATEWAY_DIGEST_KEY must be base64 of 32 random bytes (openssl rand -base64 32), separate from CUSTODY_KEY, when GATEWAY_DISPATCH=strict")
	}
	return k, nil
}

// MigratorURL returns the connection the migrate step must use: the owner
// credentials when configured, otherwise DATABASE_URL (local development,
// where the app and the migrator share one role).
func (c Config) MigratorURL() string {
	if c.MigratorDatabaseURL != "" {
		return c.MigratorDatabaseURL
	}
	return c.DatabaseURL
}

// DefaultDatabaseURL is the local-development database. Production must set its own.
const DefaultDatabaseURL = "postgres://postgres:postgres@127.0.0.1:5432/mcpkg?sslmode=disable"

// Validate rejects configurations that only make sense in development but
// look like production (an https SITE_URL).
func (c Config) Validate() error {
	if strings.HasPrefix(c.SiteURL, "https://") && c.Sandbox == "process" {
		return errors.New("SANDBOX=process is forbidden on a public instance")
	}
	if strings.HasPrefix(c.SiteURL, "https://") && c.DatabaseURL == DefaultDatabaseURL {
		return errors.New("SITE_URL is https but DATABASE_URL is the development default: set DATABASE_URL in .env")
	}
	if strings.TrimSpace(c.KMSKeyID) != "" && c.BrokerKeyMaster != "" {
		return errors.New("set KMS_KEY_ID or BROKER_KEY_MASTER, not both: envelope-v2 credentials use one key service (ADR-0010)")
	}
	if strings.HasPrefix(c.SiteURL, "https://") && c.BrokerKeyMaster != "" {
		return errors.New("BROKER_KEY_MASTER is a development-only software key service (ADR-0010); production must use the managed KMS adapter")
	}
	switch c.CatalogueSearch {
	case "", "literal", "ranked":
	default:
		return fmt.Errorf("CATALOGUE_SEARCH is %q; use literal or ranked", c.CatalogueSearch)
	}
	switch c.GatewayDispatch {
	case "", "legacy":
	case "strict":
		if _, err := c.DigestKey(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("GATEWAY_DISPATCH is %q; use legacy or strict", c.GatewayDispatch)
	}
	// Zero is unset: the scheduler then keeps the minimum.
	if c.AuditRetentionDays != 0 && c.AuditRetentionDays < audit.MinRetentionDays {
		return fmt.Errorf("AUDIT_RETENTION_DAYS is %d; audit events stay at least %d days (ADR-0011)", c.AuditRetentionDays, audit.MinRetentionDays)
	}
	return nil
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envFloat(key string, def float64) float64 {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return def
	}
	return f
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "worker"
	}
	return h
}
