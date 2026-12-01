# ADR-0003: Website sign-in with GitHub and Google

**Status:** accepted; the owner chose GitHub + Google, 2026-12-01.
**Code:** `internal/authn`, `internal/web/account.go`

## Decision

- **Providers.** People sign in to the website with OAuth 2.0 authorization codes. We never see or store a password.
  - GitHub: an OAuth app, scopes `read:user user:email`.
  - Google: OpenID Connect, scopes `openid email profile`, with PKCE.
- **Accounts.** An account is the pair of provider and the provider's stable user ID (GitHub's numeric ID, Google's `sub`). An email is stored only when the provider marks it verified.
- **No automatic merging.** Accounts from different providers aren't merged, even when the email matches, because merging on email lets a provider that allows unverified emails take over an account. Linking will be an explicit action by a signed-in user.
- **Sessions.** A session is 32 random bytes in an `HttpOnly`, `Secure`, `SameSite=Lax` cookie, valid for 30 days. The database stores only its SHA-256 hash, so reading the database doesn't give anyone a usable cookie. Signing out deletes the session.
- **The sign-in round trip.** State and the PKCE verifier travel in a 10-minute signed cookie. The page to return to after sign-in must be a path on this site.
- **Scope of this login.** This is website sign-in only. MCP clients will authenticate to gateways with their own OAuth flow (ADR-0002, step c). Provider OAuth for each connection is separate again.
- **Off by default.** Sign-in is off unless a provider's client ID and secret are set: `GITHUB_CLIENT_ID`/`GITHUB_CLIENT_SECRET`, `GOOGLE_CLIENT_ID`/`GOOGLE_CLIENT_SECRET`, plus `SESSION_SECRET` for the signed cookie.

## Owner setup (not done yet)

1. Create a GitHub OAuth app with the callback URL `https://mcpkglabs.com/auth/github/callback`.
2. Create a Google OAuth client of type "Web application" with the redirect URI `https://mcpkglabs.com/auth/google/callback`.
3. Put the IDs and secrets in the core's `.env`, together with a random `SESSION_SECRET` (32+ characters). Never commit them.
