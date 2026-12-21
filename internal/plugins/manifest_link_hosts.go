package plugins

import (
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strings"
)

// link_hosts: the hosts a plugin's `link` view components may point at
// (reference/plugin-views.md). Provider-neutral: core never names a host.
// Each entry is an exact host ("example.com") or one leading "*." label
// ("*.example.com", which covers every subdomain but not the bare domain).
// Never a bare "*", never an IP, never localhost, never a port or a path.
// Signed with the manifest; omitempty so older manifests are unchanged.
const MaxLinkHosts = 8

var linkLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidLinkHostPattern reports whether p is an acceptable link_hosts entry.
func ValidLinkHostPattern(p string) bool {
	p = strings.ToLower(p)
	if isDevLoopbackLink(p) {
		return true
	}
	if p == "" || len(p) > 253 {
		return false
	}
	p = strings.TrimPrefix(p, "*.")
	labels := strings.Split(p, ".")
	if len(labels) < 2 { // "com", "localhost", "*.com"
		return false
	}
	for _, l := range labels {
		if !linkLabelRe.MatchString(l) {
			return false
		}
	}
	// a name ending in digits only is an IP (or looks like one): refused
	if tld := labels[len(labels)-1]; strings.Trim(tld, "0123456789") == "" {
		return false
	}
	return net.ParseIP(p) == nil
}

// LinkHostAllowed reports whether host (a URL's Hostname()) is covered by
// one of patterns. No patterns means no link at all.
func LinkHostAllowed(host string, patterns []string) bool {
	host = strings.ToLower(host)
	if isDevLoopbackLink(host) {
		for _, p := range patterns {
			if strings.ToLower(p) == host {
				return true
			}
		}
		return false
	}
	if host == "" || net.ParseIP(host) != nil {
		return false
	}
	for _, p := range patterns {
		p = strings.ToLower(p)
		if strings.HasPrefix(p, "*.") {
			if suffix := p[1:]; len(host) > len(suffix) && strings.HasSuffix(host, suffix) {
				return true
			}
			continue
		}
		if host == p {
			return true
		}
	}
	return false
}

// validateLinkHosts checks the manifest's link_hosts at install and rollback.
func validateLinkHosts(m *Manifest) error {
	if len(m.LinkHosts) > MaxLinkHosts {
		return fmt.Errorf("manifest link_hosts has %d entries (max %d)", len(m.LinkHosts), MaxLinkHosts)
	}
	seen := make(map[string]bool, len(m.LinkHosts))
	for _, h := range m.LinkHosts {
		if !ValidLinkHostPattern(h) {
			return fmt.Errorf("manifest link_hosts %q must be an exact host or one leading \"*.\" label (never \"*\", an IP, localhost, a port or a path)", h)
		}
		k := strings.ToLower(h)
		if seen[k] {
			return fmt.Errorf("manifest link_hosts %q more than once", h)
		}
		seen[k] = true
	}
	return nil
}

// isDevLoopbackLink: ONLY a `-tags devplugins` build (ADR-0158, the same gate
// as unsigned plugins) lets a plugin link to localhost or a loopback/private
// IPv4 address (a local fake of the provider, reached from a phone on the
// LAN), and only when the manifest names that exact address. Never in a
// normal build.
func isDevLoopbackLink(h string) bool {
	if !allowUnsignedPlugins {
		return false
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.To4() != nil && (ip.IsLoopback() || ip.IsPrivate())
}

// LinkPortAllowed: a link uses the default https port; a devplugins build
// also lets a loopback link name its port (a local fake).
func LinkPortAllowed(host, port string) bool {
	return port == "" || port == "443" || isDevLoopbackLink(strings.ToLower(host))
}

// MaxConnectBytes bounds the raw connect block a manifest may carry.
const MaxConnectBytes = 16 << 10

// validateConnect checks only presence and size: a JSON object within bounds.
// Core never reads provider data out of it.
func validateConnect(m *Manifest) error {
	if len(m.Connect) == 0 {
		return nil
	}
	if len(m.Connect) > MaxConnectBytes {
		return fmt.Errorf("manifest connect block is %d bytes (max %d)", len(m.Connect), MaxConnectBytes)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(m.Connect, &obj) != nil || obj == nil {
		return fmt.Errorf("manifest connect must be a JSON object")
	}
	return nil
}
