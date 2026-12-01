package authn

import (
	"context"
	"errors"
	"strconv"
)

// Provider is one OAuth sign-in provider. URLs are fields so tests can point
// them at a fake server.
type Provider struct {
	Name, Label            string // "github", "GitHub"
	ClientID, ClientSecret string
	AuthURL, TokenURL      string
	APIBase                string // where Identify asks who signed in
	Scopes                 []string
	PKCE                   bool
	ExtraAuthParams        map[string]string
	Identify               func(ctx context.Context, s *Service, p *Provider, accessToken string) (Identity, error)
}

// GitHub signs in with a GitHub OAuth app.
func GitHub(clientID, clientSecret string) *Provider {
	return &Provider{
		Name: "github", Label: "GitHub", ClientID: clientID, ClientSecret: clientSecret,
		AuthURL:  "https://github.com/login/oauth/authorize",
		TokenURL: "https://github.com/login/oauth/access_token",
		APIBase:  "https://api.github.com",
		Scopes:   []string{"read:user", "user:email"},
		Identify: githubIdentity,
	}
}

func githubIdentity(ctx context.Context, s *Service, p *Provider, token string) (Identity, error) {
	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := s.apiGet(ctx, p.APIBase+"/user", token, &u); err != nil {
		return Identity{}, err
	}
	if u.ID == 0 {
		return Identity{}, errors.New("github: no user id")
	}
	id := Identity{IdP: "github", Subject: strconv.FormatInt(u.ID, 10), Name: u.Name}
	if id.Name == "" {
		id.Name = u.Login
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	// The email list is optional: sign-in works without an email.
	if err := s.apiGet(ctx, p.APIBase+"/user/emails", token, &emails); err == nil {
		for _, e := range emails {
			if e.Primary && e.Verified {
				id.Email = e.Email
			}
		}
	}
	return id, nil
}

// Google signs in with Google (OpenID Connect, with PKCE).
func Google(clientID, clientSecret string) *Provider {
	return &Provider{
		Name: "google", Label: "Google", ClientID: clientID, ClientSecret: clientSecret,
		AuthURL:         "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:        "https://oauth2.googleapis.com/token",
		APIBase:         "https://openidconnect.googleapis.com",
		Scopes:          []string{"openid", "email", "profile"},
		PKCE:            true,
		ExtraAuthParams: map[string]string{"prompt": "select_account"},
		Identify:        googleIdentity,
	}
}

// googleIdentity reads the userinfo endpoint with the access token that
// Google's token endpoint just issued over TLS, instead of verifying the ID
// token's signature locally.
func googleIdentity(ctx context.Context, s *Service, p *Provider, token string) (Identity, error) {
	var u struct {
		Sub           string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
	}
	if err := s.apiGet(ctx, p.APIBase+"/v1/userinfo", token, &u); err != nil {
		return Identity{}, err
	}
	if u.Sub == "" {
		return Identity{}, errors.New("google: no subject")
	}
	id := Identity{IdP: "google", Subject: u.Sub, Name: u.Name}
	if u.EmailVerified {
		id.Email = u.Email
	}
	if id.Name == "" {
		id.Name = id.Email
	}
	return id, nil
}
