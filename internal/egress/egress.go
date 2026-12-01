// Package egress makes outbound HTTP requests to hosts that tenants choose
// (R08, N01). Every connection is checked at dial time, after DNS
// resolution, so a redirect or a DNS-rebinding answer can't reach private,
// loopback, link-local, metadata or other internal addresses. Requests never
// use a proxy, and never carry the caller's cookies or headers.
package egress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"time"
)

// Options configure a Client.
type Options struct {
	Timeout time.Duration // whole request, including reading the body
	// AllowLoopback lets tests reach httptest servers. Production code must
	// never set it.
	AllowLoopback bool
	// RootCAs replaces the system roots; tests use it to trust httptest
	// TLS servers.
	RootCAs *x509.CertPool
}

var extraBlocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, and broadcast
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64, which can map to private IPv4
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
}

// Blocked reports whether a connection to ip must be refused.
func Blocked(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return true // IsLinkLocalUnicast covers 169.254.169.254; IsPrivate covers fd00:ec2::254
	}
	for _, p := range extraBlocked {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Client returns an HTTP client that refuses blocked destinations.
func Client(o Options) *http.Client {
	if o.Timeout == 0 {
		o.Timeout = 60 * time.Second
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			var allowed []netip.Addr
			for _, ip := range ips {
				if o.AllowLoopback && ip.Unmap().IsLoopback() {
					allowed = append(allowed, ip)
					continue
				}
				if Blocked(ip) {
					return nil, fmt.Errorf("egress: %s resolves to %s, which is not a public address", host, ip)
				}
				allowed = append(allowed, ip)
			}
			if len(allowed) == 0 {
				return nil, fmt.Errorf("egress: %s has no address", host)
			}
			var lastErr error
			for _, ip := range allowed {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: o.RootCAs},
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          100,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   o.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("egress: too many redirects")
			}
			if req.URL.Scheme != "https" && !o.AllowLoopback {
				return errors.New("egress: redirect away from https refused")
			}
			return nil
		},
	}
}
