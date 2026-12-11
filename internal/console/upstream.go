package console

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mcpkg/mcpkg/internal/authn"
	"github.com/mcpkg/mcpkg/internal/custody"
	"github.com/mcpkg/mcpkg/internal/upstream"
)

// Signing in to remote MCP servers that use OAuth (ADR-0008). An owner or
// admin starts the sign-in from the Servers page; the authorization server
// sends the browser back to UpstreamCallbackPath; the tokens are sealed as
// the connection's credential, and the gateway refreshes them.

const (
	// UpstreamCallbackPath is the redirect URI mcpkg registers.
	UpstreamCallbackPath = "/oauth/upstream/callback"
	// UpstreamClientPath serves mcpkg's client ID metadata document.
	UpstreamClientPath = "/oauth/upstream/client.json"

	flowTTL         = 10 * time.Minute
	maxOpenFlows    = 20 // per account
	upstreamTimeout = 20 * time.Second
)

func (a *API) upstreamRoutes() {
	base := "/api/v1/workspaces/{ws}/connections/{connection}/oauth"
	a.mux.HandleFunc("GET "+base, a.member(a.probeOAuth))
	a.mux.HandleFunc("POST "+base+"/start", a.member(a.startOAuth))
}

// UpstreamRoutes adds the pages outside /api/v1/: the redirect back from an
// authorization server, and the client ID metadata document.
func (a *API) UpstreamRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+UpstreamCallbackPath, a.upstreamCallback)
	mux.HandleFunc("GET "+UpstreamClientPath, a.upstreamClientDocument)
}

func (a *API) redirectURI() string { return a.SiteURL + UpstreamCallbackPath }

// clientDocumentURL is mcpkg's client ID at servers that fetch client
// metadata documents. They can only fetch it from a public https site.
func (a *API) clientDocumentURL() string {
	if !strings.HasPrefix(a.SiteURL, "https://") {
		return ""
	}
	return a.SiteURL + UpstreamClientPath
}

// refusePerMemberOAuth refuses provider-OAuth sign-in for per_member
// connections (R2 follow-up): per-member OAuth doesn't exist yet, and a
// provider account stored as the shared one would get the connection stuck.
func (a *API) refusePerMemberOAuth(ctx context.Context, m Member, cid int64) error {
	var mode string
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT credential_mode FROM connections WHERE workspace_id = $1 AND id = $2`,
			m.WorkspaceID, cid).Scan(&mode)
	})
	if err != nil {
		return err
	}
	if mode == "per_member" {
		return apiError{http.StatusConflict, "per-member OAuth sign-in isn't built yet: this connection stays shared"}
	}
	return nil
}

// oauthTarget checks that the caller may manage the connection and returns
// its endpoint.
func (a *API) oauthTarget(ctx context.Context, m Member, cid int64) (string, error) {
	var endpoint string
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		if err := a.mayManageConnection(ctx, tx, m, cid); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT endpoint_url FROM connections WHERE workspace_id = $1 AND id = $2`, m.WorkspaceID, cid).Scan(&endpoint)
	})
	return endpoint, err
}

// probeOAuth tells the credential dialog whether the server signs in with
// OAuth, so it can offer that first.
func (a *API) probeOAuth(w http.ResponseWriter, r *http.Request, _ authn.Account, m Member) {
	if a.HTTP == nil || a.Custody == nil {
		writeJSON(w, http.StatusOK, map[string]any{"oauth": false, "reason": "OAuth sign-in is not configured on this server"})
		return
	}
	cid, ok := pathID(r, "connection")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such connection")
		return
	}
	endpoint, err := a.oauthTarget(r.Context(), m, cid)
	if err != nil {
		a.respondErr(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), upstreamTimeout)
	defer cancel()
	d, err := upstream.Discover(ctx, a.HTTP, endpoint)
	switch {
	case errors.Is(err, upstream.ErrNoOAuth):
		writeJSON(w, http.StatusOK, map[string]any{"oauth": false, "no_credential": true, "reason": "This server answers without a credential."})
		return
	case err != nil:
		writeJSON(w, http.StatusOK, map[string]any{"oauth": false, "reason": err.Error()})
		return
	}
	_, hasClient := a.storedClient(r.Context(), m, cid, d)
	writeJSON(w, http.StatusOK, map[string]any{"oauth": true, "issuer": d.Server.Issuer, "scope": d.Scope,
		"registration": d.Registration(a.clientDocumentURL() != ""), "has_client": hasClient, "redirect_uri": a.redirectURI()})
}

