package policy

import (
	"slices"
	"testing"
	"time"
)

// IDs used below: principals 1 (alice), 2 (bob); group 10 (eng);
// gateways 100 (shared), 200 (alice's personal); connections 1000 (workspace,
// owned by alice), 2000 (alice's personal).
var (
	now     = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	past    = now.Add(-time.Hour)
	future  = now.Add(time.Hour)
	alice   = Principal{ID: 1, Role: "owner", Active: true}
	bob     = Principal{ID: 2, Role: "member", Active: true, Groups: []int64{10}}
	carol   = Principal{ID: 4, Role: "admin", Active: true}
	shared  = Gateway{ID: 100, Connections: map[int64]bool{1000: true}}
	mine    = Gateway{ID: 200, Personal: true, OwnerID: 1, Connections: map[int64]bool{1000: true, 2000: true}}
	wsConn  = Connection{ID: 1000, OwnerID: 1}
	ownConn = Connection{ID: 2000, OwnerID: 1, Personal: true}

	bobUsesShared = Grant{ID: 1, PrincipalID: 2, GatewayID: 100}
	engUsesShared = Grant{ID: 2, GroupID: 10, GatewayID: 100}
	bobUsesConn   = Grant{ID: 3, PrincipalID: 2, ConnectionID: 1000}
)

func TestDecide(t *testing.T) {
	cases := []struct {
		name    string
		p       Principal
		gw      Gateway
		conn    Connection
		tool    string
		grants  []Grant
		allowed bool
		reason  string
		grantID int64
	}{
		{"selection alone grants nothing", bob, shared, wsConn, "search", nil, false, ReasonNoGatewayAccess, 0},
		{"gateway access alone is not connection use", bob, shared, wsConn, "search", []Grant{bobUsesShared}, false, ReasonNoConnectionGrant, 0},
		{"gateway via group, connection via direct grant", bob, shared, wsConn, "search", []Grant{engUsesShared, bobUsesConn}, true, ReasonAllowed, 3},
		{"connection owner needs no connection grant", alice, shared, wsConn, "search", []Grant{{ID: 4, PrincipalID: 1, GatewayID: 100}}, true, ReasonAllowed, 0},
		{"tool grant covers its tool", bob, shared, wsConn, "search",
			[]Grant{bobUsesShared, {ID: 5, PrincipalID: 2, ConnectionID: 1000, Tool: "search"}}, true, ReasonAllowed, 5},
		{"tool grant does not cover another tool", bob, shared, wsConn, "delete_repo",
			[]Grant{bobUsesShared, {ID: 5, PrincipalID: 2, ConnectionID: 1000, Tool: "search"}}, false, ReasonNoConnectionGrant, 0},
		{"group deny on a tool beats a direct allow", bob, shared, wsConn, "delete_repo",
			[]Grant{bobUsesShared, bobUsesConn, {ID: 6, Deny: true, GroupID: 10, ConnectionID: 1000, Tool: "delete_repo"}}, false, ReasonDenied, 6},
		{"deny on the gateway blocks everything through it", bob, shared, wsConn, "search",
			[]Grant{bobUsesShared, bobUsesConn, {ID: 7, Deny: true, PrincipalID: 2, GatewayID: 100}}, false, ReasonDenied, 7},
		{"expired allow is ignored", bob, shared, wsConn, "search",
			[]Grant{bobUsesShared, {ID: 8, PrincipalID: 2, ConnectionID: 1000, ExpiresAt: &past}}, false, ReasonNoConnectionGrant, 0},
		{"expired deny is ignored", bob, shared, wsConn, "search",
			[]Grant{bobUsesShared, bobUsesConn, {ID: 9, Deny: true, PrincipalID: 2, ConnectionID: 1000, ExpiresAt: &past}}, true, ReasonAllowed, 3},
		{"unexpired allow works", bob, shared, wsConn, "search",
			[]Grant{bobUsesShared, {ID: 11, PrincipalID: 2, ConnectionID: 1000, ExpiresAt: &future}}, true, ReasonAllowed, 11},
		{"grant scoped to another gateway does not apply", bob, shared, wsConn, "search",
			[]Grant{bobUsesShared, {ID: 12, PrincipalID: 2, ConnectionID: 1000, GatewayID: 999}}, false, ReasonNoConnectionGrant, 0},
		{"connection not selected into the gateway", bob, Gateway{ID: 100, Connections: map[int64]bool{}}, wsConn, "search",
			[]Grant{bobUsesShared, bobUsesConn}, false, ReasonNotInGateway, 0},
		{"personal connection: other members never", bob, mine, ownConn, "search",
			[]Grant{{ID: 13, PrincipalID: 2, ConnectionID: 2000}}, false, ReasonPersonalConnection, 0},
		{"personal connection: owner through own personal gateway", alice, mine, ownConn, "search", nil, true, ReasonAllowed, 0},
		{"personal connection: not through a shared gateway", alice, Gateway{ID: 100, Connections: map[int64]bool{2000: true}}, ownConn, "search",
			[]Grant{{ID: 4, PrincipalID: 1, GatewayID: 100}}, false, ReasonPersonalConnection, 0},
		{"personal gateway is the owner's only", bob, mine, wsConn, "search", []Grant{bobUsesConn}, false, ReasonNoGatewayAccess, 0},
		{"auditor cannot invoke", Principal{ID: 3, Role: "auditor", Active: true}, shared, wsConn, "search",
			[]Grant{{ID: 14, PrincipalID: 3, GatewayID: 100}, {ID: 15, PrincipalID: 3, ConnectionID: 1000}}, false, ReasonAuditor, 0},
		{"removed principal", Principal{ID: 2, Role: "member"}, shared, wsConn, "search", []Grant{bobUsesShared, bobUsesConn}, false, ReasonInactive, 0},
		// ADR-0007: owners and admins need no grant in shared gateways.
		{"owner uses a shared gateway without a grant", alice, shared, wsConn, "search", nil, true, ReasonAllowed, 0},
		{"admin uses a connection someone else owns", carol, shared, wsConn, "delete_repo", nil, true, ReasonAllowed, 0},
		{"a deny still stops an admin", carol, shared, wsConn, "search",
			[]Grant{{ID: 16, Deny: true, PrincipalID: 4, ConnectionID: 1000, Tool: "search"}}, false, ReasonDenied, 16},
		{"an admin still can't use another's personal gateway", carol, mine, wsConn, "search", nil, false, ReasonNoGatewayAccess, 0},
		{"an admin still can't use another's personal connection", carol, Gateway{ID: 100, Connections: map[int64]bool{2000: true}}, ownConn, "search",
			nil, false, ReasonPersonalConnection, 0},
	}
	for _, c := range cases {
		d := Decide(Request{Principal: c.p, Gateway: c.gw, Connection: c.conn, Tool: c.tool, Now: now}, c.grants)
		if d.Allowed != c.allowed || d.Reason != c.reason || d.GrantID != c.grantID {
			t.Errorf("%s: got %+v, want allowed=%v reason=%s grant=%d", c.name, d, c.allowed, c.reason, c.grantID)
		}
		if !d.Allowed && !slices.Contains(DenyReasons, d.Reason) {
			t.Errorf("%s: reason %s is missing from DenyReasons", c.name, d.Reason)
		}
	}
}

