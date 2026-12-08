package pages

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/catalogpull"
	"github.com/universaltill/universal-till/internal/entitlement"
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

// Chip states (ut-docs#7444), at most one at a time, shown in front of the
// conflict pill.
const (
	chipAdopting = "adopting"
	chipWaiting  = "waiting"
	chipHandover = "handover"
	chipRefused  = "refused"
)

// syncState is the adoption/handover pill: Kind "" = none. Done/Total drive the
// adopting progress, Refused the count, Stamp the value a dismiss must match.
type syncState struct {
	Kind                 string
	Done, Total, Refused int
	Stamp                string
}

// catalogSyncState reads the state from this till's own settings (no network).
// Each state needs the cached catalogue mode it belongs to, so a stale key
// never shows against the wrong mode: copying and waiting while the cloud says
// adopting AND this till started the run (a replica never has mode_seen, so it
// shows nothing); "edit items on this till again" only while the mode is till;
// "not copied" only while it is cloud. A read error logs and shows nothing.
func catalogSyncState(ctx context.Context, d *common.Deps, now time.Time) syncState {
	kv, err := d.Settings.GetByPrefix(ctx, "cloudsync.catalog.")
	if err != nil {
		logging.L().Warnf("catalog sync chip: read state: %v", err)
		return syncState{}
	}
	num := func(k string) int {
		n, _ := strconv.Atoi(strings.TrimSpace(kv[k]))
		return max(n, 0)
	}
	fresh := func(stamp string) bool {
		at, err := time.Parse(time.RFC3339, strings.TrimSpace(stamp))
		return err == nil && now.Sub(at) <= catalogConflictChipWindow
	}
	switch entitlement.CatalogMaster(ctx, d.Settings) {
	case entitlement.CatalogMasterAdopting:
		if kv[catalogpull.KeyModeSeen] != catalogpull.ModeAdopting {
			return syncState{}
		}
		if kv[catalogpull.KeyAdoptionWait] != "" {
			return syncState{Kind: chipWaiting}
		}
		total, done := num(catalogpull.KeyAdoptionTotal), num(catalogpull.KeyAdoptionDone)
		return syncState{Kind: chipAdopting, Total: total, Done: min(done, total)}
	case entitlement.CatalogMasterTill:
		at := kv[catalogpull.KeyHandoverAt]
		if at != "" && fresh(at) && kv[catalogpull.KeyHandoverDismissed] != at {
			return syncState{Kind: chipHandover, Stamp: at}
		}
	case entitlement.CatalogMasterCloud:
		at := kv[catalogpull.KeyAdoptionRefusedAt]
		if n := num(catalogpull.KeyAdoptionRefused); n > 0 && at != "" && fresh(at) && kv[catalogpull.KeyAdoptionRefusedDismissed] != at {
			return syncState{Kind: chipRefused, Refused: n, Stamp: at}
		}
	}
	return syncState{}
}

// renderCatalogSyncChip writes the chip — the state pill, then the conflict
// pill — or an empty 200 when there is nothing to show.
func renderCatalogSyncChip(w http.ResponseWriter, r *http.Request, d *common.Deps) {
	now := time.Now()
	st := catalogSyncState(r.Context(), d, now)
	n, lastAt := catalogConflictChipCount(r.Context(), d, now)
	gal := galleryChipData(d) // ut-docs#7101: extra pictures, a third pill in this chip
	if st.Kind == "" && n == 0 && gal == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	httpx.RenderPartial("ui/partials/catalog_sync_chip.html", map[string]any{
		"state": st.Kind, "done": st.Done, "total": st.Total, "refused": st.Refused, "stamp": st.Stamp,
		"count": n, "last_at": lastAt, "gallery": gal,
	})(w, r)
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
		renderCatalogSyncChip(w, r, d)
	})
	mux.HandleFunc("POST /api/catalog-sync-chip/dismiss", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		// The chip sends the pill's kind and the stamp it was drawn with: only
		// that state is dismissed. A newer one (or a missing stamp) leaves it
		// and the whole chip is drawn again, so the other pill stays.
		var err error
		switch r.FormValue("kind") {
		case chipHandover:
			_, err = d.Settings.DismissCatalogNotice(r.Context(), catalogpull.KeyHandoverDismissed, catalogpull.KeyHandoverAt, r.FormValue("last_at"))
		case chipRefused:
			_, err = d.Settings.DismissCatalogNotice(r.Context(), catalogpull.KeyAdoptionRefusedDismissed, catalogpull.KeyAdoptionRefusedAt, r.FormValue("last_at"))
		default: // "conflicts" (#7452: no kind)
			_, err = d.Settings.ClearCatalogConflictsIfLastAt(r.Context(), r.FormValue("last_at"))
		}
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "common.error.server", "catalog_sync_chip_dismiss", err)
			return
		}
		renderCatalogSyncChip(w, r, d)
	})
}
