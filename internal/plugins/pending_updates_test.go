package plugins

import (
	"regexp"
	"testing"
)

// restorePendingUpdates keeps this process-global out of every other test in
// the package.
func restorePendingUpdates(t *testing.T) {
	t.Helper()
	before := CurrentPendingUpdates()
	t.Cleanup(func() { PublishPendingUpdates(before) })
}

// TestSetPendingUpdatesClampsLanguagePendingAtZeroCount pins down the
// invariant PublishPendingUpdates must keep: LanguagePending can never be
// true while Count is 0 — a "language pack update available" chip with
// nothing actually pending would be a lie a merchant can never resolve by
// tapping it (ut-docs#2299).
func TestPublishPendingUpdatesClampsLanguagePendingAtZeroCount(t *testing.T) {
	restorePendingUpdates(t)

	PublishPendingUpdates(PendingUpdateStatus{Count: 0, LanguagePending: true})
	if got := CurrentPendingUpdates(); got.Count != 0 || got.LanguagePending {
		t.Fatalf("status = %+v, want {0 false} — languagePending must clamp to false at count 0", got)
	}

	PublishPendingUpdates(PendingUpdateStatus{Count: -1, LanguagePending: true})
	if got := CurrentPendingUpdates(); got.Count != 0 || got.LanguagePending {
		t.Fatalf("status = %+v, want {0 false} — a negative count clamp must also clear languagePending", got)
	}
}

func TestPendingSetKey_StableUnderOrderAndChangesWithVersion(t *testing.T) {
	a := PendingSetKey([]string{"x@1.0.0", "y@2.0.0"})
	if b := PendingSetKey([]string{"y@2.0.0", "x@1.0.0"}); a != b {
		t.Fatalf("order must not matter: %q vs %q", a, b)
	}
	if c := PendingSetKey([]string{"x@1.1.0", "y@2.0.0"}); a == c {
		t.Fatal("a new available version must change the key")
	}
	if len(a) > 64 || a[0] != 'p' || !regexp.MustCompile(`^[a-z0-9]+$`).MatchString(a) {
		t.Fatalf("key %q must be lowercase alphanumerics, <= 64", a)
	}
}

func TestPublishPendingUpdates_ObserverOnlyOnChange(t *testing.T) {
	restorePendingUpdates(t)
	var calls []PendingUpdateStatus
	SetPendingUpdatesObserver(func(s PendingUpdateStatus) { calls = append(calls, s) })
	t.Cleanup(func() { SetPendingUpdatesObserver(nil) })

	s := PendingUpdateStatus{Count: 2, Key: "pa"}
	PublishPendingUpdates(PendingUpdateStatus{Count: 5, Key: "pzz"}) // establish a known previous value
	n0 := len(calls)
	PublishPendingUpdates(s)
	PublishPendingUpdates(s)
	if got := len(calls) - n0; got != 1 {
		t.Fatalf("same status twice = %d observer calls, want 1", got)
	}
	PublishPendingUpdates(PendingUpdateStatus{Count: 2, Key: "pb"})
	if got := len(calls) - n0; got != 2 {
		t.Fatalf("key change: %d calls, want 2", got)
	}
	PublishPendingUpdates(PendingUpdateStatus{})
	if got := len(calls) - n0; got != 3 {
		t.Fatalf("count to zero: %d calls, want 3", got)
	}
}

func TestPendingUpdatesKnown_FalseBeforeFirstPublish(t *testing.T) {
	restorePendingUpdates(t)
	ResetPendingUpdatesForTest()
	t.Cleanup(ResetPendingUpdatesForTest)
	if PendingUpdatesKnown() {
		t.Fatal("no publish yet: must be unknown")
	}
	PublishPendingUpdates(PendingUpdateStatus{})
	if !PendingUpdatesKnown() {
		t.Fatal("after a publish it must be known")
	}
}
