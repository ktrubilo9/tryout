package config

import (
	"net"
	"net/netip"
	"strings"
)

// Snapshot is the lookup tables for one FullConfig. VHostsByDomain uses
// NormalizeHost, the same reduction applied to a request's Host header.
type Snapshot struct {
	Raw            *FullConfig
	BackendsById   map[string]*BackendConfig
	PoliciesById   map[string]*SecurityPolicy
	VHostsByDomain map[string]*VirtualHost // keyed by NormalizeHost(Domain)
}

// NormalizeHost reduces a Host header or a configured domain to the form used
// for matching: lowercase, without a port, without the brackets of an IPv6
// address and without the final dots of a fully qualified name.
//
// A valid host has at most one port and one pair of brackets, so each is
// removed at most once and all trailing dots are removed in one step. This
// keeps the work linear in the length of the input, which matters because the
// client controls the Host header. If what remains is still not a plain host
// name or IP address (for example "[[::1]]" or "[a:b]:80"), the input is
// returned unchanged apart from lowercasing, which keeps the result stable.
func NormalizeHost(host string) string {
	rest := host
	if name, _, err := net.SplitHostPort(rest); err == nil {
		rest = name
	} else if strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") {
		rest = rest[1 : len(rest)-1]
	}
	rest = strings.TrimRight(rest, ".")
	if strings.ContainsAny(rest, "[]") {
		return strings.ToLower(host)
	}
	if strings.Contains(rest, ":") {
		if _, err := netip.ParseAddr(rest); err != nil {
			return strings.ToLower(host)
		}
	}
	return strings.ToLower(rest)
}

// VirtualHostForHost finds the virtual host serving a Host header. Routing and
// security policies must both use it: if they disagreed about which names match,
// a request could be routed without its rate limit.
func (s *Snapshot) VirtualHostForHost(host string) *VirtualHost {
	if s == nil {
		return nil
	}
	return s.VHostsByDomain[NormalizeHost(host)]
}

func BuildSnapshot(cfg *FullConfig) *Snapshot {
	if cfg == nil {
		return nil
	}

	snapshot := &Snapshot{
		Raw:            cfg,
		BackendsById:   make(map[string]*BackendConfig, len(cfg.Backends)),
		PoliciesById:   make(map[string]*SecurityPolicy, len(cfg.Security.Policies)),
		VHostsByDomain: make(map[string]*VirtualHost, len(cfg.VirtualHosts)),
	}

	for _, backend := range cfg.Backends {
		if backend == nil {
			continue
		}
		snapshot.BackendsById[backend.Id] = backend
	}

	for i := range cfg.Security.Policies {
		policy := &cfg.Security.Policies[i]
		snapshot.PoliciesById[policy.Id] = policy
	}

	for i := range cfg.VirtualHosts {
		vhost := &cfg.VirtualHosts[i]
		snapshot.VHostsByDomain[NormalizeHost(vhost.Domain)] = vhost
	}

	return snapshot
}
