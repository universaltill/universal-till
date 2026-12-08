package noticeread

import (
	"reflect"
	"testing"
	"time"
)

// Cadence of the "notice read" screen (legal s.6, ut-docs#7716): prompt 1
// first due, prompt 2 at >= 24h after prompt 1 was postponed, prompt 3 at
// >= 7d after prompt 2 was postponed, then only the quiet chip.

var mgr = Flags{Manager: true, Main: true}

func t0() time.Time { return time.Date(2031, 3, 4, 10, 0, 0, 0, time.UTC) } // fixed-date:ok pure arithmetic, no clock read

func fresh() State { return State{PromptFor: Pair()} }

func TestDue_FreshManagerGetsPrompt(t *testing.T) {
	d := Due(fresh(), t0(), mgr)
	if !d.Prompt || !d.Chip || d.Banner {
		t.Errorf("fresh = %+v, want Prompt+Chip, no Banner", d)
	}
}

func TestDue_PostponeCadence(t *testing.T) {
	now := t0()
	s := fresh()
	s = s.Apply(Postpone(s, now)) // prompt 1 postponed
	if s.PostponedCount != 1 || !s.PostponedUntil.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("after 1st postpone: count=%d until=%v, want 1 / +24h", s.PostponedCount, s.PostponedUntil)
	}
	if Due(s, now.Add(23*time.Hour+59*time.Minute), mgr).Prompt {
		t.Error("prompt 2 due at +23h59m")
	}
	if d := Due(s, now.Add(23*time.Hour+59*time.Minute), mgr); !d.Banner || !d.Chip {
		t.Errorf("between prompts = %+v, want Banner+Chip", d)
	}
	if !Due(s, now.Add(24*time.Hour), mgr).Prompt {
		t.Error("prompt 2 not due at +24h")
	}
	t1 := now.Add(24 * time.Hour)
	s.LastPromptAt = t1
	s = s.Apply(Postpone(s, t1)) // prompt 2 postponed
	if s.PostponedCount != 2 || !s.PostponedUntil.Equal(t1.Add(7*24*time.Hour)) {
		t.Fatalf("after 2nd postpone: count=%d until=%v, want 2 / +7d", s.PostponedCount, s.PostponedUntil)
	}
	if Due(s, t1.Add(6*24*time.Hour+23*time.Hour), mgr).Prompt {
		t.Error("prompt 3 due at +6d23h")
	}
	if !Due(s, t1.Add(7*24*time.Hour), mgr).Prompt {
		t.Error("prompt 3 not due at +7d")
	}
	t2 := t1.Add(7 * 24 * time.Hour)
	s = s.Apply(Postpone(s, t2)) // prompt 3 postponed
	if s.PostponedCount != 3 || !s.PostponedUntil.IsZero() {
		t.Fatalf("after 3rd postpone: count=%d until=%v, want 3 / empty", s.PostponedCount, s.PostponedUntil)
	}
	for _, later := range []time.Duration{0, time.Hour, 24 * time.Hour, 400 * 24 * time.Hour} {
		d := Due(s, t2.Add(later), mgr)
		if d.Prompt || d.Banner || !d.Chip {
			t.Errorf("after 3 at +%v = %+v, want only Chip", later, d)
		}
	}
}

func TestDue_OnePromptPerCalendarDay(t *testing.T) {
	s := fresh()
	s.LastPromptAt = time.Date(2031, 3, 4, 23, 50, 0, 0, time.UTC)         // fixed-date:ok pure arithmetic
	if Due(s, time.Date(2031, 3, 4, 23, 55, 0, 0, time.UTC), mgr).Prompt { // fixed-date:ok pure arithmetic
		t.Error("second full prompt on the same day")
	}
	if !Due(s, time.Date(2031, 3, 5, 0, 10, 0, 0, time.UTC), mgr).Prompt { // fixed-date:ok pure arithmetic
		t.Error("00:10 next day is a new calendar day")
	}
}

func TestDue_ShownThreeTimesStops(t *testing.T) {
	s := fresh()
	s.ShownCount = 3
	if d := Due(s, t0(), mgr); d.Prompt || !d.Chip {
		t.Errorf("shown 3 times = %+v, want only Chip", d)
	}
}

