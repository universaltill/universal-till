package pages

import (
	"context"
	"net/http"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#9054: an Android till installs an update at night only when a person
// allowed two things in Android's own settings. The first setup asks for them
// (setup.html step 10); a till set up earlier is asked once by this notice.
// Whether anything is missing only the Android shell knows, so the page asks
// the shell first (web/public/android-update.js) and requests the notice only
// then: no other platform ever calls this route.

// nightUpdateNoticeDue: a manager, away from the sale screen and with no sale,
// order or payment open (a manager exists, so setup is done), on a main or single till that updates itself at
// night and was never asked. Settings has the same block, so not there either.
func nightUpdateNoticeDue(r *http.Request, d *common.Deps) bool {
	if onSaleScreen(r) || onNameShopPage(r) || onPagePath(r, "/settings") || !canPerform(d, r, "settings") {
		return false
	}
	if (d.Cfg != nil && d.Cfg.Demo) || !buildinfo.CurrentChannel().InAppUpdateAllowed() {
		return false
	}
	ctx := r.Context()
	get := func(k string) string {
		v, _, err := d.Settings.Get(ctx, k)
		if err != nil {
			logging.L().Warnf("night update notice: read %s: %v", k, err)
		}
		return v
	}
	if get(data.NightUpdateAskedSettingsKey) != "" || tillFollowsMain(ctx, d) {
		return false
	}
	if enabled, _ := autoUpdateSchedule(get); !enabled {
		return false
	}
	return tillSaleBlocker(d) == ""
}

// markNightUpdateAsked remembers on this till that it was asked.
func markNightUpdateAsked(ctx context.Context, d *common.Deps) {
	if err := d.Settings.Set(ctx, data.NightUpdateAskedSettingsKey, "true"); err != nil {
		logging.L().Warnf("night update: remember that the till was asked: %v", err)
	}
}

func registerNightUpdateAsk(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/night-update-notice", func(w http.ResponseWriter, r *http.Request) {
		if !nightUpdateNoticeDue(r, d) {
			w.WriteHeader(http.StatusOK)
			return
		}
		httpx.RenderPartial("ui/partials/night_update_notice.html", map[string]any{})(w, r)
	})
	mux.HandleFunc("POST /api/settings/night-update/dismiss", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		markNightUpdateAsked(r.Context(), d)
		w.WriteHeader(http.StatusNoContent)
	})
}
