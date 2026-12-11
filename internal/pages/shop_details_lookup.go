package pages

// "Find address" on Settings > Shop details: the manager types a postcode
// and presses the button; the till's server (never the browser) asks a free
// public postcode service which town or city it belongs to. Only the country
// and the postcode leave the till, and only on that press; nothing is stored
// or logged here. The result fills the form for the manager to check; the
// address can always be typed instead, offline included.

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/addresslookup"
	"github.com/universaltill/universal-till/internal/countries"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// postcodeFinder is a var so tests point it at a fake server.
var postcodeFinder postcodeLookuper = addresslookup.New()

type postcodeLookuper interface {
	Lookup(ctx context.Context, country, postcode string) ([]addresslookup.Candidate, error)
}

func registerShopDetailsLookup(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/settings/shop-details/lookup", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if err := r.ParseForm(); err != nil {
			locateError(w, http.StatusBadRequest, "invalid")
			return
		}
		country := strings.ToUpper(strings.TrimSpace(r.PostForm.Get("country")))
		if !countries.Known(country) {
			if cur, _, _ := d.Settings.Get(r.Context(), common.KeyCountry); countries.Known(strings.ToUpper(strings.TrimSpace(cur))) {
				country = strings.ToUpper(strings.TrimSpace(cur))
			}
		}
		if d.Cfg != nil && d.Cfg.Demo {
			locateError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		c, err := postcodeFinder.Lookup(r.Context(), country, r.PostForm.Get("postcode"))
		switch {
		case err == nil:
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"candidates": c}, "error": nil})
		case errors.Is(err, addresslookup.ErrInvalid):
			locateError(w, http.StatusBadRequest, "invalid")
		case errors.Is(err, addresslookup.ErrUnsupported):
			locateError(w, http.StatusUnprocessableEntity, "unsupported")
		case errors.Is(err, addresslookup.ErrNotFound):
			locateError(w, http.StatusNotFound, "not_found")
		default:
			locateError(w, http.StatusServiceUnavailable, "unavailable")
		}
	})
}
