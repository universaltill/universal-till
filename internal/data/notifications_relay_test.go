package data

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/notify"
)

// ut-docs#7579: the main till's relay set and who counts as a satellite.

func TestRelaySet_CloudRowsOnlyLiveIncludingFutureStart(t *testing.T) {
	r := newNoticeRepo(t)
	ctx := context.Background()
	now := time.Now().UTC()
	mk := func(id, sev string, startsIn, expiresIn time.Duration) CloudNotice {
		n := nrow(id, 1, sev)
		n.StartsAt, n.ExpiresAt, n.CreatedAt = now.Add(startsIn), now.Add(expiresIn), now.Add(-time.Hour)
		return n
	}
	// Mirror itself refuses an already-expired row, so an expired one is
	// planted through a live row whose clock then passes.
	if err := r.Mirror(ctx, []CloudNotice{
		mk("info1", "info", -time.Hour, 24*time.Hour),
		mk("crit1", "critical", -time.Hour, 24*time.Hour),
		mk("future1", "important", 2*time.Hour, 24*time.Hour),
		mk("soon-expired", "info", -time.Hour, time.Minute),
	}, now); err != nil {
		t.Fatal(err)
	}
	// A local-source row must never be relayed.
	if _, _, err := r.Upsert(ctx, notify.Record{Kind: "update_available", Key: "k", Source: notify.SourceUpdate,
		Severity: notify.SevInfo, ParamsJSON: "{}", Permission: "settings.manage", ExpiresAt: now.Add(24 * time.Hour)},
		notify.DefaultLimits(), now); err != nil {
		t.Fatal(err)
	}
	got, err := r.RelaySet(ctx, now.Add(2*time.Minute), 20)
	if err != nil {
		t.Fatal(err)
	}
	if want := "crit1,future1,info1"; ids(got) != want {
		t.Fatalf("RelaySet = %q, want %q", ids(got), want)
	}
	lim, _ := r.RelaySet(ctx, now, 2)
	if len(lim) != 2 {
		t.Fatalf("limit not honoured: %d", len(lim))
	}
}

func TestRelaysCloudNotices(t *testing.T) {
	cases := []struct {
		primary, role string
		want          bool
	}{
		{"https://main.lan:8080", TillRoleSatellite, true},
		{"https://main.lan:8080", TillRoleAdditional, false},
		{"", TillRoleSatellite, false},
		{"  ", TillRoleSatellite, false},
		{"https://main.lan:8080", "", false},
	}
	for _, c := range cases {
		if got := RelaysCloudNotices(c.primary, c.role); got != c.want {
			t.Errorf("RelaysCloudNotices(%q,%q)=%v want %v", c.primary, c.role, got, c.want)
		}
	}
}
