package pages

import (
	"net/http"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/refdata"
)

// registerRefdataChip: GET /ui/refdata-chip, polled from base.html like the
// other status-bar chips. It says "Updating address data" while the
// background download of the reference data packs runs, and nothing otherwise.
// A local read (the downloader's own state): never the network, never a modal,
// never a sale gate. Only a viewer who may open Settings sees it.
func registerRefdataChip(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/refdata-chip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		st := refdata.CurrentStatus()
		if st.State != "downloading" || !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusOK)
			return
		}
		httpx.RenderPartial("ui/partials/refdata_chip.html", map[string]any{"index": st.Index, "total": st.Total})(w, r)
	})
}
