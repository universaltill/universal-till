package handover

import (
	"strings"
	"testing"
)

func TestDecide(t *testing.T) {
	d := Designation{MainDeviceID: "dev-b", LANAddress: "192.168.1.20:8080", LinkVersion: 7}
	tests := []struct {
		name string
		self Self
		d    Designation
		want Action
	}{
		{"flag off does nothing", Self{DeviceID: "dev-a", PrimaryAddr: "192.168.1.10:8080"}, d, ActionNone},
		{"no designation does nothing", Self{Enabled: true, DeviceID: "dev-a"}, Designation{}, ActionNone},
		{"designated replica becomes main", Self{Enabled: true, DeviceID: "dev-b", PrimaryAddr: "192.168.1.10:8080"}, d, ActionBecomeMain},
		{"designated main stays", Self{Enabled: true, DeviceID: "dev-b", IsMain: true}, d, ActionNone},
		{"old main demotes and follows", Self{Enabled: true, DeviceID: "dev-m", IsMain: true}, d, ActionDemote},
		{"old main with no address waits", Self{Enabled: true, DeviceID: "dev-m", IsMain: true}, Designation{MainDeviceID: "dev-b"}, ActionWait},
		{"additional till follows", Self{Enabled: true, DeviceID: "dev-a", PrimaryAddr: "192.168.1.10:8080"}, d, ActionFollow},
		{"already pointing at it", Self{Enabled: true, DeviceID: "dev-a", PrimaryAddr: "192.168.1.20:8080"}, d, ActionNone},
		{"already followed this main", Self{Enabled: true, DeviceID: "dev-a", PrimaryAddr: "192.168.1.99:1", FollowedDeviceID: "dev-b"}, d, ActionNone},
		{"follower with no address waits", Self{Enabled: true, DeviceID: "dev-a", PrimaryAddr: "192.168.1.10:8080"}, Designation{MainDeviceID: "dev-b"}, ActionWait},
		{"a till with no device id never acts", Self{Enabled: true, PrimaryAddr: "192.168.1.10:8080"}, d, ActionNone},
	}
	for _, tc := range tests {
		if got := Decide(tc.self, tc.d); got != tc.want {
			t.Errorf("%s: Decide = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestParseWire(t *testing.T) {
	good, ok := ParseWire(WireMainTill{DeviceID: " dev-b ", LANAddress: "192.168.1.20:8080"}, 9)
	if !ok || good.MainDeviceID != "dev-b" || good.LANAddress != "192.168.1.20:8080" || good.LinkVersion != 9 {
		t.Fatalf("good = %+v ok=%v", good, ok)
	}
	if d, ok := ParseWire(WireMainTill{DeviceID: "dev-b"}, 1); !ok || d.LANAddress != "" {
		t.Fatalf("a missing address is a designation without an address: %+v %v", d, ok)
	}
	for _, bad := range []WireMainTill{
		{},
		{DeviceID: "a\nb"},
		{DeviceID: strings.Repeat("x", 201)},
		{DeviceID: "dev-b", LANAddress: "printer.local:80"},
		{DeviceID: "dev-b", LANAddress: "0.0.0.0:80"},
		{DeviceID: "dev-b", LANAddress: "224.0.0.1:80"},
		{DeviceID: "dev-b", LANAddress: "192.168.1.20:0"},
	} {
		if d, ok := ParseWire(bad, 1); ok && (d.LANAddress != "" || bad.DeviceID == "") {
			t.Errorf("accepted %+v -> %+v", bad, d)
		}
	}
	if _, ok := ParseWire(WireMainTill{DeviceID: "dev-b", LANAddress: "x"}, 1); ok {
		t.Error("an address that is not ip:port must make the whole block unusable")
	}
}

func TestProofBindsEveryField(t *testing.T) {
	key := []byte("shop-key-shop-key-shop-key-shop-")
	base := FollowerProof(key, "till-1", "nm", "nf", "192.168.1.20:8080")
	if base == "" || !VerifyFollower(key, base, "till-1", "nm", "nf", "192.168.1.20:8080") {
		t.Fatal("own proof must verify")
	}
	for _, c := range [][4]string{{"till-2", "nm", "nf", "192.168.1.20:8080"}, {"till-1", "x", "nf", "192.168.1.20:8080"}, {"till-1", "nm", "x", "192.168.1.20:8080"}, {"till-1", "nm", "nf", "192.168.1.21:8080"}} {
		if VerifyFollower(key, base, c[0], c[1], c[2], c[3]) {
			t.Errorf("proof verified for changed fields %v", c)
		}
	}
	if VerifyFollower([]byte("another-key-another-key-another-"), base, "till-1", "nm", "nf", "192.168.1.20:8080") {
		t.Error("proof verified under another key")
	}
	if VerifyFollower(key, "", "till-1", "nm", "nf", "h") || VerifyFollower(nil, base, "till-1", "nm", "nf", "h") {
		t.Error("empty proof or empty key must never verify")
	}
	// The main's answer is not the follower's proof and vice versa.
	m := MainProof(key, "till-1", "nm", "nf", "192.168.1.20:8080")
	if m == base || !VerifyMain(key, m, "till-1", "nm", "nf", "192.168.1.20:8080") || VerifyMain(key, base, "till-1", "nm", "nf", "192.168.1.20:8080") {
		t.Fatal("the two directions must be domain-separated")
	}
}
