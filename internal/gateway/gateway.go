// Package gateway is the MCP endpoint AI clients connect to:
// <site>/mcp/<gateway public id> (ADR-0004).
//
// For each request it:
//  1. authenticates the client's gateway token, which works for one gateway only;
//  2. lists the tools the caller may use from that gateway's connections; and
//  3. brokers each call: decide with the same code as the access preview,
//     record the call before dispatch, call upstream with the sealed
//     credential through the egress guard, then record the outcome.
//
// Arguments and results pass through but are never stored or logged.
package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/mcpkg/mcpkg/internal/audit"
	"github.com/mcpkg/mcpkg/internal/broker"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/console"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/mcpauth"
	"github.com/mcpkg/mcpkg/internal/plan"
	"github.com/mcpkg/mcpkg/internal/policy"
	"github.com/mcpkg/mcpkg/internal/ratelimit"
	"github.com/mcpkg/mcpkg/internal/upstream"
)

const (
	callTimeout    = 45 * time.Second // under the web server's 60 s write timeout
	toolsTTL       = 5 * time.Minute
	maxTools       = 500
	refreshTimeout = 20 * time.Second // a token refresh holds a row lock (ADR-0008)
)

// Gateway serves /mcp/{gateway}.
type Gateway struct {
	DB      *sql.DB
	Custody *custody.ServerKey // nil: no connection can be used
	Broker  *broker.Broker     // ADR-0010: credentials decrypt inside the broker
	HTTP    *http.Client       // must come from egress.Client
	Log     *slog.Logger
	Now     func() time.Time
	Version string
	SiteURL string // for the OAuth resource_metadata hint on 401
	// Strict turns on strict call dispatch (GATEWAY_DISPATCH=strict, see
	// strict.go). Off, calls take the default path unchanged.
	Strict bool
	// ArgumentKey keys strict dispatch's argument and Idempotency-Key
	// digests: exactly 32 bytes, separate from the custody keys.
	ArgumentKey []byte

	mu    sync.Mutex
	tools map[toolsKey]toolsEntry
	limit *ratelimit.Limiter // per workspace (D02)
}

// toolsKey keys the tool cache: per member and per member-credential version
// for per_member connections, so one member's list is never served to
// another (R4).
type toolsKey struct {
	connection, version        int64
	principalID, memberVersion int64
}

type toolsEntry struct {
	tools []*mcp.Tool
	at    time.Time
}

// caller is an authenticated gateway token.
type caller struct {
	workspaceID, gatewayID, principalID, tokenID int64
	// memberCredential is decided once, inside the access-check transaction:
	// a per_member call dials with the member's own credential or fails; it
	// never falls back to the shared one (R6). listing marks tool discovery,
	// which is allowed a different credential rule than calls.
	memberCredential bool
	listing          bool
	// Strict dispatch only: the caller's OAuth token row (a workspace or
	// owner-gateway token), the owner gateway, and the client's
	// Idempotency-Key and X-Mcpkg-Approval headers.
	oauthTokenID, ownerGatewayID int64
	idempotencyKey, approvalID   string
}

type callerKey struct{}

// connection is one usable upstream server in the gateway.
type connection struct {
	id                int64
	name, endpoint    string
	credVersion       int64
	kind, headerName  string
	credentialMode    string
	keyID             string
	nonce, ciphertext []byte
	envelopeVersion   string
	wrappedDEK        []byte
	wrapKeyRef        string
	wrapVersion       int
	keyVersion        int
	revision          int
}

func (c connection) sealed() custody.Sealed {
	return custody.Sealed{KeyID: c.keyID, Nonce: c.nonce, Ciphertext: c.ciphertext}
}

// toBroker is the credential row snapshot the broker works on; the plaintext
// never leaves the broker (ADR-0010).
func (c connection) toBroker() broker.Connection {
	return broker.Connection{
		ID: c.id, Kind: c.kind, HeaderName: c.headerName, CredVersion: c.credVersion,
		KeyID: c.keyID, Nonce: c.nonce, Ciphertext: c.ciphertext,
		EnvelopeVersion: c.envelopeVersion, WrappedDEK: c.wrappedDEK, WrapKeyRef: c.wrapKeyRef,
		WrapVersion: c.wrapVersion, KeyVersion: c.keyVersion, Revision: c.revision,
	}
}

// New returns a Gateway. http must be an egress-guarded client.
func New(db *sql.DB, key *custody.ServerKey, http *http.Client, log *slog.Logger) *Gateway {
	return &Gateway{DB: db, Custody: key, HTTP: http, Log: log, Now: time.Now, Version: "1", tools: map[toolsKey]toolsEntry{},
		limit: ratelimit.New(10, 40),
		// ADR-0010: credentials decrypt inside the broker. Keys is nil until
		// a key service is configured; envelope v2 then fails closed.
		Broker: broker.New(db, nil, key, log)}
}

type ownerCaller struct {
	gatewayID int64
	// Strict dispatch only: the owner token's row and the client's
	// Idempotency-Key and X-Mcpkg-Approval headers.
	tokenID                    int64
	idempotencyKey, approvalID string
}

type ownerKey struct{}

