package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Revoke follows RFC 7009. Lack of an advertised endpoint is explicit manual
// cleanup, not success. Both refresh and access tokens are invalidated.
func (c Client) Revoke(ctx context.Context, hc *http.Client, t Tokens) error {
	if _, ok := httpsURL(c.RevocationEndpoint); !ok {
		return errors.New("provider: revocation endpoint unavailable")
	}
	for _, item := range []struct{ token, hint string }{{t.RefreshToken, "refresh_token"}, {t.AccessToken, "access_token"}} {
		if item.token == "" {
			continue
		}
		values := url.Values{"token": {item.token}, "token_type_hint": {item.hint}}
		if c.AuthMethod == "none" || c.AuthMethod == "client_secret_post" {
			values.Set("client_id", c.ID)
		}
		if c.AuthMethod == "client_secret_post" {
			values.Set("client_secret", c.Secret)
		}
		req, err := http.NewRequestWithContext(ctx, "POST", c.RevocationEndpoint, strings.NewReader(values.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if c.AuthMethod == "client_secret_basic" {
			req.SetBasicAuth(url.QueryEscape(c.ID), url.QueryEscape(c.Secret))
		}
		client := *hc
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := client.Do(req)
		if err != nil {
			return errors.New("provider: revocation transport failed")
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return errors.New("provider: revocation refused")
		}
	}
	return nil
}
