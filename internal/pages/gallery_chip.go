package pages

import (
	"net/http"

	"github.com/universaltill/universal-till/internal/galleryfetch"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// galleryChipState picks the one thing the chip says (ut-docs#7101, UX: paused
// before failed before waiting before syncing). "" = nothing to say.
func galleryChipState(st galleryfetch.Status) string {
	switch {
	case !st.On && st.Pending > 0 && st.Reason == galleryfetch.ReasonLowDisk:
		return "paused_disk"
	case !st.On && st.Pending > 0 && st.Reason == galleryfetch.ReasonLowMemory:
		return "paused_memory"
	case st.Failed > 0:
		return "failed"
	case st.Pending > 0 && st.Offline:
		return "waiting_offline"
	case st.Pending > 0:
		return "syncing"
	}
	return ""
}

// registerGalleryChip: GET /ui/gallery-chip, polled from the status bar on
// every page (base.html). Empty 200 unless there is something to say and the
// viewer may open Settings (admin/manager): a cashier learns the state only
// from a picture's own placeholder tile. A status chip, never a modal and
// never an alert: selling carries on, extra pictures simply arrive later.
func registerGalleryChip(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/gallery-chip", func(w http.ResponseWriter, r *http.Request) {
		if d.GalleryFetcher == nil || !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusOK)
			return
		}
		st := d.GalleryFetcher.Status()
		state := galleryChipState(st)
		if state == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		httpx.RenderPartial("ui/partials/gallery_chip.html", map[string]any{
			"state": state, "done": st.Done, "total": st.Total, "failed": st.Failed,
		})(w, r)
	})
}
