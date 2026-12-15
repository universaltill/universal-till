package logging

import (
	"strings"
	"testing"
	"time"
)

func TestRing_EvictsOldestAtEntryCap(t *testing.T) {
	r := newEventRing(5)
	base := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC) // fixed-date:ok far past, no real-clock check
	for i := 0; i < 12; i++ {
		r.add(base.Add(time.Duration(i)*time.Second), Warn, "cloudsync: push failed: %v", "cloudsync: push failed: timeout")
	}
	got := r.snapshot()
	if len(got) != 5 {
		t.Fatalf("kept %d entries, want 5", len(got))
	}
	if got[0].At != base.Add(7*time.Second) || got[4].At != base.Add(11*time.Second) {
		t.Fatalf("eviction kept the wrong window: first=%v last=%v", got[0].At, got[4].At)
	}
}

func TestRing_TextIsBoundedInBytes(t *testing.T) {
	r := newEventRing(ringMaxEntries)
	long := strings.Repeat("x", 5000)
	for i := 0; i < ringMaxEntries*3; i++ {
		r.add(time.Now(), Error, "%s: %s", long+": "+long)
	}
	if n := len(r.snapshot()); n != ringMaxEntries {
		t.Fatalf("entries = %d, want cap %d", n, ringMaxEntries)
	}
	if n := len(r.text()); n > ringMaxBytes {
		t.Fatalf("text is %d bytes, want <= %d", n, ringMaxBytes)
	}
}

func TestRing_IgnoresBelowWarn(t *testing.T) {
	r := newEventRing(5)
	r.add(time.Now(), Info, "cloudsync: ok", "cloudsync: ok")
	r.add(time.Now(), Debug, "cloudsync: ok", "cloudsync: ok")
	if len(r.snapshot()) != 0 {
		t.Fatal("info/debug must not be kept")
	}
}

func TestRing_NeverHoldsFreeText(t *testing.T) {
	r := newEventRing(10)
	msgs := []string{
		"sale 4711 total £12.50 for Flat White x2 customer jane@example.com: timeout",
		"receipt printed for Latte 3.20 GBP failed",
		"cloudsync: push for customer Jane Doe 07700 900123: connection refused",
		"Flat White: cannot read",
		"[Backup] disk full while saving Mocha Special 4.99",
	}
	for _, m := range msgs {
		r.add(time.Now(), Warn, m, m)
	}
	out := r.text()
	for _, bad := range []string{"4711", "12.50", "Flat", "White", "jane", "example", "Latte", "3.20", "Jane", "Doe", "07700", "Mocha", "4.99", "£", "customer", "receipt"} {
		if strings.Contains(out, bad) {
			t.Errorf("ring text leaks %q:\n%s", bad, out)
		}
	}
	for _, want := range []string{"WARN app timeout", "WARN cloudsync refused", "WARN backup disk_full", "WARN app other"} {
		if !strings.Contains(out, want) {
			t.Errorf("ring text missing %q:\n%s", want, out)
		}
	}
}

// A one-word product name before a colon must not become the component: the
// component comes from the source format, not from the formatted text.
func TestRing_ComponentNeverFromArguments(t *testing.T) {
	ResetRing()
	L().Warnf("%s: cannot read the stock row", "Latte")
	L().Warnf("%s: sync failed: timeout", "jane")
	out := RingText()
	if strings.Contains(out, "latte") || strings.Contains(out, "jane") || strings.Contains(out, "Latte") {
		t.Fatalf("argument text reached the ring: %q", out)
	}
	if !strings.Contains(out, "WARN app other") || !strings.Contains(out, "WARN app timeout") {
		t.Fatalf("unexpected ring text: %q", out)
	}
}

func TestRing_FedByLogger(t *testing.T) {
	ResetRing()
	L().Warnf("cloudsync: push for Flat White 3.20: timeout")
	L().Infof("cloudsync: fine")
	out := RingText()
	if !strings.Contains(out, "WARN cloudsync timeout") || strings.Contains(out, "Flat") || strings.Contains(out, "fine") {
		t.Fatalf("unexpected ring text: %q", out)
	}
}
