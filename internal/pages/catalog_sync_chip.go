package pages

import (
	"context"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7452 (ADR-0162 §5, epic #4453): the status-bar chip "N offline
// changes replaced". The cloud is the catalogue master; an uploaded change it
// answered "conflict" was replaced by its row, and the till keeps a durable
// local tally (catalogpull, same tx as the answer). The conflict log itself
// lives in Manage shop (my.), so the chip only says it happened and links to
// the help topic. A local read: it never touches the network and never
// blocks a sale.

// catalogConflictChipWindow is how long after the latest conflict the chip
// stays (the same window as the handover notice, #7444); my.'s log is the
// lasting record.
const catalogConflictChipWindow = 7 * 24 * time.Hour

// catalogConflictChipCount is the count to show and the latest-conflict stamp
// the chip carries for its dismiss: 0 on a read error (logged, the chip
// renders empty) or when the latest conflict is outside the window.
func catalogConflictChipCount(ctx context.Context, d *common.Deps, now time.Time) (int, string) {
	n, lastAt, err := d.Settings.CatalogConflicts(ctx)
	if err != nil {
		logging.L().Warnf("catalog conflict chip: read count: %v", err)
		return 0, ""
	}
	if n <= 0 || now.Sub(lastAt) > catalogConflictChipWindow {
		return 0, ""
	}
	return n, lastAt.UTC().Format(time.RFC3339)
}

// renderCatalogConflictChip writes the chip, or an empty 200 when there is
// nothing to show.
func renderCatalogConflictChip(w http.ResponseWriter, r *http.Request, d *common.Deps) {
	n, lastAt := catalogConflictChipCount(r.Context(), d, time.Now())
	if n == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}
	httpx.RenderPartial("ui/partials/catalog_sync_chip.html", map[string]any{"count": n, "last_at": lastAt})(w, r)
}

// registerCatalogSyncChip: GET /ui/catalog-sync-chip (polled from base.html
// like /ui/subscription-chip) and POST /api/catalog-sync-chip/dismiss. Both
// are for a viewer who may open Settings; a cashier gets an empty chip and a
// 403 on the dismiss.
func registerCatalogSyncChip(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/catalog-sync-chip", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusOK)
			return
		}
		renderCatalogConflictChip(w, r, d)
	})
	mux.HandleFunc("POST /api/catalog-sync-chip/dismiss", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		// The chip sends the stamp it was drawn with: only that state is
		// dismissed. A newer conflict (or a missing stamp) re-renders the chip
		// with the current count instead.
		cleared, err := d.Settings.ClearCatalogConflictsIfLastAt(r.Context(), r.FormValue("last_at"))
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "common.error.server", "catalog_conflict_chip_dismiss", err)
			return
		}
		if cleared {
			w.WriteHeader(http.StatusOK) // empty: the mount's innerHTML is replaced, the chip is gone
			return
		}
		renderCatalogConflictChip(w, r, d)
	})
}