// OwnerHandler serves /mcp/owner/{gateway} (M3, ADR-0014): the owner's
// canonical gateway across every attached workspace. Only an owner-gateway
// OAuth access token bound to this exact gateway works; workspace gateway
// tokens are refused here.
func (g *Gateway) OwnerHandler() http.Handler {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		oc, ok := r.Context().Value(ownerKey{}).(ownerCaller)
		if !ok {
			return nil
		}
		return g.ownerServer(r.Context(), oc)
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 1 << 20})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		pub := r.PathValue("gateway")
		if !ownerIDPattern.MatchString(pub) {
			http.NotFound(w, r)
			return
		}
		deny := func() {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="mcpkg gateway", resource_metadata="%s"`,
				mcpauth.OwnerMetadataURL(g.SiteURL, pub)))
			http.Error(w, "sign in with OAuth first (see the resource metadata)", http.StatusUnauthorized)
		}
		auth := r.Header.Get("Authorization")
		token, ok := strings.CutPrefix(auth, "Bearer ")
		if !ok || token == "" {
			deny()
			return
		}
		ownerID, err := mcpauth.VerifyOwnerAccessToken(r.Context(), g.DB, token, g.Now())
		if err != nil {
			deny()
			return
		}
		var want int64
		if err := g.DB.QueryRowContext(r.Context(), `SELECT mcpkg_owner_gateway_id_for_public($1)`, pub).Scan(&want); err != nil {
			http.NotFound(w, r)
			return
		}
		if want != ownerID {
			http.Error(w, "this token belongs to a different owner gateway", http.StatusForbidden)
			return
		}
		oc := ownerCaller{gatewayID: ownerID}
		if g.Strict {
			// Strict dispatch re-checks this token at admission and dispatch.
			if oc.tokenID, err = mcpauth.OwnerAccessTokenID(r.Context(), g.DB, token); err != nil {
				deny()
				return
			}
			oc.idempotencyKey, oc.approvalID = r.Header.Get("Idempotency-Key"), r.Header.Get("X-Mcpkg-Approval")
		}
		mcpHandler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ownerKey{}, oc)))
	})
}

var ownerIDPattern = regexp.MustCompile(`^own_[0-9a-f]{16}$`)

// ownerServer builds a server over every attached workspace's ready
// connections. Each call is decided in the owning workspace, anchored at its
// default shared gateway, as the owner account's own principal (M3,
// ADR-0014). P3: the principal is resolved from the owner account — never
// from another owner of the workspace — and re-resolved on every call. P4:
// an expired workspace's tools are skipped at listing and refused at call
// time. P5: tool names carry the workspace and connection so equal names
// stay apart.
func (g *Gateway) ownerServer(ctx context.Context, oc ownerCaller) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "mcpkg-owner-gateway", Version: g.Version}, nil)
	var ownerAccountID int64
	if err := g.DB.QueryRowContext(ctx, `SELECT mcpkg_owner_gateway_account_for_id($1)`, oc.gatewayID).Scan(&ownerAccountID); err != nil || ownerAccountID == 0 {
		if err != nil {
			g.logErr("owner account", err)
		}
		return srv
	}
	var tools []exposed
	seen := map[string]bool{}
	rows, err := g.DB.QueryContext(ctx, `SELECT workspace_id FROM mcpkg_owner_gateway_workspaces($1)`, oc.gatewayID)
	if err != nil {
		g.logErr("owner workspaces", err)
		return srv
	}
	var wsIDs []int64
	for rows.Next() {
		var ws int64
		if err := rows.Scan(&ws); err != nil {
			g.logErr("owner workspaces scan", err)
			return srv
		}
		wsIDs = append(wsIDs, ws)
	}
	_ = rows.Close()
	for _, wsID := range wsIDs {
		c, refuse, err := g.ownerCallerFor(ctx, wsID, oc.gatewayID, ownerAccountID)
		if refuse != "" || err != nil || c.principalID == 0 {
			if err != nil {
				g.logErr("owner workspace "+strconv.FormatInt(wsID, 10), err)
			}
			continue // expired plan, or the account no longer qualifies (detached)
		}
		var conns []connection
		err = console.InWorkspace(ctx, g.DB, wsID, func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT cn.id, cn.name, cn.endpoint_url, cc.version, cc.kind, cc.header_name, cc.key_id, cc.nonce, cc.ciphertext,
					COALESCE(cc.envelope_version, 'v1'), cc.wrapped_dek, COALESCE(cc.wrap_key_ref, ''), COALESCE(cc.wrap_version, 0),
					COALESCE(cc.key_version, 0), COALESCE(cc.credential_revision, 1), COALESCE(cn.credential_mode, 'shared')
				FROM connections cn JOIN connection_credentials cc ON cc.connection_id = cn.id
				WHERE cn.workspace_id = $1 AND cn.status = 'ready' AND (cn.scope = 'workspace' OR cn.owner_id = $2)
				ORDER BY cn.id`, wsID, c.principalID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var x connection
				if err := rows.Scan(&x.id, &x.name, &x.endpoint, &x.credVersion, &x.kind, &x.headerName, &x.keyID, &x.nonce, &x.ciphertext,
					&x.envelopeVersion, &x.wrappedDEK, &x.wrapKeyRef, &x.wrapVersion, &x.keyVersion, &x.revision, &x.credentialMode); err != nil {
					return err
				}
				conns = append(conns, x)
			}
			return rows.Err()
		})
		if err != nil {
			g.logErr("owner workspace tools "+strconv.FormatInt(wsID, 10), err)
			continue
		}
		for _, conn := range conns {
			ts, err := g.upstreamTools(ctx, caller{workspaceID: wsID, principalID: c.principalID, listing: true}, conn)
			if errors.Is(err, errNoMemberCredential) {
				// The owner sees a connect hint, named like the other owner-gateway
				// tools, instead of a silent skip.
				name := "connect_first@w" + strconv.FormatInt(wsID, 10) + "_c" + strconv.FormatInt(conn.id, 10)
				if !seen[name] {
					seen[name] = true
					tools = append(tools, exposed{tool: &mcp.Tool{
						Name:        name,
						Description: describe(conn.name, "Connect your own account to use this connection's tools; the shared account is never used on your behalf."),
						InputSchema: objectSchema(map[string]any{}),
					}, handler: g.memberConnectHandler(c, conn)})
				}
				continue
			}
			if err != nil {
				continue
			}
			if g.Strict {
				if ts, err = g.approvedTools(ctx, c, conn); err != nil {
					continue
				}
			}
			for _, t := range ts {
				// P5: the exposed name carries the immutable workspace and
				// connection binding, and still contains the upstream name.
				name := t.Name + "@w" + strconv.FormatInt(wsID, 10) + "_c" + strconv.FormatInt(conn.id, 10)
				if seen[name] {
					continue
				}
				seen[name] = true
				exposedTool := *t
				exposedTool.Name = name
				tools = append(tools, exposed{tool: &exposedTool,
					handler: g.ownerToolHandler(oc, wsID, ownerAccountID, conn, t.Name)})
			}
		}
	}
	srv.AddTool(&mcp.Tool{Name: "search_tools", Description: "Find tools you may call through this owner gateway. " +
		"Returns matching tool names, descriptions and input schemas; then use call_tool.", InputSchema: searchSchema}, searchHandler(tools))
	srv.AddTool(&mcp.Tool{Name: "call_tool", Description: "Call a tool found with search_tools. Access is checked again for every call.",
		InputSchema: callSchema}, g.callHandler(tools, nil))
	return srv
}

// ownerCallerFor resolves the owner account's principal and the workspace's
// plan gate inside a scoped transaction. refuse is a non-empty client message
// when the workspace's plan forbids gateway use. When the account no longer
// owns the workspace, the attachment is dropped and no caller is returned
// (P3). Runs on every call too, so access changes take effect immediately.
func (g *Gateway) ownerCallerFor(ctx context.Context, wsID, ownerGatewayID, ownerAccountID int64) (caller, string, error) {
	var c caller
	refuse := ""
	err := console.InWorkspace(ctx, g.DB, wsID, func(tx *sql.Tx) error {
		var p plan.Workspace
		var paidUntil sql.NullTime
		if err := tx.QueryRowContext(ctx, `SELECT trial_ends_at, paid_seat_blocks, paid_until FROM workspaces WHERE id = $1`, wsID).
			Scan(&p.TrialEndsAt, &p.PaidBlocks, &paidUntil); err != nil {
			return err
		}
		p.PaidUntil = paidUntil.Time
		if !p.GatewayAllowed(g.Now()) {
			refuse = "This workspace's free month is over, so its tools can't be used until it has a paid plan."
			return nil
		}
		var gwID, principalID int64
		err := tx.QueryRowContext(ctx, `SELECT g.id, p.id FROM gateways g
			JOIN principals p ON p.workspace_id = g.workspace_id AND p.account_id = $2 AND p.status = 'active'
			WHERE g.workspace_id = $1 AND g.is_default LIMIT 1`, wsID, ownerAccountID).
			Scan(&gwID, &principalID)
		if errors.Is(err, sql.ErrNoRows) {
			// The account no longer qualifies: detach this workspace (P3).
			_, derr := tx.ExecContext(ctx, `DELETE FROM gateway_workspaces WHERE owner_gateway_id = $1 AND workspace_id = $2`,
				ownerGatewayID, wsID)
			return derr
		}
		if err != nil {
			return err
		}
		c = caller{workspaceID: wsID, principalID: principalID, gatewayID: gwID}
		return nil
	})
	if refuse != "" {
		return caller{}, refuse, nil
	}
	if err != nil {
		return caller{}, "", err
	}
	return c, "", nil
}

