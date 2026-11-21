package api

import (
	"net"
	"net/url"
	"strings"
)

// Hosts returns the Host header values a server bound to bind and reachable
// at publicURL should answer to: the bind address itself, its loopback
// spellings when it listens on loopback or all interfaces, and the public
// URL's host.
func Hosts(bind, publicURL string) []string {
	hosts := []string{}
	seen := map[string]bool{}

	add := func(h string) {
		h = strings.ToLower(h)
		if h != "" && !seen[h] {
			seen[h] = true
			hosts = append(hosts, h)
		}
	}

	add(bind)

	if host, port, err := net.SplitHostPort(bind); err == nil && isLocal(host) {
		add("localhost:" + port)
		add("127.0.0.1:" + port)
		add("[::1]:" + port)
	}

	if u, err := url.Parse(publicURL); err == nil && u.Host != "" {
		add(u.Host)
	}

	return hosts
}

// isLocal reports whether a bind host means loopback or all interfaces.
func isLocal(host string) bool {
	switch host {
	case "", "0.0.0.0", "::", "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}
