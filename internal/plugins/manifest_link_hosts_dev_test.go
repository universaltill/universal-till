//go:build devplugins

package plugins

import "testing"

// Only a devplugins build (unsigned plugins, ADR-0158) lets a plugin link to
// loopback, for a local fake of its provider.
func TestLinkHosts_DevPluginsBuildAllowsLoopbackFake(t *testing.T) {
	if !ValidLinkHostPattern("127.0.0.1") || !LinkHostAllowed("127.0.0.1", []string{"stripe.com", "127.0.0.1"}) {
		t.Fatal("a devplugins build must allow a loopback fake")
	}
	if LinkHostAllowed("127.0.0.1", []string{"stripe.com"}) || LinkHostAllowed("192.168.1.93", []string{"127.0.0.1"}) {
		t.Fatal("a local address must be named exactly in link_hosts")
	}
	if !ValidLinkHostPattern("192.168.1.93") || !LinkHostAllowed("192.168.1.93", []string{"192.168.1.93"}) {
		t.Fatal("a devplugins build must allow the LAN address of the fake, named exactly")
	}
	if ValidLinkHostPattern("8.8.8.8") || LinkHostAllowed("8.8.8.8", []string{"8.8.8.8"}) || ValidLinkHostPattern("*.168.1.93") {
		t.Fatal("never a public IP")
	}
	if !LinkPortAllowed("127.0.0.1", "18095") || LinkPortAllowed("example.com", "8443") {
		t.Fatal("port rule")
	}
}
