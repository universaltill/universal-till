package notify

import "sync/atomic"

// The centre is dark by default (setting notifications.enabled, ADR-0193).
// The flag lives in memory so no render queries the database for it.
var (
	centerOn   atomic.Bool
	generation atomic.Uint64
)

// CenterOn reports whether the notification centre is on.
func CenterOn() bool { return centerOn.Load() }

// SetCenterOn turns the centre on or off (boot load, the toggle handler).
func SetCenterOn(on bool) {
	if centerOn.Swap(on) != on {
		Touch()
	}
}

// Generation changes whenever any notification state may have changed; the
// bell uses it to answer an unchanged client with 204.
func Generation() uint64 { return generation.Load() }

// Touch bumps Generation. Every write path calls it.
func Touch() { generation.Add(1) }