// ownerToolHandler re-resolves the owner caller on every call (P3/P4) and
// then runs the normal brokered handler with the connection's original tool
// name.
func (g *Gateway) ownerToolHandler(oc ownerCaller, wsID, ownerAccountID int64, conn connection, toolName string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		c, refuse, err := g.ownerCallerFor(ctx, wsID, oc.gatewayID, ownerAccountID)
		if refuse != "" {
			return errorResult(refuse), nil
		}
		if err != nil {
			g.logErr("owner call "+strconv.FormatInt(wsID, 10), err)
			return errorResult("mcpkg couldn't check your access right now, so the call was not sent."), nil
		}
		if c.principalID == 0 {
			return errorResult("You no longer have access to this workspace's tools."), nil
		}
		if g.Strict {
			c.oauthTokenID, c.ownerGatewayID = oc.tokenID, oc.gatewayID
			c.idempotencyKey, c.approvalID = oc.idempotencyKey, oc.approvalID
		}
		return g.handlerFor(c, conn, toolName)(ctx, req)
	}
}

// Handler authenticates, then hands the request to a stateless MCP server
// built for this caller.
func (g *Gateway) Handler() http.Handler {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		c, ok := r.Context().Value(callerKey{}).(caller)
		if !ok {
			return nil
		}
		return g.serverFor(r.Context(), c)
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 1 << 20})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		c, code, msg := g.authenticate(r)
		if code != 0 {
			if code == http.StatusUnauthorized {
				challenge := `Bearer realm="mcpkg gateway"`
				if pub := r.PathValue("gateway"); publicIDPattern.MatchString(pub) && g.SiteURL != "" {
					challenge += `, resource_metadata="` + mcpauth.MetadataURL(g.SiteURL, pub) + `"`
				}
				w.Header().Set("WWW-Authenticate", challenge)
			}
			http.Error(w, msg, code)
			return
		}
		if ok, wait := g.limit.Allow("ws:" + strconv.FormatInt(c.workspaceID, 10)); !ok {
			ratelimit.RetryAfter(w, wait, "too many requests for this workspace; slow down")
			return
		}
		if g.Strict {
			c.idempotencyKey, c.approvalID = r.Header.Get("Idempotency-Key"), r.Header.Get("X-Mcpkg-Approval")
		}
		mcpHandler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, c)))
	})
}

