package pages

// "Use my current location" on Settings > Shop details (ut-docs#7722,
// ADR-0238 decision 6, legal record #7716 s.7 `location-permission-v1`).
//
// The browser reads the device position once, on a press, and posts it here.
// The till forwards it, with its OWN device credential, to ut-cloud's reverse
// route (the till and its browser never call a geocoding provider) and
// answers with address fields for the manager to check and edit. The
// position is never stored, never logged and never echoed; the only thing
// that is ever saved is what the manager confirms with the card's Save, under
// tier 2 as before. Settings only, never the wizard (no credential there).

import (
	"errors"
	"github.com/universaltill/universal-till/internal/shopdetails"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/geolocate"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// locateHTTPClient goes through netaccess like every outbound client
// (ADR-0113: a demo till never reaches out).
var locateHTTPClient = netaccess.NewClient(10 * time.Second)

const maxLocateLang = 35

// tillCanLocate: the till has its cloud credential and "Send usage facts" is
// not off (a stopped till sends nothing, and the position leaves the till).
func tillCanLocate(d *common.Deps, stopped bool) bool {
	if d == nil || d.Cfg == nil || stopped || d.Cfg.Demo {
		return false
	}
	// The Android (Play) and iOS (App Store) shells have no native location
	// permission yet: the WebView request would be denied or show the wrong
	// purpose text. Not offered there until the native cards land.
	if ch := buildinfo.CurrentChannel(); ch == buildinfo.ChannelPlay || ch == buildinfo.ChannelAppStore {
		return false
	}
	return enroll.CredentialsComplete(enroll.Effective(d.Cfg).Marketplace)
}

// parseCoord reads one finite coordinate within [-limit, limit].
func parseCoord(s string, limit float64) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < -limit || f > limit {
		return 0, false
	}
	return f, true
}

func registerShopDetailsLocate(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/settings/shop-details/locate", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		// Same-origin form post (r.Form is read from the body only: never put
		// the position in a URL).
		if err := r.ParseForm(); err != nil {
			locateError(w, http.StatusBadRequest, "invalid")
			return
		}
		lat, okLat := parseCoord(r.PostForm.Get("lat"), 90)
		lon, okLon := parseCoord(r.PostForm.Get("lon"), 180)
		lang := strings.TrimSpace(r.PostForm.Get("lang"))
		if !okLat || !okLon || len(lang) > maxLocateLang {
			locateError(w, http.StatusBadRequest, "invalid")
			return
		}
		stopped := false
		if v, _, _ := d.Settings.Get(r.Context(), enroll.KeyStopped); strings.TrimSpace(v) == "true" {
			stopped = true
		}
		if !tillCanLocate(d, stopped) {
			locateError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		if lang == "" {
			lang = httpx.RequestLocale(r)
		}
		m := enroll.Effective(d.Cfg).Marketplace
		a, err := geolocate.Reverse(r.Context(), locateHTTPClient, m.EndpointURL, m.StoreID, m.MerchantToken, lat, lon, lang)
		switch {
		case err == nil:
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]any{"data": map[string]string{
				"street": a.Street, "number": a.Number, "line1": shopdetails.FoldLegacyStreet(a.Street, a.Number), "postcode": a.Postcode, "city": a.City,
			}, "error": nil})
		case errors.Is(err, geolocate.ErrNoAddress):
			locateError(w, http.StatusNotFound, "no_address")
		case errors.Is(err, geolocate.ErrBusy):
			locateError(w, http.StatusTooManyRequests, "busy")
		default:
			locateError(w, http.StatusServiceUnavailable, "unavailable")
		}
	})
}

func locateError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, map[string]any{"data": nil, "error": map[string]string{"code": code}})
}
