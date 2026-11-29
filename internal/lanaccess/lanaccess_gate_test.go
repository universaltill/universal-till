package lanaccess

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/lanandroid"
)

// ADR-0228 Decision 2: the Android policy is its own function. A pairing
// window and the desktop policy never open it.
func androidGate(t *testing.T, remote string, androidOK bool, window bool) (served bool) {
	t.Helper()
	lanandroid.SetEnabled(true)
	t.Cleanup(func() {
		lanandroid.SetEnabled(false)
		SetPolicy(nil)
		SetAndroidPolicy(nil)
		CloseWindow()
	})
	SetPolicy(func() bool { return true }) // the desktop policy must be ignored
	SetAndroidPolicy(func() bool { return androidOK })
	CloseWindow()
	if window {
		OpenWindow(time.Minute)
	}
	closed := false
	ln := &fakeLn{conns: make(chan net.Conn, 2)}
	ln.conns <- fakeConn{remote: stringAddr(remote), closed: &closed}
	ln.conns <- fakeConn{remote: stringAddr("127.0.0.1:1"), closed: new(bool)}
	g := Wrap(ln)
	c, err := g.Accept()
	if err != nil {
		t.Fatal(err)
	}
	// Accept returns the first conn that was let through: the LAN one, or
	// (when it was refused) the loopback one.
	return c.RemoteAddr().String() == remote && !closed
}

func TestAndroidGate_OffRefusesEvenWithWindowAndDesktopPolicy(t *testing.T) {
	if androidGate(t, "192.168.1.20:4000", false, true) {
		t.Fatal("OFF must refuse a private LAN peer even with a pairing window open")
	}
}

func TestAndroidGate_OnServesPrivateSource(t *testing.T) {
	if !androidGate(t, "192.168.1.20:4000", true, false) {
		t.Fatal("ON must serve a private-range peer")
	}
}

func TestAndroidGate_OnRefusesPublicSource(t *testing.T) {
	for _, a := range []string{"203.0.113.9:4000", "8.8.8.8:1", "100.64.0.5:1", "[2001:db8::1]:1"} {
		if androidGate(t, a, true, false) {
			t.Fatalf("a public or mobile-data source %s must be refused even when ON", a)
		}
	}
}

func TestAndroidGate_NoAndroidPolicyInstalledIsClosed(t *testing.T) {
	lanandroid.SetEnabled(true)
	t.Cleanup(func() { lanandroid.SetEnabled(false); SetPolicy(nil) })
	SetAndroidPolicy(nil)
	SetPolicy(func() bool { return true })
	if AndroidAllowed() {
		t.Fatal("no Android policy means closed")
	}
}

// Android 11+ denies interface enumeration. The till's own LAN address is
// then NOT local (fail closed), and the WebView uses 127.0.0.1 anyway.
func TestIsLocal_EnumerationDeniedOwnLANAddressIsNotLocal(t *testing.T) {
	prev := interfaceAddrs
	interfaceAddrs = func() ([]net.Addr, error) { return nil, errors.New("netlink denied") }
	t.Cleanup(func() { interfaceAddrs = prev })
	if IsLocal(stringAddr("192.168.1.20:5000")) {
		t.Fatal("with enumeration denied the LAN address must not count as local")
	}
	if !IsLocal(stringAddr("127.0.0.1:5000")) {
		t.Fatal("loopback is always local")
	}
}
