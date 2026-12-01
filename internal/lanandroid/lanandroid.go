// Package lanandroid holds the Android-only rules for whether the embedded
// till server may answer the shop network (ADR-0228, ut-docs#7327).
//
// The owner setting "Allow other tills on this network" (lan.access) is
// default OFF on Android and is enforced twice: by the bind address (OFF
// binds 127.0.0.1) and by the connection gate. ON needs a marker file in the
// data directory AND the database value "on"; any disagreement is OFF, so a
// crash between the two writes, a restored database or a stale marker never
// opens the port. Everything here fails closed.
package lanandroid

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/paths"
)

// MarkerName is the file, in the till's data directory, whose presence (with
// this exact content) is the half of "ON" that mobile.Start can read before
// the database is open.
const MarkerName = "lan-server-on"

const markerContent = "on"

// MigratedName is the device-side record that the one-time upgrade decision
// (ADR-0228 Decision 5) already ran on this tablet. The database also records
// it, but a restored backup from an older build carries no such row; this file
// survives a restore, so a restore can never replay the migration and turn an
// OFF tablet ON.
const MigratedName = "lan-server-migrated"

// Setting values on Android. There is no "auto" (ADR-0228 Decision 1).
const (
	ModeOn  = "on"
	ModeOff = "off"
)

var (
	enabled   atomic.Bool // this process is the Android embedded server
	boundOpen atomic.Bool // the listener was bound on all interfaces
	dbValue   atomic.Pointer[func() string]
)

// SetEnabled marks this process as the Android embedded server. mobile.Start
// calls it; every other platform never does, so nothing here changes them.
func SetEnabled(on bool) { enabled.Store(on) }

// Enabled reports whether the Android rules apply.
func Enabled() bool { return enabled.Load() }

// SetBoundOpen records whether the server was bound on all interfaces.
func SetBoundOpen(open bool) { boundOpen.Store(open) }

// BoundOpen reports whether the server listens on all interfaces.
func BoundOpen() bool { return boundOpen.Load() }

// SetDBValue registers the reader of the database value (already mapped
// through Mode). Until it is set, Effective is OFF.
func SetDBValue(f func() string) {
	if f == nil {
		dbValue.Store(nil)
		return
	}
	dbValue.Store(&f)
}

// MarkerOn reports whether the marker says ON. Absent, unreadable or any
// other content is OFF.
func MarkerOn(dir string) bool {
	p := filepath.Join(dir, MarkerName)
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(b)) == markerContent
}

// SetMarker writes (on) or removes (off) the marker, creating dir first.
func SetMarker(dir string, on bool) error {
	p := filepath.Join(dir, MarkerName)
	if !on {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(markerContent+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Mode reads a stored lan.access value the Android way: only an explicit
// "on" read without error is on. A stored "auto", a missing value, junk and a
// read error are all "off" (the desktop reader defaults a missing value to
// "auto"; Android must not share that default).
func Mode(raw string, ok bool, err error) string {
	if err != nil || !ok || raw != ModeOn {
		return ModeOff
	}
	return ModeOn
}

// Effective is the one answer to "is the LAN server on": the marker in dir
// AND the database value both say on.
func Effective(dir string, db func() string) bool {
	if db == nil {
		return false
	}
	return MarkerOn(dir) && db() == ModeOn
}

// EffectiveNow is Effective for this process: the data directory and the
// registered database reader. OFF when the Android rules are not enabled or
// no reader is registered.
func EffectiveNow() bool {
	// ADR-0235: the on-reader app has no LAN role; no marker or database value
	// can turn it on.
	if buildinfo.OnReaderApp() || !Enabled() {
		return false
	}
	f := dbValue.Load()
	if f == nil {
		return false
	}
	return Effective(paths.DataDir(), *f)
}

var privateNets = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16"} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

// PrivateSource reports whether a peer is on a private or link-local IPv4
// range (10/8, 172.16/12, 192.168/16, 169.254/16). 0.0.0.0 also binds a
// tablet's mobile-data, hotspot and VPN interfaces; those sources are refused
// before a byte is read. IPv6 and anything unparseable is refused.
func PrivateSource(a net.Addr) bool {
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		host = a.String()
	}
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	for _, n := range privateNets {
		if n.Contains(ip4) {
			return true
		}
	}
	return false
}

// MigratedDone reports whether the device-side migration record exists.
func MigratedDone(dir string) bool {
	st, err := os.Lstat(filepath.Join(dir, MigratedName))
	return err == nil && st.Mode().IsRegular()
}

// SetMigrated writes the device-side migration record, creating dir first.
func SetMigrated(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	p := filepath.Join(dir, MigratedName)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte("1\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
