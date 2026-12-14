package server

import (
	"net"
	"net/url"
	"strings"
)

// normalizeEndpointKey reduces a profile base URL to a canonical endpoint
// identity so spelling variants — trailing slashes, localhost vs 127.0.0.1,
// default ports, scheme/host case — compare equal. Two consumers rely on this:
// failover tiering (same-account detection) and the shared per-endpoint
// concurrency gate. Returns "" when the URL cannot be normalized; such
// endpoints never share caps, and empty==empty still counts as the same
// (provider-default) endpoint for failover affinity.
func normalizeEndpointKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		host = "127.0.0.1"
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	}
	path := strings.TrimRight(u.Path, "/")
	return scheme + "://" + host + path
}