// authenticate checks the bearer token, that it belongs to this gateway, the
// workspace's plan, and the caller's current access to the gateway.
func (g *Gateway) authenticate(r *http.Request) (caller, int, string) {
	auth := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(auth, "Bearer ")
	var c caller
	var publicID string
	var p plan.Workspace
	now := g.Now()
	ctx := r.Context()
	switch {
	case ok && strings.HasPrefix(token, mcpauth.AccessPrefix): // OAuth (ADR-0005)
		oc, err := mcpauth.VerifyAccessToken(ctx, g.DB, token, now)
		if errors.Is(err, mcpauth.ErrInvalidToken) {
			return caller{}, http.StatusUnauthorized, "this access token is unknown, revoked or expired"
		}
		if err != nil {
			g.logErr("oauth token lookup", err)
			return caller{}, http.StatusInternalServerError, "something went wrong"
		}
		c = caller{workspaceID: oc.WorkspaceID, gatewayID: oc.GatewayID, principalID: oc.PrincipalID, oauthTokenID: oc.TokenID}
		publicID, p = oc.GatewayPublicID, oc.Plan
	case ok && strings.HasPrefix(token, console.TokenPrefix): // gateway token (ADR-0004)
		sum := sha256.Sum256([]byte(token))
		var expires time.Time
		var revoked bool
		var paidUntil sql.NullTime
		// Account-level lookup by token hash, before any workspace is known.
		// SECURITY DEFINER helper (ADR-0009): the join spans RLS tables.
		err := g.DB.QueryRowContext(ctx, `SELECT id, workspace_id, gateway_id, principal_id, expires_at, revoked, public_id,
				trial_ends_at, paid_seat_blocks, paid_until
			FROM mcpkg_gateway_token_by_hash($1)`, sum[:]).Scan(&c.tokenID, &c.workspaceID, &c.gatewayID, &c.principalID, &expires, &revoked,
			&publicID, &p.TrialEndsAt, &p.PaidBlocks, &paidUntil)
		switch {
		case errors.Is(err, sql.ErrNoRows), err == nil && (revoked || !now.Before(expires)):
			return caller{}, http.StatusUnauthorized, "this gateway token is unknown, revoked or expired"
		case err != nil:
			g.logErr("token lookup", err)
			return caller{}, http.StatusInternalServerError, "something went wrong"
		}
		p.PaidUntil = paidUntil.Time
	default:
		return caller{}, http.StatusUnauthorized, "sign in with OAuth, or send a gateway token as 'Authorization: Bearer mcpkg_gw_...'"
	}
	switch {
	case publicID != r.PathValue("gateway"):
		return caller{}, http.StatusForbidden, "this token belongs to a different gateway"
	}
	if !p.GatewayAllowed(now) {
		return caller{}, http.StatusPaymentRequired, "plan_required: the workspace's free month is over"
	}
	var d policy.Decision
	err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
		var err error
		if d, err = console.DecideGateway(ctx, tx, c.workspaceID, c.principalID, c.gatewayID, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE gateway_tokens SET last_used_at = now()
			WHERE workspace_id = $1 AND id = $2 AND (last_used_at IS NULL OR last_used_at < now() - interval '5 minutes')`, c.workspaceID, c.tokenID)
		return err
	})
	if err != nil {
		g.logErr("gateway access", err)
		return caller{}, http.StatusInternalServerError, "something went wrong"
	}
	if !d.Allowed {
		return caller{}, http.StatusForbidden, "no access to this gateway: " + d.Reason
	}
	return c, 0, ""
}

// connections returns the gateway's tool mode and its connections that have
// a credential.
func (g *Gateway) connections(ctx context.Context, c caller) (string, []connection, error) {
	var out []connection
	mode := "direct"
	err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT tool_mode FROM gateways WHERE workspace_id = $1 AND id = $2`, c.workspaceID, c.gatewayID).Scan(&mode); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT cn.id, cn.name, cn.endpoint_url, cc.version, cc.kind, cc.header_name, cc.key_id, cc.nonce, cc.ciphertext,
				COALESCE(cc.envelope_version, 'v1'), cc.wrapped_dek, COALESCE(cc.wrap_key_ref, ''), COALESCE(cc.wrap_version, 0),
				COALESCE(cc.key_version, 0), COALESCE(cc.credential_revision, 1), COALESCE(cn.credential_mode, 'shared')
			FROM gateway_connections gc
			JOIN connections cn ON cn.workspace_id = gc.workspace_id AND cn.id = gc.connection_id
			JOIN connection_credentials cc ON cc.connection_id = cn.id
			WHERE gc.workspace_id = $1 AND gc.gateway_id = $2 AND cn.status = 'ready' ORDER BY cn.id`, c.workspaceID, c.gatewayID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x connection
			if err := rows.Scan(&x.id, &x.name, &x.endpoint, &x.credVersion, &x.kind, &x.headerName, &x.keyID, &x.nonce, &x.ciphertext,
				&x.envelopeVersion, &x.wrappedDEK, &x.wrapKeyRef, &x.wrapVersion, &x.keyVersion, &x.revision, &x.credentialMode); err != nil {
				return err
			}
			out = append(out, x)
		}
		return rows.Err()
	})
	return mode, out, err
}

// exposed is one tool the caller may use, as the gateway shows it.
type exposed struct {
	tool    *mcp.Tool
	handler mcp.ToolHandler
}

// allowedTools lists exactly the tools this caller may call, with their
// brokered handlers. Every call is decided again at call time, so grants
// removed after discovery still take effect (G04).
func (g *Gateway) allowedTools(ctx context.Context, c caller, conns []connection) ([]exposed, []memberConn) {
	var out []exposed
	var members []memberConn
	seen := map[string]bool{}
	for _, conn := range conns {
		var req policy.Request
		var grants []policy.Grant
		err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
			var err error
			req, grants, err = console.LoadCallInputs(ctx, tx, c.workspaceID, c.principalID, c.gatewayID, conn.id)
			return err
		})
		if err != nil {
			g.logErr("load access", err)
			continue
		}
		tools, err := g.upstreamTools(ctx, caller{workspaceID: c.workspaceID, principalID: c.principalID, listing: true}, conn)
		if errors.Is(err, errNoMemberCredential) {
			// R7: never list with the shared credential. The connect-first
			// entry tells the member what to do; calls to the hidden tool
			// names are refused with member_connect_required after their own
			// access decision (callHandler in discovery mode, the receiving
			// middleware in direct mode).
			name := exposedName(conn.id, "connect_first")
			if !seen[name] && len(seen) < maxTools {
				seen[name] = true
				out = append(out, exposed{tool: &mcp.Tool{
					Name:        name,
					Description: describe(conn.name, "Connect your own account to use this connection's tools; the shared account is never used on your behalf."),
					InputSchema: objectSchema(map[string]any{}),
				}, handler: g.memberConnectHandler(c, conn)})
				members = append(members, memberConn{workspaceID: c.workspaceID, gatewayID: c.gatewayID,
					principalID: c.principalID, connID: conn.id})
			}
			continue
		}
		if err != nil {
			g.logWarn("upstream tools/list failed", "connection", conn.id, "err", err)
			continue
		}
		if g.Strict {
			// Strict dispatch lists the approved tools only (strict_schema.go).
			if tools, err = g.approvedTools(ctx, c, conn); err != nil {
				g.logWarn("approved tools", "connection", conn.id, "err", err)
				continue
			}
		}
		for _, t := range tools {
			req.Tool, req.Now = t.Name, g.Now()
			if d := policy.Decide(req, grants); !d.Allowed || (d.RequireApproval && !g.Strict) {
				continue // the default dispatch has no approvals, so such tools stay hidden
			}
			name := exposedName(conn.id, t.Name)
			if seen[name] || len(seen) >= maxTools {
				continue
			}
			seen[name] = true
			out = append(out, exposed{tool: &mcp.Tool{
				Name:        name,
				Title:       t.Title,
				Description: describe(conn.name, t.Description),
				InputSchema: objectSchema(t.InputSchema),
				Annotations: t.Annotations,
			}, handler: g.handlerFor(c, conn, t.Name)})
		}
	}
	return out, members
}

// memberConn is a per_member connection the caller may use but has no
// credential for (R7).
type memberConn struct {
	workspaceID, gatewayID, principalID, connID int64
}

// memberConnectMessage is the shared refusal text for per_member calls by a
// member without their own credential.
const memberConnectMessage = "This connection uses per-member accounts. Connect your own account first (member_connect_required); the shared account is never used on your behalf."

// memberRefusal decides one call to a hidden per_member tool name and returns
// the refusal result, shared by the direct-mode middleware and the discovery
// call_tool handler: an approval-requiring or allowed call gets
// member_connect_required, a failed access check gets the access-error
// message, and a denied call is left to the caller's usual unknown-tool
// answer (handled=false).
func (g *Gateway) memberRefusal(ctx context.Context, m memberConn, tool string) (*mcp.CallToolResult, bool) {
	var d policy.Decision
	err := console.InWorkspace(ctx, g.DB, m.workspaceID, func(tx *sql.Tx) error {
		var err error
		d, err = console.DecideCall(ctx, tx, m.workspaceID, m.principalID, m.gatewayID, m.connID, tool, g.Now())
		return err
	})
	if err != nil {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{
			Text: "mcpkg couldn't check your access right now, so the call was not sent.",
		}}}, true
	}
	if d.Allowed || d.RequireApproval {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: memberConnectMessage}}}, true
	}
	return nil, false
}

// memberConnectHandler answers the connect-first entry: the member is told
// to connect their own account.
func (g *Gateway) memberConnectHandler(c caller, conn connection) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return errorResult(memberConnectMessage), nil
	}
}

// directMemberGuard is a receiving middleware for direct mode (R7): the real
// tool names of per_member connections aren't registered, so a tools/call for
// one is decided here and refused with member_connect_required — the MCP
// client sees the message instead of a transport-level "unknown tool".
func (g *Gateway) directMemberGuard(members []memberConn) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				if cr, ok := req.(*mcp.CallToolRequest); ok && cr.Params != nil {
					for _, m := range members {
						prefix := exposedName(m.connID, "")
						if !strings.HasPrefix(cr.Params.Name, prefix) {
							continue
						}
						if res, handled := g.memberRefusal(ctx, m, strings.TrimPrefix(cr.Params.Name, prefix)); handled {
							return res, nil
						}
						// Denied: fall through to the SDK's unknown-tool error.
						break
					}
				}
			}
			return next(ctx, method, req)
		}
	}
}

// serverFor builds the MCP server for one request: every allowed tool in
// direct mode, or search_tools and call_tool in discovery mode (ADR-0006).
func (g *Gateway) serverFor(ctx context.Context, c caller) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "mcpkg-gateway", Version: g.Version}, nil)
	mode, conns, err := g.connections(ctx, c)
	if err != nil {
		g.logErr("list connections", err)
		return srv
	}
	tools, members := g.allowedTools(ctx, c, conns)
	if mode != "discovery" {
		// R7 (direct mode): per_member tools the caller can't use yet aren't
		// registered; the receiving middleware refuses their names with
		// member_connect_required after an access decision.
		if len(members) > 0 {
			srv.AddReceivingMiddleware(g.directMemberGuard(members))
		}
		for _, t := range tools {
			srv.AddTool(t.tool, t.handler)
		}
		return srv
	}
	srv.AddTool(&mcp.Tool{Name: "search_tools", Description: "Find tools you may call through this mcpkg gateway. " +
		"Returns matching tool names, descriptions and input schemas; then use call_tool.", InputSchema: searchSchema}, searchHandler(tools))
	srv.AddTool(&mcp.Tool{Name: "call_tool", Description: "Call a tool found with search_tools. Access is checked again for every call.",
		InputSchema: callSchema}, g.callHandler(tools, members))
	return srv
}

var (
	searchSchema = json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Words to look for in tool names and descriptions; empty lists the first tools."},` +
		`"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`)
	callSchema = json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"A tool name from search_tools."},` +
		`"arguments":{"type":"object","description":"Arguments matching that tool's input schema."}},"required":["name"],"additionalProperties":false}`)
)

// searchHandler matches every query word against tool names and
// descriptions. It returns only tools the caller may use.
func searchHandler(tools []exposed) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &in)
		if in.Limit < 1 || in.Limit > 20 {
			in.Limit = 8
		}
		words := strings.Fields(strings.ToLower(in.Query))
		type hit struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema any    `json:"input_schema"`
		}
		hits := []hit{}
		for _, t := range tools {
			text := strings.ToLower(t.tool.Name + " " + t.tool.Description)
			match := true
			for _, w := range words {
				match = match && strings.Contains(text, w)
			}
			if match {
				hits = append(hits, hit{t.tool.Name, t.tool.Description, t.tool.InputSchema})
			}
			if len(hits) >= in.Limit {
				break
			}
		}
		b, _ := json.Marshal(map[string]any{"tools": hits, "total_allowed": len(tools)})
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil
	}
}

// callHandler routes to an allowed tool's brokered handler. For per_member
// connections where the caller has no credential (R7), the real tool names
// aren't listed: a name under one of those connections is decided again at
// call time, and refused with member_connect_required when access exists.
func (g *Gateway) callHandler(tools []exposed, members []memberConn) mcp.ToolHandler {
	byName := map[string]mcp.ToolHandler{}
	for _, t := range tools {
		byName[t.tool.Name] = t.handler
	}
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params.Arguments, &in); err != nil || in.Name == "" {
			return errorResult("call_tool needs a tool name from search_tools."), nil
		}
		h, ok := byName[in.Name]
		if !ok {
			for _, m := range members {
				prefix := exposedName(m.connID, "")
				if !strings.HasPrefix(in.Name, prefix) {
					continue
				}
				if res, handled := g.memberRefusal(ctx, m, strings.TrimPrefix(in.Name, prefix)); handled {
					return res, nil
				}
				break // denied: the unknown-tool answer below
			}
			return errorResult("Unknown tool, or one you may not use. Use search_tools to find tools you may call."), nil
		}
		if len(in.Arguments) == 0 {
			in.Arguments = json.RawMessage(`{}`)
		}
		return h(ctx, &mcp.CallToolRequest{Session: req.Session, Params: &mcp.CallToolParamsRaw{Name: in.Name, Arguments: in.Arguments}, Extra: req.Extra})
	}
}

// ToolInfos lists one connection's upstream tools for the console's share
// dialog (ADR-0007), through the same cache as tools/list. The console
// checks who may ask.
func (g *Gateway) ToolInfos(ctx context.Context, workspaceID, connectionID, principalID int64) ([]console.ToolInfo, error) {
	var conn connection
	var status string
	var hasCredential bool
	err := console.InWorkspace(ctx, g.DB, workspaceID, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT cn.id, cn.name, cn.endpoint_url, cn.status, cc.connection_id IS NOT NULL, COALESCE(cc.version, 0),
				COALESCE(cc.kind, ''), COALESCE(cc.header_name, ''), COALESCE(cc.key_id, ''), cc.nonce, cc.ciphertext,
				COALESCE(cc.envelope_version, 'v1'), cc.wrapped_dek, COALESCE(cc.wrap_key_ref, ''), COALESCE(cc.wrap_version, 0),
				COALESCE(cc.key_version, 0), COALESCE(cc.credential_revision, 1), COALESCE(cn.credential_mode, 'shared')
			FROM connections cn LEFT JOIN connection_credentials cc ON cc.connection_id = cn.id
			WHERE cn.workspace_id = $1 AND cn.id = $2 AND (cn.scope = 'workspace' OR cn.owner_id = $3)`, workspaceID, connectionID, principalID).
			Scan(&conn.id, &conn.name, &conn.endpoint, &status, &hasCredential, &conn.credVersion, &conn.kind, &conn.headerName, &conn.keyID, &conn.nonce, &conn.ciphertext,
				&conn.envelopeVersion, &conn.wrappedDEK, &conn.wrapKeyRef, &conn.wrapVersion, &conn.keyVersion, &conn.revision, &conn.credentialMode)
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, console.ErrNoConnection
	case err != nil:
		return nil, err
	case !hasCredential || status != "ready":
		return nil, console.ErrNotReady
	}
	tools, err := g.upstreamTools(ctx, caller{workspaceID: workspaceID, listing: true}, conn)
	if err != nil {
		return nil, err
	}
	out := make([]console.ToolInfo, 0, len(tools))
	for _, t := range tools {
		info := console.ToolInfo{Name: t.Name, Title: t.Title, Description: shorten(t.Description, 300)}
		if a := t.Annotations; a != nil {
			if info.Title == "" {
				info.Title = a.Title
			}
			info.ReadOnly = a.ReadOnlyHint
			info.Destructive = !a.ReadOnlyHint && a.DestructiveHint != nil && *a.DestructiveHint
		}
		pickerDefinition(&info, t)
		out = append(out, info)
	}
	return out, nil
}

