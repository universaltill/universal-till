package pages

import (
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
)

// stubLANIP pins lanipIPv4 for one test.
func stubLANIP(t *testing.T, ip string, err error) {
	t.Helper()
	prev := lanipIPv4
	lanipIPv4 = func() (string, error) { return ip, err }
	t.Cleanup(func() { lanipIPv4 = prev })
}

// ut-docs#2774: the main till's check-in carries the host:port a replica
// on the shop LAN dials it on — the LAN address plus this till's listen
// port — so a replica whose mDNS finds nothing can ask the cloud.
func TestBuildCloudHooks_MainTillReportsLANAddress(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	dp.Cfg.ListenAddr = ":37673"
	stubLANIP(t, "192.168.1.30", nil)
	extra := buildCloudHooks(dp, nil).DeviceExtra(t.Context())
	if got := extra[cloudsync.LANAddressKey]; got != "192.168.1.30:37673" {
		t.Fatalf("lan_address = %#v, want %q", got, "192.168.1.30:37673")
	}
}

// An additional till never reports one: it is not the till a replica looks
// for (cloudsync drops it on any non-primary role as well).
func TestBuildCloudHooks_AdditionalTillOmitsLANAddress(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	dp.Cfg.ListenAddr = ":37673"
	stubLANIP(t, "192.168.1.30", nil)
	setReplica(t, dp)
	if v, ok := buildCloudHooks(dp, nil).DeviceExtra(t.Context())[cloudsync.LANAddressKey]; ok {
		t.Fatalf("an additional till reported lan_address = %#v", v)
	}
}

// No LAN address (not on a network yet) → nothing is reported; never a
// loopback placeholder a replica would dial itself on.
func TestBuildCloudHooks_NoLANAddressOmitsIt(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	dp.Cfg.ListenAddr = ":37673"
	stubLANIP(t, "", errors.New("no LAN address"))
	if v, ok := buildCloudHooks(dp, nil).DeviceExtra(t.Context())[cloudsync.LANAddressKey]; ok {
		t.Fatalf("lan_address = %#v with no LAN address", v)
	}
}

// The replica's cloud lookup authenticates as this till's own enrolled
// device (ut-docs#2730): the effective marketplace endpoint, store id and
// device bearer — the same identity the check-in uses.
func TestPrimaryWatchCloudCredentials_AreThisTillsOwn(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	dp.Cfg.Marketplace.MerchantToken = "device-token-1"
	endpoint, storeID, token := primaryWatchCloudCredentials(dp)()
	if endpoint != "http://marketplace.test" || storeID != "store-1" || token != "device-token-1" {
		t.Fatalf("credentials = %q, %q, %q", endpoint, storeID, token)
	}
}

// The pairing address carries the port the till really listens on: a kiosk
// browser on localhost, a portless Host and a Host naming a VM bridge all end
// up as LAN-ip:listener-port.
func TestAdvertisableHostPort_UsesTheRealListenerPort(t *testing.T) {
	stubLANIP(t, "192.168.1.93", nil)
	for _, c := range []struct{ host, port, want string }{
		{"127.0.0.1:8080", "18090", "192.168.1.93:18090"},
		{"localhost", "18090", "192.168.1.93:18090"},
		{"localhost:3000", "", "192.168.1.93:3000"},
		{"192.168.1.50", "18090", "192.168.1.50:18090"},
		{"192.168.1.50:8080", "18090", "192.168.1.50:8080"},
	} {
		got, err := advertisableHostPort(c.host, c.port)
		if err != nil || got != c.want {
			t.Errorf("advertisableHostPort(%q, %q) = %q %v, want %q", c.host, c.port, got, err, c.want)
		}
	}
}

func TestAdvertisableHostPort_NoLANAddressIsAnError(t *testing.T) {
	stubLANIP(t, "", errors.New("no address"))
	if _, err := advertisableHostPort("localhost:18090", "18090"); err == nil {
		t.Fatal("want an error when the till has no LAN address (IPv6-only)")
	}
}

func TestPairAlternatives_OffersAtMostTwoOthersAndHidesTheChosen(t *testing.T) {
	prev := lanipCandidates
	lanipCandidates = func(int) []net.IP {
		return []net.IP{net.ParseIP("192.168.1.93"), net.ParseIP("10.0.0.7"), net.ParseIP("172.16.0.4")}
	}
	t.Cleanup(func() { lanipCandidates = prev })
	got := pairAlternatives("192.168.1.93:18090", "18090")
	if len(got) != 2 || got[0] != "10.0.0.7:18090" || got[1] != "172.16.0.4:18090" {
		t.Fatalf("alternatives = %v", got)
	}
	if pairAlternatives("x", "") != nil {
		t.Fatal("no port, no alternatives")
	}
	html := pairAlternativesHTML(func(s string) string { return s }, "http", "192.168.1.93:18090", "18090")
	if !strings.Contains(html, `value="http://10.0.0.7:18090"`) || strings.Contains(html, "192.168.1.93:18090") {
		t.Fatalf("html = %s", html)
	}
}
