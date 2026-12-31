package pages

import (
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/androidupdate/installgate"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
)

// First Android run, 2026-12-31: an install that takes two seconds ends the app
// before its WebView has written "an update runs" to disk, so the new version
// never said "Updated". The till keeps that note itself.
func TestAndroidUpdateIsSaidAfterTheStart(t *testing.T) {
	h := newPowerHarness(t)
	now := time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)
	oldNow, oldRunning := androidSaidNow, androidSaidRunning
	running := "0.50.0"
	androidSaidNow, androidSaidRunning = func() time.Time { return now }, func() string { return running }
	t.Cleanup(func() {
		androidSaidNow, androidSaidRunning = oldNow, oldRunning
		androidUpdateHold.set(false)
		endTillRestart()
		httpx.SetUpdatedMark("", time.Time{})
	})
	// restart is the app's next start: what was noted is read once.
	restart := func() string {
		endTillRestart()
		httpx.SetUpdatedMark("", time.Time{})
		sayAndroidUpdate(h.d)
		return httpx.UpdatedMark()
	}
	claim := func(want bool) *installgate.Gate {
		t.Helper()
		g := androidShellGate(h.d)
		if g.Claim() != want {
			t.Fatalf("claim: want %v", want)
		}
		return g
	}

	if got := restart(); got != "" {
		t.Fatalf("an ordinary start says %q", got)
	}

	claim(true)
	if got := restart(); got != "" { // Android closed the app, nothing was replaced
		t.Fatalf("the same version says it was updated: %q", got)
	}

	claim(true)
	running = "0.50.1"
	if got := restart(); !strings.HasPrefix(got, "0.50.1@") {
		t.Fatalf("updated, but the page is told %q", got)
	}
	if got := restart(); got != "" {
		t.Fatalf("said again at the next start: %q", got)
	}

	claim(true).Release() // "Cancel" in Android's question, then updated by hand
	running = "0.50.2"
	if got := restart(); got != "" {
		t.Fatalf("a cancelled install is said: %q", got)
	}

	androidUpdateHold.set(true) // "Stop, update later"
	claim(false)
	androidUpdateHold.set(false)
	running = "0.50.3"
	if got := restart(); got != "" {
		t.Fatalf("a stopped install is said: %q", got)
	}

	claim(true)
	running = "0.50.4"
	now = now.Add(31 * time.Minute)
	if got := restart(); got != "" {
		t.Fatalf("said long after: %q", got)
	}
	if v, _, _ := h.d.Settings.Get(t.Context(), data.UpdateAndroidStartedSettingsKey); v != "" {
		t.Fatalf("the note stays: %q", v)
	}
}

// The mark is for the first half hour, not for as long as the app runs.
func TestUpdatedMarkEnds(t *testing.T) {
	t.Cleanup(func() { httpx.SetUpdatedMark("", time.Time{}) })
	httpx.SetUpdatedMark("1.2.3@1", time.Now().Add(-time.Second))
	if got := httpx.UpdatedMark(); got != "" {
		t.Fatalf("still said: %q", got)
	}
}