func TestDue_NeverForCashierJoinedOrDemo(t *testing.T) {
	for name, f := range map[string]Flags{
		"cashier": {Manager: false, Main: true},
		"joined":  {Manager: true, Main: false},
		"demo":    {Manager: true, Main: true, Demo: true},
	} {
		if d := Due(fresh(), t0(), f); d.Prompt || d.Banner {
			t.Errorf("%s = %+v, want no Prompt and no Banner", name, d)
		}
	}
	// a joined manager may still reach the screen through the chip
	if !Due(fresh(), t0(), Flags{Manager: true}).Chip {
		t.Error("joined manager: no chip")
	}
	if Due(fresh(), t0(), Flags{Main: true}).Chip {
		t.Error("cashier sees the chip")
	}
}

func TestDue_ReceiptAndVersionReset(t *testing.T) {
	s := fresh()
	s.ReadCheckinVersion, s.ReadDetailsVersion, s.ReadAt = CheckinVersion, DetailsVersion, "2031-03-01T00:00:00Z" // fixed-date:ok stored string
	if d := Due(s, t0(), mgr); d != (Decision{}) {
		t.Errorf("receipt for the current pair = %+v, want nothing due", d)
	}
	// receipt for an older pair: due again, counters reset, changed=true
	s.ReadCheckinVersion = "checkin-notice-v3"
	s.PromptFor = "checkin-notice-v3|" + DetailsVersion
	s.ShownCount, s.PostponedCount = 3, 3
	d := Due(s, t0(), mgr)
	if !d.Prompt || !d.Changed {
		t.Errorf("older receipt = %+v, want Prompt+Changed", d)
	}
	if n := s.Normalized(); n.ShownCount != 0 || n.PostponedCount != 0 || n.PromptFor != Pair() {
		t.Errorf("normalized = %+v, want counters 0 and prompt_for %q", n, Pair())
	}
}

func TestBlock_ExactlySevenKeysNoWho(t *testing.T) {
	s := State{ReadCheckinVersion: CheckinVersion, ReadDetailsVersion: DetailsVersion, ReadScreenVersion: ScreenVersion,
		Locale: "en", ReadAt: "2031-03-04T10:00:00Z", Surface: SurfaceUpdatePrompt, ReadBy: "u-42"} // fixed-date:ok stored string
	want := map[string]any{
		"checkin_notice_version":      "checkin-notice-v4",
		"shop_details_notice_version": "shop-details-notice-v1",
		"screen_text_version":         "notice-read-v1",
		"locale":                      "en",
		"read_at":                     "2031-03-04T10:00:00Z", // fixed-date:ok stored string
		"surface":                     "update_prompt",
		"actor_role":                  "manager",
	}
	if got := s.Block(); !reflect.DeepEqual(got, want) {
		t.Errorf("block = %#v, want %#v", got, want)
	}
	s.Surface, s.ReadBy = SurfaceWizard, "setup"
	if got := s.Block()["actor_role"]; got != "setup" {
		t.Errorf("wizard actor_role = %v, want setup", got)
	}
	if (State{}).Block() != nil {
		t.Error("no receipt must give no block")
	}
}

func TestPostponeUntilValues(t *testing.T) {
	n := t0()
	for count, want := range map[int]time.Time{1: n.Add(24 * time.Hour), 2: n.Add(7 * 24 * time.Hour), 3: {}} {
		if got := PostponedUntilFor(count, n); !got.Equal(want) {
			t.Errorf("count %d: until %v, want %v", count, got, want)
		}
	}
}