// shorten cuts s to at most n bytes without splitting a character.
func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// maxToolCacheEntries caps the tool cache; per-member keys make it grow with
// members × connections × credential versions (nit: evict expired entries,
// then clear when still over the cap).
const maxToolCacheEntries = 4096

// errNoMemberCredential means a per_member listing was asked for a member
// with no credential of their own: nothing is listed and nothing is cached
// (R7); the caller shows the connect-first entry instead.
var errNoMemberCredential = errors.New("gateway: member_connect_required: no member credential")

// upstreamTools returns the connection's tools, cached per credential
// version — and, for per_member connections, per member and member-credential
// version (R4), so one member's list is never served to another.
func (g *Gateway) upstreamTools(ctx context.Context, c caller, conn connection) ([]*mcp.Tool, error) {
	key := toolsKey{connection: conn.id, version: conn.credVersion}
	if conn.credentialMode == "per_member" && c.principalID != 0 {
		key.principalID = c.principalID
		var mv int64
		err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT version FROM member_credentials
				WHERE workspace_id = $1 AND connection_id = $2 AND principal_id = $3`,
				c.workspaceID, conn.id, c.principalID).Scan(&mv)
		})
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errNoMemberCredential
		}
		if err != nil {
			return nil, err
		}
		key.memberVersion = mv
	}
	g.mu.Lock()
	e, ok := g.tools[key]
	g.mu.Unlock()
	if ok && g.Now().Sub(e.at) < toolsTTL {
		return e.tools, nil
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	sess, err := g.dial(ctx, c, conn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sess.Close() }()
	var tools []*mcp.Tool
	params := &mcp.ListToolsParams{}
	for page := 0; page < 10; page++ {
		res, err := sess.ListTools(ctx, params)
		if err != nil {
			return nil, err
		}
		tools = append(tools, res.Tools...)
		if res.NextCursor == "" || len(tools) >= maxTools {
			break
		}
		params = &mcp.ListToolsParams{Cursor: res.NextCursor}
	}
	if g.Strict {
		// Strict dispatch records what this listing saw, for approval.
		if err := g.observeSchema(ctx, c, conn, tools); err != nil {
			return nil, err
		}
	}
	g.mu.Lock()
	if len(g.tools) >= maxToolCacheEntries {
		// Evict expired entries first; if the cache is still oversized (many
		// live members × connections × versions), clear it outright.
		cutoff := g.Now().Add(-toolsTTL)
		for k, v := range g.tools {
			if v.at.Before(cutoff) {
				delete(g.tools, k)
			}
		}
		if len(g.tools) >= maxToolCacheEntries {
			clear(g.tools)
		}
	}
	g.tools[key] = toolsEntry{tools: tools, at: g.Now()}
	g.mu.Unlock()
	return tools, nil
}

// handlerFor brokers one tool: decide, record, dispatch, record.
func (g *Gateway) handlerFor(c caller, conn connection, tool string) mcp.ToolHandler {
	if g.Strict {
		return g.strictHandler(c, conn, tool)
	}
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.Params.Arguments
		start := g.Now()
		var d policy.Decision
		var invID, limit int64
		err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
			var err error
			if d, err = console.DecideCall(ctx, tx, c.workspaceID, c.principalID, c.gatewayID, conn.id, tool, start); err != nil {
				return err
			}
			reason, state := d.Reason, "admitted"
			if d.Allowed && d.RequireApproval {
				reason = "approval_required" // not supported yet: never dispatch
			}
			if d.Allowed && !d.RequireApproval {
				if limit, err = console.DailyLimitReached(ctx, tx, c.workspaceID, c.principalID, start, true); err != nil {
					return err
				}
				if limit > 0 {
					d = policy.Decision{Reason: console.ReasonDailyLimit}
					reason = d.Reason
				}
			}
			if !d.Allowed || d.RequireApproval {
				state = "denied"
			}
			// ADR-0015: a per_member connection never falls back to the shared
			// credential. A member without their own credential is refused here,
			// before any upstream effect. R2: provider OAuth connections have no
			// per-member sign-in yet, so per_member OAuth calls are refused
			// outright — the shared OAuth token is never sent on their behalf.
			if state == "admitted" && conn.credentialMode == "per_member" {
				if conn.kind == upstream.Kind {
					reason = "member_connect_required"
					state = "denied"
					d = policy.Decision{Reason: reason}
				} else {
					var has bool
					// Scoped read, no SECURITY DEFINER helper (R5 prep).
					if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM member_credentials
						WHERE workspace_id = $1 AND connection_id = $2 AND principal_id = $3)`,
						c.workspaceID, conn.id, c.principalID).Scan(&has); err != nil {
						return err
					}
					if !has {
						reason = "member_connect_required"
						state = "denied"
						d = policy.Decision{Reason: reason}
					}
				}
			}
			// Durable audit + outbox in the same transaction as the admission
			// record (ADR-0011): if this write fails, the call is not sent.
			var accountID int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(account_id, 0) FROM principals WHERE workspace_id = $1 AND id = $2`,
				c.workspaceID, c.principalID).Scan(&accountID); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `INSERT INTO invocations (workspace_id, gateway_id, connection_id, principal_id, token_id, tool_name,
					decision, grant_id, state, request_bytes, finished_at)
				VALUES ($1, $2, $3, $4, NULLIF($5, 0), $6, $7, NULLIF($8, 0), $9, $10, CASE WHEN $9 = 'denied' THEN now() END) RETURNING id`,
				c.workspaceID, c.gatewayID, conn.id, c.principalID, c.tokenID, tool, reason, d.GrantID, state, len(args)).Scan(&invID); err != nil {
				return err
			}
			evID, err := audit.Append(ctx, tx, audit.Event{
				ActorKind: "principal", ActorID: c.principalID, AccountID: accountID,
				WorkspaceID: c.workspaceID, GatewayID: c.gatewayID,
				Action: "gateway.call.admit", Decision: reason, Stage: state,
				Payload: map[string]any{"invocation_id": invID, "connection_id": conn.id, "tool": tool},
			})
			if err != nil {
				return err
			}
			if state == "admitted" {
				if err := audit.Outbox(ctx, tx, evID, "gateway.call.admitted",
					map[string]any{"invocation_id": invID, "workspace_id": c.workspaceID, "gateway_id": c.gatewayID,
						"connection_id": conn.id, "tool": tool, "principal_id": c.principalID},
					"inv:"+strconv.FormatInt(invID, 10)); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			g.logErr("admit call", err)
			return errorResult("mcpkg couldn't record this call, so it was not sent."), nil
		}
		if limit > 0 {
			return errorResult(fmt.Sprintf("Daily limit of %d calls reached; it resets at 00:00 UTC. Ask a workspace owner or admin to raise it.", limit)), nil
		}
		if d.Reason == "member_connect_required" {
			if conn.kind == upstream.Kind {
				return errorResult("Per-member OAuth sign-in isn't available yet. An admin can switch this connection back to shared."), nil
			}
			return errorResult("This connection uses per-member accounts. Connect your own account first (member_connect_required); the shared account is never used on your behalf."), nil
		}
		// R6: the credential decision was made inside the access-check
		// transaction. An admitted per_member call dials with the member's
		// own credential — decided here, never re-derived in the dial, and
		// never falling back to the shared credential.
		if conn.credentialMode == "per_member" {
			c.memberCredential = true
		}
		if !d.Allowed {
			return errorResult("Access denied (" + d.Reason + "). Ask a workspace owner or admin for access."), nil
		}
		if d.RequireApproval {
			return errorResult("This tool needs approval, which mcpkg doesn't support yet, so the call was not sent."), nil
		}

		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		sess, err := g.dial(cctx, c, conn)
		if errors.Is(err, errSignIn) {
			g.finish(c, invID, "failed", "signin", len(args), 0, start)
			return errorResult("mcpkg's sign-in to " + conn.name + " has ended, so the call was not sent. Whoever manages this server needs to sign in again under Servers in the mcpkg console."), nil
		}
		if err != nil {
			g.finish(c, invID, "failed", "connect", len(args), 0, start)
			return errorResult("mcpkg couldn't reach the upstream server, so the call was not sent."), nil
		}
		defer func() { _ = sess.Close() }()
		if err := g.mark(cctx, c, invID, "dispatched"); err != nil {
			g.logErr("record dispatch", err)
			g.finish(c, invID, "failed", "dispatch_record", len(args), 0, start)
			return errorResult("The dispatch record could not be committed. The tool call was not sent."), nil
		}
		res, err := sess.CallTool(cctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			// It may or may not have run upstream: never retry automatically (M01).
			g.finish(c, invID, "unknown", "transport", len(args), 0, start)
			return errorResult("The upstream server didn't answer, so this call may or may not have run. It was not retried."), nil
		}
		out, _ := json.Marshal(res)
		class := ""
		if res.IsError {
			class = "tool_error"
		}
		g.finish(c, invID, "succeeded", class, len(args), len(out), start)
		return res, nil
	}
}

// errSignIn means an OAuth connection's sign-in has ended (ADR-0008).
var errSignIn = errors.New("gateway: the upstream sign-in has ended")

// dial opens a session with the upstream server, adding the credential only
// to requests for the connection's own host. When the server refuses an
// OAuth access token before it was due to end, dial refreshes it and tries
// once more.
func (g *Gateway) dial(ctx context.Context, c caller, conn connection) (*mcp.ClientSession, error) {
	sess, refused, err := g.dialOnce(ctx, c, conn, false)
	if err != nil && refused && conn.kind == upstream.Kind {
		sess, _, err = g.dialOnce(ctx, c, conn, true)
	}
	return sess, err
}

func (g *Gateway) dialOnce(ctx context.Context, c caller, conn connection, refresh bool) (*mcp.ClientSession, bool, error) {
	var endpoint, credentialMode, custodyMode, status string
	err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT endpoint_url,credential_mode,custody_mode,status FROM connections
			WHERE workspace_id=$1 AND id=$2`, c.workspaceID, conn.id).Scan(&endpoint, &credentialMode, &custodyMode, &status)
	})
	if err != nil {
		return nil, false, err
	}
	if status != "ready" || endpoint != conn.endpoint || credentialMode != conn.credentialMode {
		return nil, false, errors.New("gateway: connection changed; request fresh tools")
	}
	if custodyMode != "managed" {
		return nil, false, errors.New("gateway: owner unlock is not enabled")
	}

	u, err := url.Parse(conn.endpoint)
	if err != nil {
		return nil, false, err
	}
	refused := new(atomic.Bool)
	var hc *http.Client
	if conn.kind == upstream.Kind {
		// R2: per_member OAuth sign-in doesn't exist yet. Fail closed: the
		// shared OAuth token is never used for a per_member call.
		if conn.credentialMode == "per_member" {
			return nil, false, errors.New("gateway: per-member OAuth sign-in is not built yet (member_connect_required)")
		}
		// OAuth provider tokens still live on the upstream path (tracked
		// follow-up in the PR); everything else goes through the broker.
		header, value, err := g.credential(ctx, c, conn, refresh)
		if err != nil {
			return nil, false, err
		}
		hc = &http.Client{
			Transport:     credentialTransport{base: g.HTTP.Transport, host: u.Host, header: header, value: value, refused: refused},
			Timeout:       g.HTTP.Timeout,
			CheckRedirect: g.HTTP.CheckRedirect,
		}
	} else {
		// ADR-0010: the broker decrypts and applies the credential; the
		// plaintext never reaches the gateway. ADR-0015/R1: the member row
		// is read inside the workspace-scoped transaction and handed to the
		// broker as a snapshot; the broker never reads member_credentials
		// itself.
		bc := conn.toBroker()
		needMember := c.memberCredential || (c.listing && conn.credentialMode == "per_member")
		if needMember {
			err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
				return tx.QueryRowContext(ctx, `SELECT kind, header_name, nonce, ciphertext, COALESCE(envelope_version, 'v1'),
						wrapped_dek, COALESCE(wrap_key_ref, ''), COALESCE(wrap_version, 0), COALESCE(key_version, 0),
						COALESCE(credential_revision, 1), version
					FROM member_credentials WHERE workspace_id = $1 AND connection_id = $2 AND principal_id = $3`,
					c.workspaceID, conn.id, c.principalID).
					Scan(&bc.Kind, &bc.HeaderName, &bc.Nonce, &bc.Ciphertext, &bc.EnvelopeVersion, &bc.WrappedDEK,
						&bc.WrapKeyRef, &bc.WrapVersion, &bc.KeyVersion, &bc.Revision, &bc.CredVersion)
			})
			switch {
			case err == nil:
				bc.UseMember = true
				bc.MemberLoaded = true
				bc.PrincipalID = c.principalID
			case errors.Is(err, sql.ErrNoRows):
				if c.memberCredential {
					// R6: the decision was made at access time; the row going
					// away now fails the call, never a shared fallback.
					return nil, false, errors.New("gateway: member_connect_required: your credential is gone")
				}
				// Discovery without a member credential: the shared credential
				// lists tool metadata only (R7 reworks this).
			default:
				return nil, false, err
			}
		}
		rt, err := g.Broker.Transport(ctx, c.workspaceID, bc, g.HTTP.Transport, u.Host, refused)
		if err != nil {
			return nil, false, err
		}
		hc = &http.Client{Transport: rt, Timeout: g.HTTP.Timeout, CheckRedirect: g.HTTP.CheckRedirect}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "mcpkg-gateway", Version: g.Version}, nil)
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: conn.endpoint, HTTPClient: hc, MaxRetries: 1}, nil)
	return sess, refused.Load(), err
}

