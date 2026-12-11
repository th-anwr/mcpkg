package gateway

// Strict dispatch's schema registry: what a connection's tools look like
// through each credential subject, and which version an owner or admin (or,
// for a member's own credential, the member) approved. Under strict
// dispatch only approved tools are listed and callable, and a call's
// arguments must match the approved input schema.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpkg/mcpkg/internal/console"
)

// maxSchemaBytes bounds one connection's recorded tool metadata, and one
// tool's input schema when a call is checked against it.
const maxSchemaBytes = 1 << 20

// credentialSubject names whose view of the tools a listing is: "owner" for
// a shared credential, "member:<principal id>" for a member's own. A
// per-member listing without a member (the share dialog) has none.
func credentialSubject(c caller, conn connection) (string, bool) {
	if conn.credentialMode != "per_member" {
		return "owner", true
	}
	if c.principalID == 0 {
		return "", false
	}
	return "member:" + strconv.FormatInt(c.principalID, 10), true
}

// schemaDefinition is the canonical form of a tool list and its digest:
// the tools sorted by name, each name once.
func schemaDefinition(tools []*mcp.Tool) ([]byte, string, error) {
	sorted := make([]*mcp.Tool, 0, len(tools))
	for _, t := range tools {
		if t == nil || t.Name == "" {
			return nil, "", errors.New("gateway: an upstream tool has no name")
		}
		sorted = append(sorted, t)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for i := 1; i < len(sorted); i++ {
		if sorted[i].Name == sorted[i-1].Name {
			return nil, "", errors.New("gateway: upstream tool names repeat")
		}
	}
	raw, err := json.Marshal(sorted)
	if err != nil {
		return nil, "", err
	}
	if len(raw) > maxSchemaBytes {
		return nil, "", errors.New("gateway: upstream tool metadata is too large")
	}
	sum := sha256.Sum256(raw)
	return raw, "go-json-tools-v2:" + hex.EncodeToString(sum[:]), nil
}

// observeSchema records a freshly listed tool set as the connection's
// observed schema for the listing's credential subject.
func (g *Gateway) observeSchema(ctx context.Context, c caller, conn connection, tools []*mcp.Tool) error {
	subject, ok := credentialSubject(c, conn)
	if !ok {
		return nil
	}
	def, digest, err := schemaDefinition(tools)
	if err != nil {
		return err
	}
	return console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_snapshots (workspace_id, connection_id, subject, digest, definition)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, c.workspaceID, conn.id, subject, digest, string(def)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO schema_registry (workspace_id, connection_id, subject, observed_digest)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (workspace_id, connection_id, subject) DO UPDATE SET observed_digest = excluded.observed_digest
			WHERE schema_registry.observed_digest <> excluded.observed_digest`, c.workspaceID, conn.id, subject, digest)
		return err
	})
}

// approvedTools returns the connection's tools as approved for the
// caller's credential subject, or none while the observed tools differ
// from the approved ones (or none were approved).
func (g *Gateway) approvedTools(ctx context.Context, c caller, conn connection) ([]*mcp.Tool, error) {
	subject, ok := credentialSubject(c, conn)
	if !ok {
		return nil, nil
	}
	var raw []byte
	err := console.InWorkspace(ctx, g.DB, c.workspaceID, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT d.definition FROM schema_registry r
			JOIN schema_snapshots d ON d.workspace_id = r.workspace_id AND d.connection_id = r.connection_id
				AND d.subject = r.subject AND d.digest = r.approved_digest
			WHERE r.workspace_id = $1 AND r.connection_id = $2 AND r.subject = $3 AND r.approved_digest = r.observed_digest`,
			c.workspaceID, conn.id, subject).Scan(&raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var tools []*mcp.Tool
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, err
	}
	return tools, nil
}

// RefreshSchema re-lists a connection's tools for strict dispatch, past
// the tool cache, so what the shared credential sees now is recorded for
// review. Members' own views are recorded when they list tools.
func (g *Gateway) RefreshSchema(ctx context.Context, workspaceID, connectionID, principalID int64) error {
	if !g.Strict {
		return errors.New("gateway: strict dispatch is off")
	}
	g.mu.Lock()
	for k := range g.tools {
		if k.connection == connectionID {
			delete(g.tools, k)
		}
	}
	g.mu.Unlock()
	_, err := g.ToolInfos(ctx, workspaceID, connectionID, principalID)
	return err
}

// validateArguments checks a call's arguments against the tool's input
// schema in the approved snapshot. It returns a denial reason and detail,
// or no reason when they match.
func validateArguments(ctx context.Context, tx *sql.Tx, s dispatchSnapshot, tool string, args []byte) (string, string, error) {
	var schema []byte
	err := tx.QueryRowContext(ctx, `SELECT x->'inputSchema' FROM schema_snapshots d
		CROSS JOIN LATERAL jsonb_array_elements(d.definition) x
		WHERE d.workspace_id = $1 AND d.connection_id = $2 AND d.subject = $3 AND d.digest = $4 AND x->>'name' = $5`,
		s.Workspace, s.Connection, s.Subject, s.SchemaDigest, tool).Scan(&schema)
	if errors.Is(err, sql.ErrNoRows) {
		return "tool_not_in_schema", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if err := checkArguments(schema, args); err != nil {
		return "invalid_arguments", shorten(err.Error(), 300), nil
	}
	return "", "", nil
}

// checkArguments validates arguments (a JSON object; empty means {})
// against a JSON Schema. Remote references are never fetched.
func checkArguments(schema, args []byte) error {
	if len(bytes.TrimSpace(schema)) == 0 || bytes.Equal(bytes.TrimSpace(schema), []byte("null")) {
		schema = []byte(`{"type":"object"}`)
	}
	if len(schema) > maxSchemaBytes {
		return errors.New("the approved input schema is too large to check")
	}
	s := new(jsonschema.Schema)
	if err := json.Unmarshal(schema, s); err != nil {
		return fmt.Errorf("the approved input schema can't be read: %w", err)
	}
	resolved, err := s.Resolve(nil)
	if err != nil {
		return fmt.Errorf("the approved input schema can't be used: %w", err)
	}
	var instance any = map[string]any{}
	if trimmed := bytes.TrimSpace(args); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &instance); err != nil {
			return err
		}
	}
	return resolved.Validate(instance)
}
