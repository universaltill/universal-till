package androidupdate

import "sync/atomic"

// InstallGate is the till's answer to the Android shell: may the app be replaced
// now? The download takes minutes and the till sells meanwhile, so the shell asks
// right before it commits.
type InstallGate struct {
	Claim   func() bool   // idle; from now on no new sale starts
	Release func()        // the install did not happen
	Newest  func() string // newest known version, "" when unknown
}

var gate atomic.Pointer[InstallGate]

func SetInstallGate(g *InstallGate) { gate.Store(g) }

// ClaimInstall is false while the till is busy, and before it is up.
func ClaimInstall() bool {
	g := gate.Load()
	return g != nil && g.Claim()
}

func ReleaseInstall() {
	if g := gate.Load(); g != nil {
		g.Release()
	}
}

func NewestVersion() string {
	if g := gate.Load(); g != nil {
		return g.Newest()
	}
	return ""
}