// startOAuth registers a client if it must, records the sign-in and returns
// the authorization server's URL for the browser.
func (a *API) startOAuth(w http.ResponseWriter, r *http.Request, acct authn.Account, m Member) {
	if a.HTTP == nil || a.Custody == nil {
		writeErr(w, http.StatusServiceUnavailable, "OAuth sign-in is not configured on this server")
		return
	}
	cid, ok := pathID(r, "connection")
	if !ok {
		writeErr(w, http.StatusNotFound, "no such connection")
		return
	}
	var in struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.ClientID, in.ClientSecret = strings.TrimSpace(in.ClientID), strings.TrimSpace(in.ClientSecret)
	ctx := r.Context()
	endpoint, err := a.oauthTarget(ctx, m, cid)
	if err != nil {
		a.respondErr(w, err)
		return
	}
	// R2 follow-up: a per_member connection has no provider-OAuth sign-in
	// yet; refuse at flow start so nobody gets stuck mid-flow. The manage
	// permission is checked first (above), so a member who can't manage the
	// connection gets 403, not this 409.
	if err := a.refusePerMemberOAuth(ctx, m, cid); err != nil {
		a.respondErr(w, err)
		return
	}
	var open int
	if err := a.DB.QueryRowContext(ctx, `SELECT count(*) FROM upstream_oauth_flows WHERE account_id = $1 AND expires_at > $2`, acct.ID, a.Now()).Scan(&open); err != nil {
		a.fail(w, err)
		return
	}
	if open >= maxOpenFlows {
		writeErr(w, http.StatusTooManyRequests, "too many sign-ins in progress: finish one, or wait 10 minutes")
		return
	}

	uctx, cancel := context.WithTimeout(ctx, upstreamTimeout)
	defer cancel()
	d, err := upstream.Discover(uctx, a.HTTP, endpoint)
	if errors.Is(err, upstream.ErrNoOAuth) {
		writeErr(w, http.StatusConflict, "this server answers without a credential: choose “No credential needed”")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "couldn't start the sign-in: "+err.Error())
		return
	}
	var client upstream.Client
	if in.ClientID != "" {
		if client, err = upstream.ManualClient(d, in.ClientID, in.ClientSecret); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		client, err = upstream.Register(uctx, a.HTTP, d, a.clientDocumentURL(), a.redirectURI())
		if errors.Is(err, upstream.ErrManualClient) {
			var kept bool
			if client, kept = a.storedClient(ctx, m, cid, d); !kept {
				writeJSON(w, http.StatusOK, map[string]any{"needs_client": true, "issuer": d.Server.Issuer, "redirect_uri": a.redirectURI()})
				return
			}
			err = nil
		}
		if err != nil {
			writeErr(w, http.StatusBadGateway, "couldn't start the sign-in: "+err.Error())
			return
		}
	}

	state, verifier := upstream.NewSecret(), upstream.NewSecret()
	authorize, err := client.AuthorizeURL(a.redirectURI(), state, verifier)
	if err != nil {
		a.fail(w, err)
		return
	}
	sealed, err := upstream.Seal(a.Custody, upstream.Flow{Client: client, Verifier: verifier, RedirectURI: a.redirectURI()}, upstream.FlowBinding(m.WorkspaceID, cid))
	if err != nil {
		a.fail(w, err)
		return
	}
	// The app's own role: the callback reads flows before any workspace is
	// known, so the tenant role has no access to them (migration 012).
	now := a.Now()
	if _, err := a.DB.ExecContext(ctx, `DELETE FROM upstream_oauth_flows WHERE expires_at < $1`, now); err != nil {
		a.fail(w, err)
		return
	}
	if _, err := a.DB.ExecContext(ctx, `INSERT INTO upstream_oauth_flows
			(state_hash, account_id, workspace_id, connection_id, principal_id, key_id, nonce, ciphertext, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		hashToken(state), acct.ID, m.WorkspaceID, cid, m.PrincipalID, sealed.KeyID, sealed.Nonce, sealed.Ciphertext, now.Add(flowTTL)); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"authorize_url": authorize})
}

// storedClient returns the client the owner pasted for this server before,
// which is sealed with its credential, when it is for the same authorization
// server.
func (a *API) storedClient(ctx context.Context, m Member, cid int64, d upstream.Discovery) (upstream.Client, bool) {
	var version int64
	var kind, keyID string
	var nonce, ciphertext []byte
	err := InWorkspace(ctx, a.DB, m.WorkspaceID, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT version, kind, key_id, nonce, ciphertext FROM connection_credentials
			WHERE workspace_id = $1 AND connection_id = $2`, m.WorkspaceID, cid).Scan(&version, &kind, &keyID, &nonce, &ciphertext)
	})
	if err != nil || kind != upstream.Kind {
		return upstream.Client{}, false
	}
	var cred upstream.Credential
	if upstream.Open(a.Custody, custody.Sealed{KeyID: keyID, Nonce: nonce, Ciphertext: ciphertext}, upstream.CredentialBinding(m.WorkspaceID, cid, version), &cred) != nil ||
		cred.Client.Source != "manual" || cred.Client.Issuer != d.Server.Issuer {
		return upstream.Client{}, false
	}
	c, err := upstream.ManualClient(d, cred.Client.ID, cred.Client.Secret)
	return c, err == nil
}