// credential returns the header to send upstream. An OAuth access token is
// refreshed first when it ends within a minute, or when refresh is set.
func (g *Gateway) credential(ctx context.Context, c caller, conn connection, refresh bool) (header, value string, err error) {
	if conn.kind == "none" {
		return "", "", nil
	}
	if g.Custody == nil {
		return "", "", custody.ErrNoKey
	}
	if conn.kind == upstream.Kind {
		token, err := g.oauthToken(ctx, c, conn, refresh)
		if err != nil {
			return "", "", err
		}
		return "Authorization", "Bearer " + token, nil
	}
	plain, err := g.Custody.Open(conn.sealed(),
		custody.Binding{WorkspaceID: c.workspaceID, ConnectionID: conn.id, Version: conn.credVersion, Kind: conn.kind, HeaderName: conn.headerName})
	if err != nil {
		return "", "", err
	}
	if conn.kind == "bearer" {
		return "Authorization", "Bearer " + string(plain), nil
	}
	return conn.headerName, string(plain), nil
}

// oauthToken returns an access token for an OAuth connection. A refresh
// holds a lock on the credential row, so a refresh token that rotates is used
// once; a request that waited for the lock uses what the other one got. When
// only a new sign-in can help, the connection becomes reconnect_required.
func (g *Gateway) oauthToken(ctx context.Context, c caller, conn connection, force bool) (string, error) {
	var cred upstream.Credential
	if err := upstream.Open(g.Custody, conn.sealed(), upstream.CredentialBinding(c.workspaceID, conn.id, conn.credVersion), &cred); err != nil {
		return "", err
	}
	now := g.Now()
	if !force && (!cred.Tokens.Expiring(now) || cred.Tokens.RefreshToken == "") {
		return cred.Tokens.AccessToken, nil
	}
	token, ended := "", false
	err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
		var parent int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM connections WHERE workspace_id=$1 AND id=$2 FOR UPDATE`, c.workspaceID, conn.id).Scan(&parent); err != nil {
			return err
		}
		cur := conn
		if err := tx.QueryRowContext(ctx, `SELECT version, kind, key_id, nonce, ciphertext FROM connection_credentials
			WHERE workspace_id = $1 AND connection_id = $2 FOR UPDATE`, c.workspaceID, conn.id).
			Scan(&cur.credVersion, &cur.kind, &cur.keyID, &cur.nonce, &cur.ciphertext); err != nil {
			return err
		}
		if cur.kind != upstream.Kind {
			return errors.New("gateway: the credential was replaced during the call")
		}
		if cur.credVersion != conn.credVersion {
			// Refreshed, or signed in again, while this request waited.
			var fresh upstream.Credential
			if err := upstream.Open(g.Custody, cur.sealed(), upstream.CredentialBinding(c.workspaceID, conn.id, cur.credVersion), &fresh); err != nil {
				return err
			}
			token = fresh.Tokens.AccessToken
			return nil
		}
		if cred.Tokens.RefreshToken != "" {
			rctx, cancel := context.WithTimeout(ctx, refreshTimeout)
			defer cancel()
			t, err := cred.Client.Refresh(rctx, g.HTTP, cred.Tokens.RefreshToken, now)
			if err == nil {
				cred.Tokens = t
				var version int64
				if err := tx.QueryRowContext(ctx, `SELECT nextval('credential_version_seq')`).Scan(&version); err != nil {
					return err
				}
				sealed, err := upstream.Seal(g.Custody, cred, upstream.CredentialBinding(c.workspaceID, conn.id, version))
				if err != nil {
					return err
				}
				token = t.AccessToken
				_, err = tx.ExecContext(ctx, `UPDATE connection_credentials SET key_id = $1, nonce = $2, ciphertext = $3, version = $4, updated_at = now()
					WHERE workspace_id = $5 AND connection_id = $6`, sealed.KeyID, sealed.Nonce, sealed.Ciphertext, version, c.workspaceID, conn.id)
				return err
			}
			if !errors.Is(err, upstream.ErrInvalidGrant) {
				return fmt.Errorf("refresh: %w", err)
			}
		}
		ended = true
		_, err := tx.ExecContext(ctx, `UPDATE connections SET status = 'reconnect_required' WHERE workspace_id = $1 AND id = $2 AND status = 'ready'`,
			c.workspaceID, conn.id)
		return err
	})
	switch {
	case err != nil:
		return "", err
	case ended:
		g.logWarn("upstream sign-in ended", "connection", conn.id)
		return "", errSignIn
	}
	return token, nil
}

type credentialTransport struct {
	base          http.RoundTripper
	host          string
	header, value string
	refused       *atomic.Bool // set when the host answers 401
}

func (t credentialTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	ours := strings.EqualFold(r.URL.Host, t.host)
	if t.header != "" && ours {
		r = r.Clone(r.Context())
		r.Header.Set(t.header, t.value)
	}
	resp, err := t.base.RoundTrip(r)
	if err == nil && ours && resp.StatusCode == http.StatusUnauthorized && t.refused != nil {
		t.refused.Store(true)
	}
	return resp, err
}

// mark and finish update the ledger with a fresh context, so the outcome is
// recorded even when the client has gone away.
func (g *Gateway) mark(ctx context.Context, c caller, invID int64, state string) error {
	if state != "dispatched" {
		return errors.New("gateway: invalid dispatch transition")
	}
	return console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE invocations SET state = 'dispatched'
			WHERE workspace_id = $1 AND id = $2 AND state = 'admitted'`, c.workspaceID, invID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("gateway: invocation is not admitted")
		}
		id, err := audit.Append(ctx, tx, audit.Event{
			ActorKind: "principal", ActorID: c.principalID,
			WorkspaceID: c.workspaceID, GatewayID: c.gatewayID,
			Action: "gateway.call.dispatch", Stage: "dispatched",
			Payload: map[string]any{"invocation_id": invID},
		})
		if err != nil {
			return err
		}
		return audit.Outbox(ctx, tx, id, "gateway.call.dispatched",
			map[string]any{"invocation_id": invID}, "dispatch:"+strconv.FormatInt(invID, 10))
	})
}

