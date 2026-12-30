//go:build !armv7smoke

package mobile

import (
	"testing"
	"time"
)

// The longer limit of ready_timeout_armv7smoke.go must never reach the app.
func TestReadyTimeout_TheAppWaits30Seconds(t *testing.T) {
	if readyTimeout != 30*time.Second {
		t.Fatalf("readyTimeout = %s, want 30s in a build without the armv7smoke tag", readyTimeout)
	}
}
