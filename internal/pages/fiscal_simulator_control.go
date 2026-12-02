//go:build tsecryptovision && tsesim

package pages

import (
	"net/http"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice/drivers"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// registerSimulatorControl lets a developer (or the Tester) drive the card
// simulator's states from the running till: pull and re-insert the card, fill
// its storage, expire its certificate, refuse the next sign. It exists ONLY in
// a build with both the tsecryptovision and tsesim tags (a release build does
// not compile them, ADR-0229 Decision 6); the untagged twin registers nothing.
// Loopback only, and only while the simulator is the running driver.
func registerSimulatorControl(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/dev/tse-sim/{action}", func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		if !signingProviderFlagOn(d) || !isLoopbackAddr(r.RemoteAddr) {
			http.NotFound(w, r)
			return
		}
		card := drivers.LastSimCard()
		if card == nil {
			http.Error(w, "the simulator is not the running driver", http.StatusNotFound)
			return
		}
		switch r.PathValue("action") {
		case "remove_card":
			card.RemoveCard()
		case "insert_card":
			card.InsertCard()
		case "power_cycle":
			card.PowerCycle()
		case "fill_storage":
			card.FillStorage()
		case "expire_certificate":
			card.ExpireCertificate()
		case "refuse_next":
			card.RefuseNext()
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
