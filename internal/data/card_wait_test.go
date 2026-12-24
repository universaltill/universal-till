package data

import (
	"testing"
	"time"
)

// ut-docs#8740: how long the card machine may wait for the customer.
func TestCardWaitMinutesAndWait(t *testing.T) {
	for _, c := range []struct {
		raw     string
		minutes int
		wait    time.Duration
	}{
		{"", 4, 285 * time.Second},
		{"2", 2, 165 * time.Second},
		{"3", 3, 225 * time.Second},
		{"4", 4, 285 * time.Second},
		{" 3 ", 3, 225 * time.Second},
		{"1", 4, 285 * time.Second},
		{"5", 4, 285 * time.Second},
		{"0", 4, 285 * time.Second},
		{"-2", 4, 285 * time.Second},
		{"2.5", 4, 285 * time.Second},
		{"two", 4, 285 * time.Second},
		{"99999999999999999999", 4, 285 * time.Second},
	} {
		if got := CardWaitMinutes(c.raw); got != c.minutes {
			t.Errorf("CardWaitMinutes(%q) = %d, want %d", c.raw, got, c.minutes)
		}
		if got := CardWait(c.raw); got != c.wait {
			t.Errorf("CardWait(%q) = %v, want %v", c.raw, got, c.wait)
		}
	}
	if CardWaitMinutesDefault != 4 || CardWaitMinutesMin != 2 || CardWaitMinutesMax != 4 {
		t.Fatalf("bounds: min %d max %d default %d", CardWaitMinutesMin, CardWaitMinutesMax, CardWaitMinutesDefault)
	}
	if CardWaitCloseMargin != 45*time.Second {
		t.Fatalf("the closing margin is what keeps a timed-out payment from ending unknown: %v", CardWaitCloseMargin)
	}
}

// The setting is a registry entry: an int in minutes, shop-wide, with the
// same bounds and default the reader uses.
func TestCardWaitRegistryEntry(t *testing.T) {
	s, ok := LookupAgentSetting(CardWaitMinutesKey)
	if !ok {
		t.Fatalf("%s is not in the settings registry", CardWaitMinutesKey)
	}
	if s.Type != SettingTypeInt || s.Min != CardWaitMinutesMin || s.Max != CardWaitMinutesMax || s.Unit != "minutes" || s.Default != "4" {
		t.Fatalf("registry entry: %+v", s)
	}
	if SettingScope(CardWaitMinutesKey) != SettingShopWide {
		t.Fatalf("%s must be shop-wide", CardWaitMinutesKey)
	}
}