// upstreamCallback finishes a sign-in when the authorization server sends
// the browser back, then returns it to the console's Servers page.
func (a *API) upstreamCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer") // the URL holds the code
	q := r.URL.Query()
	acct, ok := a.Auth.Current(r)
	if !ok {
		a.back(w, r, "", "signed_out")
		return
	}
	state := q.Get("state")
	if state == "" {
		a.back(w, r, "", "expired")
		return
	}
	// A flow works once, and only for the account that started it.
	var f struct {
		workspaceID, connectionID, principalID int64
		keyID                                  string
		nonce, ciphertext                      []byte
		expiresAt                              time.Time
		wsPublicID                             string
	}
	ctx := r.Context()
	err := a.DB.QueryRowContext(ctx, `DELETE FROM upstream_oauth_flows
		WHERE state_hash = $1 AND account_id = $2
		RETURNING workspace_id, connection_id, principal_id, key_id, nonce, ciphertext, expires_at`, hashToken(state), acct.ID).
		Scan(&f.workspaceID, &f.connectionID, &f.principalID, &f.keyID, &f.nonce, &f.ciphertext, &f.expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		problem := "expired"
		var other bool
		_ = a.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM upstream_oauth_flows WHERE state_hash = $1)`, hashToken(state)).Scan(&other)
		if other {
			problem = "account" // started by another account, which can still finish it
		}
		a.back(w, r, "", problem)
		return
	}
	if err != nil {
		a.upstreamFailed(w, r, "", err)
		return
	}
	err = InWorkspace(ctx, a.DB, f.workspaceID, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT w.public_id FROM workspaces w
			JOIN principals p ON p.workspace_id = w.id
			WHERE w.id = $1 AND p.id = $2 AND p.account_id = $3
			AND p.status = 'active' AND p.kind = 'member'`,
			f.workspaceID, f.principalID, acct.ID).Scan(&f.wsPublicID)
	})
	if err != nil {
		a.back(w, r, "", "forbidden")
		return
	}
	ws := f.wsPublicID
	switch {
	case a.Now().After(f.expiresAt):
		a.back(w, r, ws, "expired")
		return
	case q.Get("error") == "access_denied":
		a.back(w, r, ws, "denied")
		return
	case q.Get("error") != "" || q.Get("code") == "":
		a.back(w, r, ws, "failed")
		return
	}
	var flow upstream.Flow
	if err := upstream.Open(a.Custody, custody.Sealed{KeyID: f.keyID, Nonce: f.nonce, Ciphertext: f.ciphertext},
		upstream.FlowBinding(f.workspaceID, f.connectionID), &flow); err != nil {
		a.upstreamFailed(w, r, ws, err)
		return
	}
	if err := flow.Client.CheckIssuer(q.Get("iss")); err != nil {
		a.back(w, r, ws, "issuer")
		return
	}
	uctx, cancel := context.WithTimeout(ctx, upstreamTimeout)
	defer cancel()
	tokens, err := flow.Client.Exchange(uctx, a.HTTP, q.Get("code"), flow.Verifier, flow.RedirectURI, a.Now())
	if err != nil {
		a.upstreamFailed(w, r, ws, err)
		return
	}

	// Store the tokens if this person may still manage the server.
	err = InWorkspace(ctx, a.DB, f.workspaceID, func(tx *sql.Tx) error {
		m := Member{WorkspaceID: f.workspaceID, PrincipalID: f.principalID}
		err := tx.QueryRowContext(ctx, `SELECT role FROM principals
			WHERE workspace_id = $1 AND id = $2 AND account_id = $3 AND kind = 'member' AND status = 'active'`,
			f.workspaceID, f.principalID, acct.ID).Scan(&m.Role)
		if errors.Is(err, sql.ErrNoRows) {
			return apiError{http.StatusForbidden, "no longer a member"}
		}
		if err != nil {
			return err
		}
		if err := a.mayManageConnection(ctx, tx, m, f.connectionID); err != nil {
			return err
		}
		// R2 follow-up: the connection may have switched to per_member while
		// the flow was in flight; refuse to store the provider OAuth
		// credential then, or the connection gets stuck on a shared account.
		var mode string
		if err := tx.QueryRowContext(ctx, `SELECT credential_mode FROM connections
			WHERE workspace_id = $1 AND id = $2`, f.workspaceID, f.connectionID).Scan(&mode); err != nil {
			return err
		}
		if mode == "per_member" {
			return apiError{http.StatusConflict, "per-member OAuth sign-in isn't built yet: this connection stays shared"}
		}
		var parent int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM connections
			WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, f.workspaceID, f.connectionID).Scan(&parent); err != nil {
			return err
		}
		var envelope string
		err = tx.QueryRowContext(ctx, `SELECT envelope_version FROM connection_credentials
			WHERE workspace_id = $1 AND connection_id = $2`, f.workspaceID, f.connectionID).Scan(&envelope)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if envelope != "" && envelope != "v1" {
			return apiError{http.StatusConflict, "OAuth replacement requires the v2 broker OAuth implementation"}
		}
		var version int64
		err = tx.QueryRowContext(ctx, `SELECT version FROM connection_credentials WHERE workspace_id = $1 AND connection_id = $2 FOR UPDATE`,
			f.workspaceID, f.connectionID).Scan(&version)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT nextval('credential_version_seq')`).Scan(&version); err != nil {
			return err
		}
		sealed, err := upstream.Seal(a.Custody, upstream.Credential{Client: flow.Client, Tokens: tokens},
			upstream.CredentialBinding(f.workspaceID, f.connectionID, version))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO connection_credentials
				(connection_id, workspace_id, kind, header_name, key_id, nonce, ciphertext, version, updated_by)
			VALUES ($1, $2, $3, 'Authorization', $4, $5, $6, $7, $8)
			ON CONFLICT (connection_id) DO UPDATE SET kind = EXCLUDED.kind, header_name = EXCLUDED.header_name,
				key_id = EXCLUDED.key_id, nonce = EXCLUDED.nonce, ciphertext = EXCLUDED.ciphertext,
				version = EXCLUDED.version, updated_by = EXCLUDED.updated_by, updated_at = now()`,
			f.connectionID, f.workspaceID, upstream.Kind, sealed.KeyID, sealed.Nonce, sealed.Ciphertext, version, f.principalID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE connections SET status = 'ready' WHERE workspace_id = $1 AND id = $2`, f.workspaceID, f.connectionID)
		return err
	})
	var ae apiError
	switch {
	case errors.As(err, &ae) && ae.code == http.StatusConflict:
		// Nit: the per_member switch mid-flow gets its own reason instead of
		// the generic forbidden page.
		a.back(w, r, ws, "per_member")
	case errors.As(err, &ae):
		a.back(w, r, ws, "forbidden")
	case err != nil:
		a.upstreamFailed(w, r, ws, err)
	default:
		a.back(w, r, ws, "")
	}
}

// back returns the browser to the console's Servers page, saying how the
// sign-in went; "" means it worked.
func (a *API) back(w http.ResponseWriter, r *http.Request, ws, problem string) {
	target := "/console?oauth=connected"
	if problem != "" {
		target = "/console?oauth_error=" + url.QueryEscape(problem)
	}
	if ws != "" {
		target += "#" + url.PathEscape(ws) + "/connections"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *API) upstreamFailed(w http.ResponseWriter, r *http.Request, ws string, err error) {
	if a.Log != nil {
		a.Log.Warn("upstream sign-in failed", "err", err)
	}
	a.back(w, r, ws, "failed")
}

// upstreamClientDocument is mcpkg's OAuth client ID metadata document: its
// URL is mcpkg's client ID at servers that support them.
func (a *API) upstreamClientDocument(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=3600")
	writeJSON(w, http.StatusOK, map[string]any{
		"client_id":                  a.SiteURL + UpstreamClientPath,
		"client_name":                "mcpkg",
		"client_uri":                 a.SiteURL,
		"redirect_uris":              []string{a.redirectURI()},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}
