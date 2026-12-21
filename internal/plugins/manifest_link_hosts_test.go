package plugins

import (
	"strings"
	"testing"
)

// link_hosts: the hosts a plugin's `link` view components may point at
// (provider-neutral; exact hosts or one leading "*." label, never "*", never an IP).

func TestLinkHostPattern(t *testing.T) {
	good := []string{"example.com", "*.example.com", "shop.example.co.uk", "a-b.example.com", "EXAMPLE.com"}
	bad := []string{"", "*", "*.", "*.*", "*.com", "**.example.com", "a.*.example.com", "*example.com", "example.*",
		"127.0.0.1", "10.0.0.1", "8.8.8.8", "*.127.0.0.1", "[::1]", "::1", "localhost", "*.localhost", "example.com:8443", "exa mple.com",
		"https://example.com", "example.com/x", "user@example.com", "-a.example.com", "a..example.com", "example.com.", "ex_ample.com"}
	for _, p := range good {
		if !ValidLinkHostPattern(p) {
			t.Errorf("%q must be a valid link host", p)
		}
	}
	for _, p := range bad {
		if isDevLoopbackLink(strings.ToLower(p)) {
			continue // a devplugins build accepts a loopback fake (manifest_link_hosts_dev_test.go)
		}
		if ValidLinkHostPattern(p) {
			t.Errorf("%q must be refused", p)
		}
	}
}

func TestLinkHostAllowed(t *testing.T) {
	pats := []string{"example.com", "*.example.com"}
	yes := []string{"example.com", "www.example.com", "a.b.example.com", "EXAMPLE.COM"}
	no := []string{"evilexample.com", "example.com.evil.net", "example.org", "", "127.0.0.1", "xexample.com", "com"}
	for _, h := range yes {
		if !LinkHostAllowed(h, pats) {
			t.Errorf("%q must be allowed", h)
		}
	}
	for _, h := range no {
		if LinkHostAllowed(h, pats) {
			t.Errorf("%q must not be allowed", h)
		}
	}
	if LinkHostAllowed("example.com", nil) || LinkHostAllowed("example.com", []string{}) {
		t.Errorf("no declared hosts means no link is allowed")
	}
	if LinkHostAllowed("a.example.com", []string{"example.com"}) {
		t.Errorf("an exact host does not cover its subdomains")
	}
	if LinkHostAllowed("example.com", []string{"*.example.com"}) {
		t.Errorf("*.example.com does not cover the bare domain")
	}
}

func TestManifestLinkHostsValidation(t *testing.T) {
	m := &Manifest{ID: "com.test.l", LinkHosts: []string{"example.com", "*.example.com"}}
	if err := validateLinkHosts(m); err != nil {
		t.Fatalf("valid link_hosts refused: %v", err)
	}
	for _, bad := range [][]string{{"*"}, {"8.8.8.8"}, {"example.com", "example.com"}, {"EXAMPLE.com", "example.com"}, make([]string, MaxLinkHosts+1)} {
		if len(bad) == MaxLinkHosts+1 {
			for i := range bad {
				bad[i] = "h" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + ".example.com"
			}
		}
		if err := validateLinkHosts(&Manifest{ID: "com.test.l", LinkHosts: bad}); err == nil {
			t.Errorf("link_hosts %v must be refused", bad)
		}
	}
	if err := validateLinkHosts(&Manifest{ID: "com.test.l"}); err != nil {
		t.Errorf("no link_hosts is fine: %v", err)
	}
}
