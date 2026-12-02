package pages

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/catalogpull"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7444: the status-bar chip also shows the adoption/handover state of
// the catalogue (copying, waiting, "edit items on this till again", "N items
// not copied"), in front of #7452's conflict pill. A local read, managers and
// admins only; texts are ux.md's.

func seedChipState(t *testing.T, d *common.Deps, kv map[string]string) {
	t.Helper()
	for k, v := range kv {
		if err := d.Settings.Set(context.Background(), k, v); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}
}

func stamp(ago time.Duration) string { return time.Now().UTC().Add(-ago).Format(time.RFC3339) }

func adoptingKV(done, total int) map[string]string {
	return map[string]string{
		"entitlement.catalog_master": "adopting", catalogpull.KeyModeSeen: "adopting",
		catalogpull.KeyAdoptionDone: strconv.Itoa(done), catalogpull.KeyAdoptionTotal: strconv.Itoa(total),
	}
}

// C1: every state next to 0 or 3 conflicts shows exactly the expected pills,
// the state pill first.
func TestCatalogSyncChip_StatesAndConflictCombos(t *testing.T) {
	states := []struct {
		name, text string
		kv         map[string]string
	}{
		{"adopting", "Copying catalog: 100 of 480", adoptingKV(100, 480)},
		{"waiting", "Waiting to copy catalog", func() map[string]string {
			kv := adoptingKV(0, 480)
			kv[catalogpull.KeyAdoptionWait] = "not_found"
			return kv
		}()},
		{"handover", "Edit items on this till again", map[string]string{
			"entitlement.catalog_master": "till", catalogpull.KeyHandoverAt: stamp(time.Hour)}},
		{"refused", "2 items not copied", map[string]string{
			"entitlement.catalog_master": "cloud", catalogpull.KeyAdoptionRefused: "2", catalogpull.KeyAdoptionRefusedAt: stamp(time.Hour)}},
	}
	for _, s := range states {
		for _, conflicts := range []int{0, 3} {
			t.Run(s.name+"/"+strconv.Itoa(conflicts), func(t *testing.T) {
				_, _, d := newFullAuthDeps(t)
				seedChipState(t, d, s.kv)
				if conflicts > 0 {
					seedCatalogConflicts(t, d, conflicts, time.Now())
				}
				got := getCatalogChip(t, d, mgrUser)
				if !strings.Contains(got, s.text) || !strings.Contains(got, `sb-catalog-sync--`+s.name) {
					t.Fatalf("chip lacks %q / state class: %s", s.text, got)
				}
				i, j := strings.Index(got, s.text), strings.Index(got, "3 offline changes replaced")
				if conflicts == 0 && j >= 0 {
					t.Fatalf("a conflict pill appeared with none: %s", got)
				}
				if conflicts > 0 && (j < 0 || i > j) {
					t.Fatalf("want the state pill first and the conflict pill second: %s", got)
				}
				for _, bad := range []string{`role="alert"`, "aria-live", "<dialog", "hx-confirm", "sb-subscription"} {
					if strings.Contains(got, bad) {
						t.Fatalf("chip must not contain %q: %s", bad, got)
					}
				}
				hasX := strings.Contains(got, `data-testid="sb-catalog-sync-dismiss"`)
				if wantX := s.name == "handover" || s.name == "refused"; hasX != wantX {
					t.Fatalf("%s: dismiss button = %v, want %v", s.name, hasX, wantX)
				}
				if !strings.Contains(got, `href="/help/catalog"`) {
					t.Fatalf("no help link: %s", got)
				}
			})
		}
	}
	t.Run("none", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		if got := getCatalogChip(t, d, mgrUser); got != "" {
			t.Fatalf("chip = %q, want empty", got)
		}
	})
}

// C2: progress is never "0 of 0" and never over its total.
func TestCatalogSyncChip_Progress(t *testing.T) {
	for _, c := range []struct {
		done, total int
		want, not   string
	}{
		{0, 0, "Copying catalog to Manage shop", " of "},
		{100, 480, "Copying catalog: 100 of 480", ""},
		{510, 480, "Copying catalog: 480 of 480", "510"},
	} {
		_, _, d := newFullAuthDeps(t)
		seedChipState(t, d, adoptingKV(c.done, c.total))
		got := getCatalogChip(t, d, mgrUser)
		if !strings.Contains(got, c.want) || (c.not != "" && strings.Contains(got, c.not)) {
			t.Fatalf("done %d total %d: chip %q, want %q without %q", c.done, c.total, got, c.want, c.not)
		}
	}
}

// C3: waiting wins over adopting; a stale handover or refused key never shows
// against the wrong cached mode; a replica (no mode_seen) shows nothing.
func TestCatalogSyncChip_PriorityAndStaleKeys(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	kv := adoptingKV(5, 10)
	kv[catalogpull.KeyAdoptionWait] = "adoption_unavailable"
	seedChipState(t, d, kv)
	if got := getCatalogChip(t, d, mgrUser); !strings.Contains(got, "Waiting to copy catalog") || strings.Contains(got, "Copying catalog:") {
		t.Fatalf("waiting/adopting: %s", got)
	}
	for name, kv := range map[string]map[string]string{
		"handover with a cloud cache":           {"entitlement.catalog_master": "cloud", catalogpull.KeyHandoverAt: stamp(time.Hour)},
		"refused with a till cache":             {"entitlement.catalog_master": "till", catalogpull.KeyAdoptionRefused: "2", catalogpull.KeyAdoptionRefusedAt: stamp(time.Hour)},
		"replica: adopting cache, no mode_seen": {"entitlement.catalog_master": "adopting", catalogpull.KeyAdoptionDone: "1", catalogpull.KeyAdoptionTotal: "9"},
	} {
		_, _, d := newFullAuthDeps(t)
		seedChipState(t, d, kv)
		if got := getCatalogChip(t, d, mgrUser); got != "" {
			t.Fatalf("%s: chip = %q, want empty", name, got)
		}
	}
}

