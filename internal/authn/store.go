package authn

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ErrNoSession means a cookie matches no live session.
var ErrNoSession = errors.New("no session")

// Store keeps accounts and sessions. Session tokens arrive already hashed.
type Store interface {
	UpsertAccount(ctx context.Context, id Identity) (Account, error)
	CreateSession(ctx context.Context, accountID int64, tokenHash []byte, expires time.Time, userAgent string) error
	SessionAccount(ctx context.Context, tokenHash []byte, now time.Time) (Account, error)
	DeleteSession(ctx context.Context, tokenHash []byte) error
}

// DBStore is the Postgres Store (tables accounts and sessions).
type DBStore struct{ DB *sql.DB }

// UpsertAccount finds or creates the account for (provider, subject) and
// refreshes its name and verified email. Runs through the SECURITY DEFINER
// helper mcpkg_account_upsert (ADR-0009): accounts is row-level secured and
// the runtime role has no workspace scope here.
func (d DBStore) UpsertAccount(ctx context.Context, id Identity) (Account, error) {
	a := Account{IDP: id.IDP}
	err := d.DB.QueryRowContext(ctx,
		`SELECT id, email, display_name FROM mcpkg_account_upsert($1, $2, $3, $4)`,
		id.IDP, id.Subject, id.Email, id.Name).Scan(&a.ID, &a.Email, &a.Name)
	return a, err
}

func (d DBStore) CreateSession(ctx context.Context, accountID int64, tokenHash []byte, expires time.Time, userAgent string) error {
	if len(userAgent) > 300 {
		userAgent = userAgent[:300]
	}
	_, err := d.DB.ExecContext(ctx, `INSERT INTO sessions (token_hash, account_id, expires_at, user_agent) VALUES ($1, $2, $3, $4)`,
		tokenHash, accountID, expires, strings.ToValidUTF8(userAgent, ""))
	return err
}

func (d DBStore) SessionAccount(ctx context.Context, tokenHash []byte, now time.Time) (Account, error) {
	var a Account
	err := d.DB.QueryRowContext(ctx, `SELECT id, idp, email, display_name FROM mcpkg_session_account($1, $2)`,
		tokenHash, now).Scan(&a.ID, &a.IDP, &a.Email, &a.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNoSession
	}
	return a, err
}

func (d DBStore) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := d.DB.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}
