package privatehttp

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

// Proxy forwards to an operator-configured destination only; never accept a broker URL from a user.
// Authorization and exact resource paths pass through; the broker authenticates
// every MCP bearer token itself. This is a private proxy, not a secret-return API.
func Proxy(endpoint, serverName string, cfg *tls.Config) (http.Handler, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return nil, errors.New("invalid broker endpoint")
	}
	if cfg == nil || serverName == "" {
		return nil, errors.New("missing broker TLS identity")
	}
	t := cfg.Clone()
	t.ServerName = serverName
	p := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(u)
		pr.Out.Header.Del("X-Forwarded-For")
		pr.Out.Header.Del("X-Forwarded-Host")
		pr.Out.Header.Del("X-Forwarded-Proto")
	}, Transport: &http.Transport{TLSClientConfig: t, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 55 * time.Second, MaxIdleConnsPerHost: 64},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "broker unavailable", http.StatusServiceUnavailable)
		}}
	return p, nil
}
