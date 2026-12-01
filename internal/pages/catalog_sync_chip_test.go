package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7452: the status-bar chip "N offline changes replaced" — a local
// read, managers/admins only, hidden after 7 days or when dismissed.

func seedCatalogConflicts(t *testing.T, d *common.Deps, n int, at time.Time) {
	t.Helper()
	ctx := context.Background()
	tx, err := d.Db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := data.NewSettingsRepo(d.Db).AddCatalogConflictsTx(ctx, tx, n, at); err != nil {
		_ = tx.Rollback()
		t.Fatalf("seed conflicts: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func catalogChipMux(d *common.Deps) *http.ServeMux {
	mux := http.NewServeMux()
	registerCatalogSyncChip(mux, d)
	return mux
}

func getCatalogChip(t *testing.T, d *common.Deps, u auth.User) string {
	t.Helper()
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/catalog-sync-chip", nil), u)
	rec := httptest.NewRecorder()
	catalogChipMux(d).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/catalog-sync-chip = %d", rec.Code)
	}
	return strings.TrimSpace(rec.Body.String())
}

func TestCatalogSyncChip(t *testing.T) {
	t.Run("count 0: empty", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		if got := getCatalogChip(t, d, mgrUser); got != "" {
			t.Fatalf("chip = %q, want empty", got)
		}
	})
	t.Run("count 1: singular, a11y and link", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedCatalogConflicts(t, d, 1, time.Now())
		got := getCatalogChip(t, d, mgrUser)
		for _, want := range []string{
			`data-testid="sb-catalog-conflicts"`,
			"1 offline change replaced",
			`href="/help/catalog"`,
			`aria-hidden="true">⚠`,
			`hx-post="/api/catalog-sync-chip/dismiss"`,
			`aria-label="Hide this notice"`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("chip lacks %q: %s", want, got)
			}
		}
		for _, bad := range []string{`role="alert"`, "hx-confirm", "sb-subscription"} {
			if strings.Contains(got, bad) {
				t.Errorf("chip must not contain %q: %s", bad, got)
			}
		}
	})
	t.Run("count 5: plural", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedCatalogConflicts(t, d, 5, time.Now())
		if got := getCatalogChip(t, d, mgrUser); !strings.Contains(got, "5 offline changes replaced") {
			t.Fatalf("chip = %q", got)
		}
	})
	t.Run("older than 7 days: empty", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedCatalogConflicts(t, d, 2, time.Now().Add(-8*24*time.Hour))
		if got := getCatalogChip(t, d, mgrUser); got != "" {
			t.Fatalf("chip = %q, want empty after the 7-day window", got)
		}
	})
	t.Run("6 days old: still shown", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedCatalogConflicts(t, d, 2, time.Now().Add(-6*24*time.Hour))
		if got := getCatalogChip(t, d, mgrUser); !strings.Contains(got, "2 offline changes replaced") {
			t.Fatalf("chip = %q", got)
		}
	})
	t.Run("cashier: empty", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedCatalogConflicts(t, d, 3, time.Now())
		if got := getCatalogChip(t, d, cashUser); got != "" {
			t.Fatalf("cashier chip = %q, want empty", got)
		}
	})
}

func TestCatalogSyncChipDismiss(t *testing.T) {
	t.Run("cashier: 403, count unchanged", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedCatalogConflicts(t, d, 3, time.Now())
		rec := postForm(catalogChipMux(d), "/api/catalog-sync-chip/dismiss", url.Values{}, &cashUser)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("cashier dismiss = %d, want 403", rec.Code)
		}
		if n, _, _ := data.NewSettingsRepo(d.Db).CatalogConflicts(context.Background()); n != 3 {
			t.Fatalf("count = %d, want 3", n)
		}
	})
	t.Run("manager: clears; a new conflict starts at 1", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		at := time.Now().UTC()
		seedCatalogConflicts(t, d, 3, at)
		rec := postForm(catalogChipMux(d), "/api/catalog-sync-chip/dismiss", url.Values{"last_at": {at.Format(time.RFC3339)}}, &mgrUser)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "" {
			t.Fatalf("manager dismiss = %d %q, want empty 200", rec.Code, rec.Body.String())
		}
		if got := getCatalogChip(t, d, mgrUser); got != "" {
			t.Fatalf("chip after dismiss = %q", got)
		}
		seedCatalogConflicts(t, d, 1, time.Now())
		if got := getCatalogChip(t, d, mgrUser); !strings.Contains(got, "1 offline change replaced") {
			t.Fatalf("chip after a new conflict = %q", got)
		}
	})
}

// The ✕ carries the last_at it was shown with; a dismiss for a stale chip
// (a newer conflict arrived since) must not clear conflicts the manager
// never saw (S1).
func TestCatalogSyncChipDismissStale(t *testing.T) {
	shown := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	t.Run("chip carries last_at", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedCatalogConflicts(t, d, 2, shown)
		got := getCatalogChip(t, d, mgrUser)
		if !strings.Contains(got, shown.Format(time.RFC3339)) {
			t.Fatalf("chip lacks last_at %s: %s", shown.Format(time.RFC3339), got)
		}
	})
	t.Run("matching last_at clears", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedCatalogConflicts(t, d, 2, shown)
		rec := postForm(catalogChipMux(d), "/api/catalog-sync-chip/dismiss", url.Values{"last_at": {shown.Format(time.RFC3339)}}, &mgrUser)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "" {
			t.Fatalf("dismiss = %d %q", rec.Code, rec.Body.String())
		}
		if n, _, _ := data.NewSettingsRepo(d.Db).CatalogConflicts(context.Background()); n != 0 {
			t.Fatalf("count = %d, want 0", n)
		}
	})
	t.Run("stale last_at re-renders with the new count", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedCatalogConflicts(t, d, 2, shown)
		seedCatalogConflicts(t, d, 3, time.Now()) // arrived after the chip was drawn
		rec := postForm(catalogChipMux(d), "/api/catalog-sync-chip/dismiss", url.Values{"last_at": {shown.Format(time.RFC3339)}}, &mgrUser)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "5 offline changes replaced") {
			t.Fatalf("stale dismiss = %d %q, want the chip with 5", rec.Code, rec.Body.String())
		}
		if n, _, _ := data.NewSettingsRepo(d.Db).CatalogConflicts(context.Background()); n != 5 {
			t.Fatalf("count = %d, want 5 kept", n)
		}
	})
	t.Run("missing last_at is a mismatch", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		seedCatalogConflicts(t, d, 2, shown)
		rec := postForm(catalogChipMux(d), "/api/catalog-sync-chip/dismiss", url.Values{}, &mgrUser)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "2 offline changes replaced") {
			t.Fatalf("blank dismiss = %d %q", rec.Code, rec.Body.String())
		}
		if n, _, _ := data.NewSettingsRepo(d.Db).CatalogConflicts(context.Background()); n != 2 {
			t.Fatalf("count = %d, want 2 kept", n)
		}
	})
}

func TestCatalogSyncChip_DemoModeAllowsTheReadNotTheDismiss(t *testing.T) {
	if !demoAllowedRoutes["GET /ui/catalog-sync-chip"] {
		t.Error("GET /ui/catalog-sync-chip must be allowed in demo mode")
	}
	if demoAllowedRoutes["POST /api/catalog-sync-chip/dismiss"] || !demoDeniedRoutes["POST /api/catalog-sync-chip/dismiss"] {
		t.Error("the dismiss POST must be denied in demo mode")
	}
}