func (g *Gateway) finish(c caller, invID int64, state, class string, reqBytes, respBytes int, start time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	est := (reqBytes + respBytes) / 4
	err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE invocations SET state = $1, error_class = $2, request_bytes = $3, response_bytes = $4,
			est_tokens = $5, duration_ms = $6, finished_at = now() WHERE workspace_id = $7 AND id = $8
			AND state IN ('admitted','dispatched')`, state, class, reqBytes, respBytes, est, int(g.Now().Sub(start)/time.Millisecond), c.workspaceID, invID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("gateway: terminal transition rejected")
		}
		id, err := audit.Append(ctx, tx, audit.Event{ActorKind: "principal", ActorID: c.principalID,
			WorkspaceID: c.workspaceID, GatewayID: c.gatewayID, Action: "gateway.call.finish", Stage: state, Outcome: state, ErrorClass: class,
			Payload: map[string]any{"invocation_id": invID, "request_bytes": reqBytes, "response_bytes": respBytes}})
		if err != nil {
			return err
		}
		return audit.Outbox(ctx, tx, id, "gateway.call.finished", map[string]any{}, "finish:"+strconv.FormatInt(invID, 10))
	})
	if err != nil {
		g.logErr("finish call", err)
	}
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_-]`)

var publicIDPattern = regexp.MustCompile(`^gw_[0-9a-f]{16}$`)

// exposedName keeps tool names stable across connection renames (G06):
// c<connection id>__<tool>.
func exposedName(connectionID int64, tool string) string {
	name := "c" + strconv.FormatInt(connectionID, 10) + "__" + unsafeName.ReplaceAllString(tool, "_")
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

func describe(connName, desc string) string {
	if len(desc) > 1024 {
		desc = desc[:1024]
	}
	return fmt.Sprintf("[%s] %s", connName, desc)
}

// objectSchema passes the upstream input schema through when it is a JSON
// object schema, and otherwise accepts any object.
func objectSchema(s any) any {
	b, err := json.Marshal(s)
	if err == nil {
		var m map[string]any
		if json.Unmarshal(b, &m) == nil && m["type"] == "object" {
			return json.RawMessage(b)
		}
	}
	return json.RawMessage(`{"type":"object"}`)
}

func errorResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}

func (g *Gateway) logErr(what string, err error) {
	if g.Log != nil {
		g.Log.Error("gateway: "+what, "err", err)
	}
}

func (g *Gateway) logWarn(msg string, args ...any) {
	if g.Log != nil {
		g.Log.Warn("gateway: "+msg, args...)
	}
}
