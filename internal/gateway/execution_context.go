package gateway

import (
	"errors"
	"time"
)

// ExecutionContext is server-produced. Never unmarshal it from client JSON.
// OwnerAccountID identifies whose endpoint this is; ActorAccountID is who
// authorized this particular OAuth client. They are deliberately separate.
type ExecutionContext struct {
	OwnerGatewayID, OwnerAccountID, ActorAccountID    int64
	WorkspaceID, PrincipalID, ConnectionID            int64
	OAuthClientID                                     string
	ConsentID, TokenID, TokenFamilyID                 int64
	PolicyEpoch, CredentialVersion, ConnectionVersion int64
	CredentialSubject                                 string
	CustodyMode                                       string
	SchemaDigest                                      string
	LeaseID                                           string
	AccessExpiresAt                                   time.Time
}

// CurrentExecution is loaded authoritatively inside the final dispatch
// transaction. A metadata cache must never populate permission booleans.
type CurrentExecution struct {
	Context                                                    ExecutionContext
	TokenActive, FamilyActive, ConsentActive, MembershipActive bool
	WorkspaceAttached, ConnectionSelected, PlanAllowed         bool
	PolicyAllowed, ApprovalSatisfied, SchemaApproved           bool
	ConnectionReady, CredentialActive, LeaseActive             bool
}

func ValidateExecution(admitted ExecutionContext, current CurrentExecution, now time.Time) error {
	c := current.Context
	expected, actual := admitted, c
	expected.AccessExpiresAt = time.Time{}
	actual.AccessExpiresAt = time.Time{}
	if expected != actual || !admitted.AccessExpiresAt.Equal(c.AccessExpiresAt) {
		return errors.New("execution: context changed; admit again")
	}
	if c.ActorAccountID <= 0 || c.PrincipalID <= 0 || c.WorkspaceID <= 0 || c.ConnectionID <= 0 || c.OwnerGatewayID <= 0 || c.ConsentID <= 0 || c.TokenID <= 0 || c.TokenFamilyID <= 0 || c.CredentialSubject == "" || !now.Before(c.AccessExpiresAt) {
		return errors.New("execution: invalid identity or expiry")
	}
	if !current.TokenActive || !current.FamilyActive || !current.ConsentActive || !current.MembershipActive || !current.WorkspaceAttached || !current.ConnectionSelected || !current.PlanAllowed || !current.PolicyAllowed || !current.ApprovalSatisfied || !current.SchemaApproved || !current.ConnectionReady || !current.CredentialActive {
		return errors.New("execution: authorization no longer valid")
	}
	switch c.CustodyMode {
	case "managed":
		if c.LeaseID != "" {
			return errors.New("execution: unexpected managed lease")
		}
	case "owner_unlocked":
		if c.LeaseID == "" || !current.LeaseActive {
			return errors.New("execution: owner unlock required")
		}
	default:
		return errors.New("execution: unknown custody mode")
	}
	return nil
}
