package pages

import (
	"github.com/universaltill/universal-till/internal/galleryfetch"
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

// galleryChipData is the gallery pill's data for the status bar's catalog
// sync chip (GET /ui/catalog-sync-chip, catalog_sync_chip.go), or nil when
// there is nothing to say. It is a pill inside that existing state chip, not a
// footer chip of its own (guard-notification-footer-chips.sh, ADR-0193: the
// footer chip list only shrinks). The caller has already limited the chip to a
// viewer who may open Settings (admin/manager): a cashier learns the state only
// from a picture's own placeholder tile. A status chip, never a modal and never
// an alert: selling carries on, extra pictures simply arrive later.
func galleryChipData(d *common.Deps) map[string]any {
	if d.GalleryFetcher == nil {
		return nil
	}
	st := d.GalleryFetcher.Status()
	state := galleryChipState(st)
	if state == "" {
		return nil
	}
	return map[string]any{"state": state, "done": st.Done, "total": st.Total, "failed": st.Failed}
}
