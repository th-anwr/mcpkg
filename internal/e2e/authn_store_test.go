package e2e

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mcpkg/mcpkg/internal/authn"
)

func TestAuthnDBStore(t *testing.T) {
	ctx := context.Background()
	st := authn.DBStore{DB: testDB(t)}

	a, err := st.UpsertAccount(ctx, authn.Identity{IdP: "github", Subject: "42", Email: "octo@example.com", Name: "Octo"})
	if err != nil {
		t.Fatal(err)
	}
	again, err := st.UpsertAccount(ctx, authn.Identity{IdP: "github", Subject: "42", Name: "Octo Cat"})
	if err != nil || again.ID != a.ID || again.Name != "Octo Cat" || again.Email != "" {
		t.Errorf("same provider and subject must update one account: %+v, %v", again, err)
	}
	other, err := st.UpsertAccount(ctx, authn.Identity{IdP: "google", Subject: "42", Email: "octo@example.com"})
	if err != nil || other.ID == a.ID {
		t.Errorf("another provider is another account, even with the same email: %+v, %v", other, err)
	}

	now := time.Now()
	h := []byte("0123456789abcdef0123456789abcdef")
	if err := st.CreateSession(ctx, a.ID, h, now.Add(time.Hour), "test agent"); err != nil {
		t.Fatal(err)
	}
	if got, err := st.SessionAccount(ctx, h, now); err != nil || got.ID != a.ID || got.IdP != "github" {
		t.Errorf("live session: %+v, %v", got, err)
	}
	if _, err := st.SessionAccount(ctx, h, now.Add(2*time.Hour)); !errors.Is(err, authn.ErrNoSession) {
		t.Errorf("expired session: %v, want ErrNoSession", err)
	}
	if err := st.DeleteSession(ctx, h); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SessionAccount(ctx, h, now); !errors.Is(err, authn.ErrNoSession) {
		t.Errorf("deleted session: %v, want ErrNoSession", err)
	}
}
