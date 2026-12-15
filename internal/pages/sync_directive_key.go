package pages

import (
	"net/http"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// directiveKeyStore is the main till's directive key (tests swap it). One
// shared store: two stores on one path could each create a key.
var directiveKeyStore = directivekey.Shared

// registerSyncDirectiveKey mounts GET /api/sync/directive-key: the main
// till's directive public key for an additional till to seal a new PIN to
// (ADR-0115 §1 amendment 2026-12-05, ut-docs#7417; contract §9). Bearer
// (syncTill) and pinned TLS only: the key's authenticity rests on the TLS
// pin. Creates the key on first use (a LAN-only main till has none until
// then); a till that follows a main till never serves one. Not gated by
// users.apply_pin_recheck.
func registerSyncDirectiveKey(mux *http.ServeMux, d *common.Deps) {
	tills := data.NewTillsRepo(d.Db)
	mux.HandleFunc("GET /api/sync/directive-key", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := syncTill(w, r, tills); !ok {
			writeSyncUserError(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
			return
		}
		if r.TLS == nil {
			writeSyncUserError(w, http.StatusForbidden, "tls_required", "the directive key is only served over TLS")
			return
		}
		if d.SyncPrimaryURL(r.Context()) != "" {
			writeSyncUserError(w, http.StatusConflict, "replica", "this till follows a main till")
			return
		}
		rep := directiveKeyStore().Report()
		if rep == nil {
			writeSyncUserError(w, http.StatusServiceUnavailable, "key_unavailable", "directive key unavailable")
			return
		}
		writeSyncOrdersJSON(w, http.StatusOK, rep, nil)
	})
}