func dismissChip(t *testing.T, d *common.Deps, kind, lastAt string) (int, string) {
	t.Helper()
	rec := postForm(catalogChipMux(d), "/api/catalog-sync-chip/dismiss", url.Values{"kind": {kind}, "last_at": {lastAt}}, &mgrUser)
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

// C4: the 7-day window and the stamp-guarded dismiss; a dismiss re-renders
// the whole chip, so the conflict pill stays.
func TestCatalogSyncChip_WindowAndDismiss(t *testing.T) {
	t.Run("window", func(t *testing.T) {
		for ago, want := range map[time.Duration]bool{6 * 24 * time.Hour: true, 8 * 24 * time.Hour: false} {
			_, _, d := newFullAuthDeps(t)
			seedChipState(t, d, map[string]string{"entitlement.catalog_master": "till", catalogpull.KeyHandoverAt: stamp(ago)})
			if got := strings.Contains(getCatalogChip(t, d, mgrUser), "Edit items on this till again"); got != want {
				t.Fatalf("handover %v ago shown = %v, want %v", ago, got, want)
			}
		}
	})
	t.Run("handover dismiss keeps the conflict pill", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		at := stamp(time.Hour)
		seedChipState(t, d, map[string]string{"entitlement.catalog_master": "till", catalogpull.KeyHandoverAt: at})
		seedCatalogConflicts(t, d, 3, time.Now())
		code, body := dismissChip(t, d, "handover", at)
		if code != http.StatusOK || strings.Contains(body, "Edit items on this till again") || !strings.Contains(body, "3 offline changes replaced") {
			t.Fatalf("dismiss = %d %q, want only the conflict pill", code, body)
		}
		if got := getCatalogChip(t, d, mgrUser); strings.Contains(got, "Edit items") {
			t.Fatalf("handover back after dismiss: %s", got)
		}
	})
	t.Run("stale stamp re-renders unchanged", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedChipState(t, d, map[string]string{"entitlement.catalog_master": "till", catalogpull.KeyHandoverAt: stamp(time.Hour)})
		code, body := dismissChip(t, d, "handover", stamp(5*time.Hour))
		if code != http.StatusOK || !strings.Contains(body, "Edit items on this till again") {
			t.Fatalf("stale dismiss = %d %q, want the pill kept", code, body)
		}
	})
	t.Run("refused: dismiss, then a newer refusal shows again", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		at := stamp(2 * time.Hour)
		seedChipState(t, d, map[string]string{"entitlement.catalog_master": "cloud", catalogpull.KeyAdoptionRefused: "2", catalogpull.KeyAdoptionRefusedAt: at})
		if _, body := dismissChip(t, d, "refused", at); strings.Contains(body, "not copied") {
			t.Fatalf("refused still shown after dismiss: %q", body)
		}
		seedChipState(t, d, map[string]string{catalogpull.KeyAdoptionRefused: "4", catalogpull.KeyAdoptionRefusedAt: stamp(time.Minute)})
		if got := getCatalogChip(t, d, mgrUser); !strings.Contains(got, "4 items not copied") {
			t.Fatalf("newer refusal hidden: %q", got)
		}
	})
	t.Run("singular", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedChipState(t, d, map[string]string{"entitlement.catalog_master": "cloud", catalogpull.KeyAdoptionRefused: "1", catalogpull.KeyAdoptionRefusedAt: stamp(time.Hour)})
		if got := getCatalogChip(t, d, mgrUser); !strings.Contains(got, "1 item not copied") {
			t.Fatalf("chip = %q", got)
		}
	})
	t.Run("conflict dismiss keeps the state pill", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedChipState(t, d, adoptingKV(1, 9))
		at := time.Now().UTC().Truncate(time.Second)
		seedCatalogConflicts(t, d, 2, at)
		code, body := dismissChip(t, d, "conflicts", at.Format(time.RFC3339))
		if code != http.StatusOK || strings.Contains(body, "offline change") || !strings.Contains(body, "Copying catalog") {
			t.Fatalf("conflict dismiss = %d %q, want only the state pill", code, body)
		}
	})
}

// C5: a cashier sees nothing and cannot dismiss.
func TestCatalogSyncChip_Cashier(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	seedChipState(t, d, adoptingKV(1, 9))
	if got := getCatalogChip(t, d, cashUser); got != "" {
		t.Fatalf("cashier chip = %q, want empty", got)
	}
	rec := postForm(catalogChipMux(d), "/api/catalog-sync-chip/dismiss", url.Values{"kind": {"handover"}, "last_at": {"x"}}, &cashUser)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier dismiss = %d, want 403", rec.Code)
	}
}
