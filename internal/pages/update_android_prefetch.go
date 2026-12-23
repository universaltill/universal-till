package pages

// Android downloads early too (ut-docs#8493 slice 4). Android cannot install
// by itself, so there is no install window to wait for: the till asks the
// shell to download and verify the APK as soon as a newer release is known,
// and a manager taps once to install. The shell is idempotent (a repeat
// request while a download runs, or after the APK is verified, changes
// nothing), so the only thing to decide here is how often to ask.

import (
	"context"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/logging"
)

// androidPrefetchRetry is how long to wait before asking the shell again for
// the same version. Go cannot see whether the download finished (the shell
// pushes that to the page), so a failed download is retried by asking again.
// Asking is cheap: the shell does nothing if the APK is already verified.
const androidPrefetchRetry = 30 * time.Minute

var androidPrefetchLast struct {
	mu      sync.Mutex
	version string
	at      time.Time
}

// androidPrefetchDue reports whether to ask the shell now, and records the
// ask. It is true for a version not asked for yet, and again once the retry
// time has passed (or the clock went back).
func androidPrefetchDue(version string, now time.Time) bool {
	l := &androidPrefetchLast
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.version == version && !l.at.IsZero() && !now.Before(l.at) && now.Sub(l.at) < androidPrefetchRetry {
		return false
	}
	l.version, l.at = version, now
	return true
}

// androidPrefetchTick asks the Android shell for the update APK at any time
// of day, also during a sale: the download runs in the system's download
// manager and touches neither the basket nor the screen. Nothing is installed.
//
// The same gates as the install path apply: auto-update on, not a replica
// (the caller handles that), not a "dev" build (ut-docs#369), not a store
// build (ADR-0194 §2.3), and a shell answering (the Activity is in front; a
// later tick asks once it is). A shell that is not answering records nothing,
// so the request goes out as soon as one is.
func androidPrefetchTick(ctx context.Context, enabled bool, now time.Time) {
	if !enabled || autoUpdateBuildVersion() == "dev" {
		return
	}
	cached := autoUpdateCurrent()
	if !cached.Available {
		return
	}
	if !buildinfo.CurrentChannel().InAppUpdateAllowed() {
		return
	}
	pf := autoUpdatePrefetcher()
	if pf == nil {
		return
	}
	if !androidPrefetchDue(cached.Latest, now) {
		return
	}
	// The cached status can be a day old by design: confirm before asking.
	if !autoUpdateCheckNow(ctx).Available {
		return
	}
	if err := pf.PrefetchUpdate(); err != nil {
		logging.L().Errorf("auto-update: android prefetch: %v", err)
	}
}