func TestApprovalComesFromOneGrant(t *testing.T) {
	needsOK := Grant{ID: 20, PrincipalID: 2, ConnectionID: 1000, RequireApproval: true}
	req := Request{Principal: bob, Gateway: shared, Connection: wsConn, Tool: "search", Now: now}

	d := Decide(req, []Grant{bobUsesShared, needsOK})
	if !d.Allowed || !d.RequireApproval || d.GrantID != 20 {
		t.Errorf("only an approval grant applies: got %+v", d)
	}
	d = Decide(req, []Grant{bobUsesShared, needsOK, {ID: 21, GroupID: 10, ConnectionID: 1000, Tool: "search"}})
	if !d.Allowed || d.RequireApproval || d.GrantID != 21 {
		t.Errorf("a grant without approval covers the call on its own: got %+v", d)
	}
}

func TestEnterGateway(t *testing.T) {
	cases := []struct {
		name   string
		p      Principal
		gw     Gateway
		grants []Grant
		reason string
	}{
		{"no grant", bob, shared, nil, ReasonNoGatewayAccess},
		{"group grant", bob, shared, []Grant{engUsesShared}, ReasonAllowed},
		{"deny wins", bob, shared, []Grant{engUsesShared, {ID: 30, Deny: true, PrincipalID: 2, GatewayID: 100}}, ReasonDenied},
		{"connection grants don't open the gateway", bob, shared, []Grant{bobUsesConn}, ReasonNoGatewayAccess},
		{"expired grant", bob, shared, []Grant{{ID: 31, GroupID: 10, GatewayID: 100, ExpiresAt: &past}}, ReasonNoGatewayAccess},
		{"personal: owner", alice, mine, nil, ReasonAllowed},
		{"personal: others, even with a grant", bob, mine, []Grant{{ID: 32, PrincipalID: 2, GatewayID: 200}}, ReasonNoGatewayAccess},
		{"auditor", Principal{ID: 3, Role: "auditor", Active: true}, shared, []Grant{{ID: 33, PrincipalID: 3, GatewayID: 100}}, ReasonAuditor},
		{"owner, no grant", alice, shared, nil, ReasonAllowed},
		{"admin, no grant", carol, shared, nil, ReasonAllowed},
		{"admin denied", carol, shared, []Grant{{ID: 34, Deny: true, PrincipalID: 4, GatewayID: 100}}, ReasonDenied},
		{"admin, someone's personal gateway", carol, mine, nil, ReasonNoGatewayAccess},
	}
	for _, c := range cases {
		d := EnterGateway(c.p, c.gw, c.grants, now)
		if d.Reason != c.reason || d.Allowed != (c.reason == ReasonAllowed) {
			t.Errorf("%s: got %+v, want %s", c.name, d, c.reason)
		}
		if !d.Allowed && !slices.Contains(DenyReasons, d.Reason) {
			t.Errorf("%s: reason %s is missing from DenyReasons", c.name, d.Reason)
		}
	}
}
