package logging

import (
	"testing"
	"time"
)

// Apple allows the iOS app to read free disk space only for use on the device
// (reason E174.1: "may not be sent off-device"). The line still shows on the
// till; the heartbeat and bug reports leave it out.
func TestWarnDiskProblemf_StaysOnAnIPhone(t *testing.T) {
	orig := hostGOOS
	t.Cleanup(func() { hostGOOS = orig; ResetRecent() })
	for goos, leaves := range map[string]int{"ios": 1, "android": 2, "linux": 2} {
		ResetRecent()
		hostGOOS = goos
		L().WarnDiskProblemf("disk.low", "disk almost full: %d MB free", 12)
		L().Warnf("something else")
		all := OpenProblems(time.Now(), 0)
		if len(all) != 2 {
			t.Fatalf("%s: %d problems on the till, want 2", goos, len(all))
		}
		if got := len(MayLeaveDevice(all)); got != leaves {
			t.Errorf("%s: %d lines may leave the device, want %d", goos, got, leaves)
		}
	}
}
