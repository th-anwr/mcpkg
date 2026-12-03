package upstream

import (
	"encoding/json"

	"github.com/mcpkg/mcpkg/internal/custody"
)

// Kind is the connection_credentials kind of an OAuth credential.
const Kind = "oauth"

// Credential is what mcpkg seals for an OAuth connection: the client and its
// tokens, so the gateway can refresh them.
type Credential struct {
	Client Client `json:"client"`
	Tokens Tokens `json:"tokens"`
}

// Flow is the sealed part of a sign-in in progress.
type Flow struct {
	Client      Client `json:"client"`
	Verifier    string `json:"verifier"`
	RedirectURI string `json:"redirect_uri"`
}

// CredentialBinding binds an OAuth credential to its place like any other
// credential (V04).
func CredentialBinding(workspaceID, connectionID, version int64) custody.Binding {
	return custody.Binding{WorkspaceID: workspaceID, ConnectionID: connectionID, Version: version, Kind: Kind, HeaderName: "Authorization"}
}

// FlowBinding binds a sign-in in progress to its connection. Its kind keeps
// it from being opened as a credential.
func FlowBinding(workspaceID, connectionID int64) custody.Binding {
	return custody.Binding{WorkspaceID: workspaceID, ConnectionID: connectionID, Kind: "oauth-flow"}
}

// Seal seals v as JSON.
func Seal(key *custody.ServerKey, v any, b custody.Binding) (custody.Sealed, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return custody.Sealed{}, err
	}
	return key.Seal(plain, b)
}

// Open opens what Seal sealed into v.
func Open(key *custody.ServerKey, s custody.Sealed, b custody.Binding, v any) error {
	plain, err := key.Open(s, b)
	if err != nil {
		return err
	}
	return json.Unmarshal(plain, v)
}
