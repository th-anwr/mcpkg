// Package console is the management API behind the workspace dashboard
// (ADR-0002 step b), served under /api/v1/. Every query about one workspace
// runs inside InWorkspace, as the mcpkg_tenant role, whose row-level security
// shows only that workspace's rows (migration 006). The app's own role is used
// only for account-level steps: listing my workspaces, creating one, finding
// my membership, and accepting an invitation.
package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mcpkg/mcpkg/internal/audit"
	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/broker"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/plan"
)

// API serves /api/v1/.
type API struct {
	DB      *sql.DB
	Auth    *authn.Service
	SiteURL string
	Log     *slog.Logger
	Now     func() time.Time
	Custody *custody.ServerKey // nil when CUSTODY_KEY is unset: credentials can't be stored
	Broker  *broker.Broker     // ADR-0010/0015: envelope-v2 sealing for member credentials
	// ListTools lists a connection's upstream tools for the share dialog. The
	// gateway provides it; nil turns the tool picker off.
	ListTools func(ctx context.Context, workspaceID, connectionID, principalID int64) ([]ToolInfo, error)
	// HTTP reaches remote MCP servers and their authorization servers for
	// OAuth sign-in (ADR-0008). It must come from egress.Client; nil turns
	// sign-in off.
	HTTP *http.Client
	// StrictDispatch turns on the schema review and call approval routes
	// (GATEWAY_DISPATCH=strict, dispatch.go); off, they answer 404.
	StrictDispatch bool
	// RefreshSchema re-lists a shared connection's tools for review under
	// strict dispatch. The gateway provides it.
	RefreshSchema func(ctx context.Context, workspaceID, connectionID, principalID int64) error
	mux           *http.ServeMux
}

// New returns nil when there is no database or sign-in is off.
func New(db *sql.DB, auth *authn.Service, siteURL string, log *slog.Logger) *API {
	if db == nil || auth == nil {
		return nil
	}
	a := &API{DB: db, Auth: auth, SiteURL: strings.TrimRight(siteURL, "/"), Log: log, Now: time.Now, mux: http.NewServeMux()}
	a.mux.HandleFunc("GET /api/v1/me", a.signedIn(a.me))
	a.mux.HandleFunc("POST /api/v1/me/owner-gateway", a.signedIn(a.provisionOwnerGateway))
	a.mux.HandleFunc("POST /api/v1/workspaces", a.signedIn(a.createWorkspace))
	a.mux.HandleFunc("GET /api/v1/workspaces/{ws}", a.member(a.workspace))
	a.mux.HandleFunc("POST /api/v1/workspaces/{ws}/invites", a.member(a.createInvite))
	a.mux.HandleFunc("POST /api/v1/invites/accept", a.signedIn(a.acceptInvite))
	a.accessRoutes()
	a.callRoutes()
	a.sharingRoutes()
	a.toolPickerRoutes()
	a.upstreamRoutes()
	a.dispatchRoutes()
	return a
}

// ServeHTTP refuses state changes that are cross-site or not JSON (a plain
// HTML form can't send application/json), then routes.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if !sameOrigin(r) || err != nil || media != "application/json" {
			writeErr(w, http.StatusForbidden, "cross-site or non-JSON request refused")
			return
		}
	}
	a.mux.ServeHTTP(w, r)
}

// InWorkspace runs fn in a transaction that sees and writes only this
// workspace's rows, so a mistake in a query can't reach another workspace.
func InWorkspace(ctx context.Context, db *sql.DB, workspaceID int64, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := InWorkspaceTx(ctx, tx, workspaceID, fn); err != nil {
		return err
	}
	return tx.Commit()
}

// InWorkspaceTx scopes an already-open transaction to one workspace: the
// tenant role plus mcpkg.workspace_id, which the row-level security policies
// read (migration 006). The caller commits.
func InWorkspaceTx(ctx context.Context, tx *sql.Tx, workspaceID int64, fn func(*sql.Tx) error) error {
	if _, err := tx.ExecContext(ctx, `SET LOCAL ROLE mcpkg_tenant`); err != nil {
		return fmt.Errorf("tenant role: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('mcpkg.workspace_id', $1, true)`, strconv.FormatInt(workspaceID, 10)); err != nil {
		return fmt.Errorf("tenant scope: %w", err)
	}
	return fn(tx)
}

// Member is the caller's membership in the workspace named in the URL.
type Member struct {
	WorkspaceID int64
	PublicID    string
	Name        string
	PrincipalID int64
	Role        string // owner, admin, member or auditor
	Plan        plan.Workspace
}

type accountHandler func(w http.ResponseWriter, r *http.Request, acct authn.Account)
type memberHandler func(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member)

func (a *API) signedIn(h accountHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		acct, ok := a.Auth.Current(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, "sign in first")
			return
		}
		h(w, r, acct)
	}
}

// member resolves {ws} to the caller's active membership. Workspaces the
// caller doesn't belong to answer 404, the same as missing ones.
func (a *API) member(h memberHandler) http.HandlerFunc {
	return a.signedIn(func(w http.ResponseWriter, r *http.Request, acct authn.Account) {
		var m Member
		var paidUntil sql.NullTime
		// SECURITY DEFINER helper (ADR-0009): workspaces and principals are
		// row-level secured and the runtime role has no workspace scope yet.
		err := a.DB.QueryRowContext(r.Context(), `SELECT id, public_id, name, principal_id, role, trial_ends_at, paid_seat_blocks, paid_until
			FROM mcpkg_member_by_public_id($1, $2)`,
			r.PathValue("ws"), acct.ID).Scan(&m.WorkspaceID, &m.PublicID, &m.Name, &m.PrincipalID, &m.Role,
			&m.Plan.TrialEndsAt, &m.Plan.PaidBlocks, &paidUntil)
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "no such workspace")
			return
		}
		if err != nil {
			a.fail(w, err)
			return
		}
		m.Plan.PaidUntil = paidUntil.Time
		h(w, r, acct, m)
	})
}

func (a *API) fail(w http.ResponseWriter, err error) {
	if a.Log != nil {
		a.Log.Error("console", "err", err)
	}
	writeErr(w, http.StatusInternalServerError, "something went wrong")
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		writeErr(w, http.StatusBadRequest, "expected exactly one JSON value")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// auditAppend records one member action (ADR-0011) inside the caller's
// transaction. The payload carries allowlisted metadata only — never tokens,
// secrets, scripts, tool arguments or results.
func auditAppend(ctx context.Context, q audit.Executor, acct authn.Account, m Member, action string, payload map[string]any) error {
	id, err := audit.Append(ctx, q, audit.Event{
		ActorKind: "account", ActorID: acct.ID, AccountID: acct.ID,
		WorkspaceID: m.WorkspaceID, Action: action, Payload: payload,
	})
	if err != nil {
		return err
	}
	return audit.Outbox(ctx, q, id, "audit.control", map[string]any{}, "audit:"+id)
}

// sameOrigin is true when the Origin (or, failing that, the Referer) header
// names this host.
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

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func randomID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func hashToken(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}
