// Package policy decides whether one principal may call one tool on one
// connection through one gateway (ADR-0002). It is pure: the caller loads the
// workspace's grants and passes them in, so every invocation path (direct
// calls, discovery, Code Mode, the dashboard playground) gets the same answer.
//
// Rules:
//   - Selecting a connection into a gateway grants nobody anything.
//   - Gateway access and connection use are separate grants.
//   - Owners and admins may use every shared gateway and every workspace
//     connection in it without a grant (ADR-0007); they manage the grants
//     anyway. An explicit deny still applies to them.
//   - An explicit deny that applies wins over every allow.
//   - A personal connection is usable only by its owner, and only through the
//     owner's personal gateway.
//   - One allow grant must cover the call on its own (tool and gateway scope);
//     constraints from different grants are never combined.
//   - Auditors and removed principals can't invoke anything.
package policy

import "time"

// Principal is who a call runs as.
type Principal struct {
	ID     int64
	Role   string // owner, admin, member or auditor
	Active bool
	Groups []int64 // groups the principal belongs to
}

// manager is true for owners and admins, who manage grants and so may use
// shared gateways without one.
func (p Principal) manager() bool { return p.Role == "owner" || p.Role == "admin" }

// Gateway is a named bundle of connections with one stable URL.
type Gateway struct {
	ID          int64
	Personal    bool
	OwnerID     int64          // personal gateways only
	Connections map[int64]bool // the selected connections
}

// Connection is one configured remote MCP server.
type Connection struct {
	ID       int64
	OwnerID  int64
	Personal bool
}

// Grant lets, or with Deny forbids, a principal or a group use a gateway, a
// connection, or one tool on a connection.
type Grant struct {
	ID              int64
	Deny            bool
	PrincipalID     int64 // exactly one of PrincipalID and GroupID is set
	GroupID         int64
	GatewayID       int64 // with ConnectionID 0: gateway access; otherwise limits the grant to this gateway
	ConnectionID    int64
	Tool            string // "" means every tool on the connection
	RequireApproval bool
	ExpiresAt       *time.Time // nil means no expiry
}

// Request is one tool call to decide.
type Request struct {
	Principal  Principal
	Gateway    Gateway
	Connection Connection
	Tool       string
	Now        time.Time
}

// Decision is the outcome. Reason is a stable code for logs, usage records
// and the UI.
type Decision struct {
	Allowed         bool
	RequireApproval bool
	Reason          string
	GrantID         int64 // the grant that decided; 0 when ownership or a structural rule did
}

// Reason codes.
const (
	ReasonAllowed            = "allowed"
	ReasonInactive           = "inactive_principal"
	ReasonAuditor            = "auditor_cannot_invoke"
	ReasonNotInGateway       = "connection_not_in_gateway"
	ReasonPersonalConnection = "personal_connection"
	ReasonDenied             = "explicit_deny"
	ReasonNoGatewayAccess    = "no_gateway_access"
	ReasonNoConnectionGrant  = "no_connection_grant"
)

// DenyReasons lists every reason a denial can carry. The console explains
// each one in words, and a test there keeps it complete.
var DenyReasons = []string{ReasonInactive, ReasonAuditor, ReasonNotInGateway, ReasonPersonalConnection,
	ReasonDenied, ReasonNoGatewayAccess, ReasonNoConnectionGrant}

// Decide applies the rules to one call.
func Decide(r Request, grants []Grant) Decision {
	p := r.Principal
	switch {
	case !p.Active:
		return deny(ReasonInactive, 0)
	case p.Role == "auditor":
		return deny(ReasonAuditor, 0)
	case !r.Gateway.Connections[r.Connection.ID]:
		return deny(ReasonNotInGateway, 0)
	case r.Connection.Personal && (r.Connection.OwnerID != p.ID || !r.Gateway.Personal || r.Gateway.OwnerID != p.ID):
		return deny(ReasonPersonalConnection, 0)
	}

	applies := func(g Grant) bool {
		if g.ExpiresAt != nil && !r.Now.Before(*g.ExpiresAt) {
			return false
		}
		if g.PrincipalID != 0 {
			return g.PrincipalID == p.ID
		}
		for _, id := range p.Groups {
			if id == g.GroupID {
				return true
			}
		}
		return false
	}
	isGatewayGrant := func(g Grant) bool { return g.ConnectionID == 0 && g.GatewayID == r.Gateway.ID }
	coversCall := func(g Grant) bool {
		return g.ConnectionID == r.Connection.ID &&
			(g.GatewayID == 0 || g.GatewayID == r.Gateway.ID) &&
			(g.Tool == "" || g.Tool == r.Tool)
	}

	for _, g := range grants {
		if g.Deny && applies(g) && (isGatewayGrant(g) || coversCall(g)) {
			return deny(ReasonDenied, g.ID)
		}
	}

	if r.Gateway.Personal {
		if r.Gateway.OwnerID != p.ID {
			return deny(ReasonNoGatewayAccess, 0)
		}
	} else if !p.manager() && !hasGrant(grants, func(g Grant) bool { return !g.Deny && applies(g) && isGatewayGrant(g) }) {
		return deny(ReasonNoGatewayAccess, 0)
	}

	if r.Connection.OwnerID == p.ID || (p.manager() && !r.Gateway.Personal) {
		return Decision{Allowed: true, Reason: ReasonAllowed}
	}
	var best *Grant
	for i := range grants {
		g := &grants[i]
		if g.Deny || !applies(*g) || !coversCall(*g) {
			continue
		}
		if best == nil || (best.RequireApproval && !g.RequireApproval) {
			best = g
		}
	}
	if best == nil {
		return deny(ReasonNoConnectionGrant, 0)
	}
	return Decision{Allowed: true, RequireApproval: best.RequireApproval, Reason: ReasonAllowed, GrantID: best.ID}
}

func deny(reason string, grantID int64) Decision {
	return Decision{Reason: reason, GrantID: grantID}
}

func hasGrant(grants []Grant, ok func(Grant) bool) bool {
	for _, g := range grants {
		if ok(g) {
			return true
		}
	}
	return false
}

// EnterGateway decides whether a principal may use a gateway at all: see its
// tools or hold a token for it. Every call is still checked by Decide.
func EnterGateway(p Principal, gw Gateway, grants []Grant, now time.Time) Decision {
	switch {
	case !p.Active:
		return deny(ReasonInactive, 0)
	case p.Role == "auditor":
		return deny(ReasonAuditor, 0)
	}
	applies := func(g Grant) bool {
		if g.ExpiresAt != nil && !now.Before(*g.ExpiresAt) {
			return false
		}
		if g.PrincipalID != 0 {
			return g.PrincipalID == p.ID
		}
		for _, id := range p.Groups {
			if id == g.GroupID {
				return true
			}
		}
		return false
	}
	allowed := false
	for _, g := range grants {
		if g.ConnectionID != 0 || g.GatewayID != gw.ID || !applies(g) {
			continue
		}
		if g.Deny {
			return deny(ReasonDenied, g.ID)
		}
		allowed = true
	}
	if gw.Personal {
		allowed = gw.OwnerID == p.ID
	} else if p.manager() {
		allowed = true
	}
	if !allowed {
		return deny(ReasonNoGatewayAccess, 0)
	}
	return Decision{Allowed: true, Reason: ReasonAllowed}
}
