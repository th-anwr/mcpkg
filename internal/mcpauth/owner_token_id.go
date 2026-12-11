package mcpauth

import (
	"context"
	"database/sql"
)

// OwnerAccessTokenID returns the row id of a live owner-gateway access
// token. Strict dispatch keeps it to re-check the token at admission and
// again at dispatch (migration 030).
func OwnerAccessTokenID(ctx context.Context, db *sql.DB, token string) (int64, error) {
	var id sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT mcpkg_owner_access_token_id($1)`, hashOf(token)).Scan(&id); err != nil {
		return 0, err
	}
	if !id.Valid {
		return 0, ErrInvalidToken
	}
	return id.Int64, nil
}