// F5 (review 2026-12-04): an ignored prompt comes back only after the same
// gaps as a postponed one, measured from the previous prompt: >= 24h after
// prompt 1, >= 7d after prompt 2, then the quiet item only.
func TestShown_IgnoredPromptCadenceFromPreviousPrompt(t *testing.T) {
	now := t0() // 2031-03-04 10:00 UTC
	s := fresh()
	s = s.Apply(Shown(s, now, true)) // prompt 1
	if s.ShownCount != 1 || !s.PostponedUntil.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("after prompt 1: shown=%d until=%v, want 1 / +24h", s.ShownCount, s.PostponedUntil)
	}
	// Next calendar day, 20 minutes after midnight, 14h20m later: not 24h.
	early := time.Date(2031, 3, 5, 0, 20, 0, 0, time.UTC) // fixed-date:ok pure arithmetic
	if Due(s, early, mgr).Prompt {
		t.Error("prompt 2 due 14h20m after prompt 1 (next calendar day only)")
	}
	if !Due(s, now.Add(24*time.Hour), mgr).Prompt {
		t.Error("prompt 2 not due 24h after prompt 1")
	}
	t1 := now.Add(24 * time.Hour)
	s = s.Apply(Shown(s, t1, true)) // prompt 2
	if s.ShownCount != 2 || !s.PostponedUntil.Equal(t1.Add(7*24*time.Hour)) {
		t.Fatalf("after prompt 2: shown=%d until=%v, want 2 / +7d", s.ShownCount, s.PostponedUntil)
	}
	if Due(s, t1.Add(6*24*time.Hour+23*time.Hour), mgr).Prompt {
		t.Error("prompt 3 due at +6d23h")
	}
	t2 := t1.Add(7 * 24 * time.Hour)
	if !Due(s, t2, mgr).Prompt {
		t.Error("prompt 3 not due at +7d")
	}
	s = s.Apply(Shown(s, t2, true)) // prompt 3
	if d := Due(s, t2.Add(30*24*time.Hour), mgr); d.Prompt || !d.Chip {
		t.Errorf("after prompt 3 = %+v, want the quiet item only", d)
	}
}

// A reload (or back/forward) of /notice-read?prompt=1 inside the gap does not
// burn one of the three prompts.
func TestShown_ReloadDoesNotBurnACount(t *testing.T) {
	now := t0()
	s := fresh()
	s = s.Apply(Shown(s, now, true))
	for _, d := range []time.Duration{time.Second, time.Minute, 5 * time.Hour} {
		s = s.Apply(Shown(s, now.Add(d), true))
	}
	if s.ShownCount != 1 || !s.LastPromptAt.Equal(now) || !s.PostponedUntil.Equal(now.Add(24*time.Hour)) {
		t.Errorf("after reloads: shown=%d last=%v until=%v, want 1 / first showing / +24h", s.ShownCount, s.LastPromptAt, s.PostponedUntil)
	}
}

// F4 (review 2026-12-04): a new notice version restarts the cadence in the
// STORED settings, not only in memory: Shown, Postpone and Receipt write
// every counter key explicitly.
func TestNewVersionResetsStoredCounters(t *testing.T) {
	now := t0()
	old := State{
		PromptFor: "checkin-notice-v3/shop-details-notice-v1", ShownCount: 3, PostponedCount: 3,
		LastPostponedAt: now.Add(-48 * time.Hour), LastPromptAt: now.Add(-48 * time.Hour),
		PostponedUntil: now.Add(-24 * time.Hour), FirstShownAt: fmtTime(now.Add(-90 * 24 * time.Hour)),
	}
	for name, kv := range map[string]map[string]string{
		"shown":    Shown(old, now, false),
		"postpone": Postpone(old, now),
		"receipt":  Receipt(old, ReadInput{Now: now, Surface: SurfaceSettings, By: "u1"}),
	} {
		stored := old.Apply(kv)
		if stored.PromptFor != Pair() {
			t.Errorf("%s: prompt_for = %q", name, stored.PromptFor)
		}
		// The next load must see a fresh cadence for the new pair.
		wantPostponed := 0
		if name == "postpone" {
			wantPostponed = 1
		}
		if stored.PostponedCount != wantPostponed {
			t.Errorf("%s: stored postponed_count = %d, want %d", name, stored.PostponedCount, wantPostponed)
		}
		if name != "postpone" && (!stored.PostponedUntil.IsZero() || !stored.LastPostponedAt.IsZero()) {
			t.Errorf("%s: stale postponement kept: %v %v", name, stored.PostponedUntil, stored.LastPostponedAt)
		}
		if name == "shown" && (stored.ShownCount != 0 || !stored.LastPromptAt.IsZero()) {
			t.Errorf("shown: stale counters kept: %d %v", stored.ShownCount, stored.LastPromptAt)
		}
	}
	// Store round trip: raw stored values, no in-memory Normalized help.
	kv := old.KV()
	for k, v := range Shown(old, now, true) {
		kv[k] = v
	}
	got := fromGetter(func(k string) string { return kv[k] })
	if got.PromptFor != Pair() || got.PostponedCount != 0 || got.ShownCount != 1 || !got.LastPostponedAt.IsZero() {
		t.Errorf("round trip = %+v", got)
	}
}
