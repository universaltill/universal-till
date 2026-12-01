package pages

import (
	"errors"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// LAN sync: the main till's receipts for a replica (ut-docs#3707, ADR-0149
// §5). A replica's phone-link picker needs the receipts rung on the main till;
// the replica initiates (a phone is not reachable from main), so this is a
// read-only GET with the per-till sync bearer, like /api/sync/orders.
//
// Exposure, kept as small as the card allows: today's business day only
// (never an older date), at most data.SyncReceiptsMaxRows rows and
// data.SyncReceiptsMaxBytes bytes (newest kept), the sales.receipts.v1 row
// shape (no card detail, no customer), and nothing at all unless the shop
// switched sync.receipts_to_replicas on (default off: 404 as if the route did
// not exist). One audit row per call carries the till and the count, never the
// receipts.

// registerSyncReceipts mounts the main-till endpoint.
func registerSyncReceipts(mux *http.ServeMux, d *common.Deps) {
	tills := data.NewTillsRepo(d.Db)
	posRepo := data.NewPOSRepo(d.Db)
	settings := data.NewSettingsRepo(d.Db)

	mux.HandleFunc("GET /api/sync/receipts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		till, ok := syncTill(w, r, tills)
		if !ok {
			writeSyncOrdersJSON(w, http.StatusUnauthorized, nil, "unauthorized")
			return
		}
		replica, err := settings.IsReplica(r.Context())
		if err != nil {
			writeSyncOrdersJSON(w, http.StatusInternalServerError, nil, "server error")
			return
		}
		on, _, err := settings.Get(r.Context(), data.SyncReceiptsToReplicasKey)
		if err != nil {
			writeSyncOrdersJSON(w, http.StatusInternalServerError, nil, "server error")
			return
		}
		if replica || on != "1" {
			writeSyncOrdersJSON(w, http.StatusNotFound, nil, "not found")
			return
		}
		rows, truncated, err := posRepo.ListTodayReceiptsForSync(r.Context(), r.URL.Query().Get("business_date"))
		switch {
		case errors.Is(err, data.ErrSyncReceiptsDate):
			writeSyncOrdersJSON(w, http.StatusBadRequest, nil, "business_date must be today")
			return
		case err != nil:
			logging.L().Errorf("sync receipts: %v", err)
			writeSyncOrdersJSON(w, http.StatusInternalServerError, nil, "server error")
			return
		}
		_ = posRepo.InsertAudit(r.Context(), nil, "system", "till", till.ID, "sync_receipts_read",
			map[string]any{"count": len(rows), "truncated": truncated},
			time.Now().UTC().Format(time.RFC3339), "")
		writeSyncOrdersJSON(w, http.StatusOK, map[string]any{"receipts": rows, "truncated": truncated}, nil)
	})
}
