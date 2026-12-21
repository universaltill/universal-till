package pages

// "Find address" on Settings > Shop details: the manager types a postcode
// in any spelling and presses the button; the till's server (never the
// browser) asks free OpenStreetMap services for the addresses mapped there. The country
// and the typed postcode or address text leave the till (to Universal Till first,
// to these free services when it cannot answer), and only on that action; nothing is stored
// or logged here. The result fills the form for the manager to check; the
// address can always be typed instead, offline included.

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/addresslookup"
	"github.com/universaltill/universal-till/internal/countries"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// postcodeFinder is a var so tests point it at a fake server.
var postcodeFinder postcodeLookuper = addresslookup.New()

type postcodeLookuper interface {
	Lookup(ctx context.Context, country, postcode string) (addresslookup.Result, error)
}

// addressFinderFor is the cloud first (the till's own device credential; only
// country and postcode leave the till), OpenStreetMap as the fallback; a till
// that may not locate (no credential, stopped, demo, store build) asks
// OpenStreetMap only, exactly as before.
func addressFinderFor(d *common.Deps, r *http.Request) postcodeLookuper {
	stopped := false
	if v, _, _ := d.Settings.Get(r.Context(), enroll.KeyStopped); strings.TrimSpace(v) == "true" {
		stopped = true
	}
	if !tillCanLocate(d, stopped) {
		return postcodeFinder
	}
	m := enroll.Effective(d.Cfg).Marketplace
	return addresslookup.Chain{
		Cloud: &addresslookup.CloudClient{HTTP: locateHTTPClient, Endpoint: m.EndpointURL, StoreID: m.StoreID, Token: m.MerchantToken},
		OSM:   postcodeFinder,
	}
}

// serveAddressLookup answers one postcode lookup (shared by Shop details and
// the Customers form; each route does its own permission check first).
func serveAddressLookup(w http.ResponseWriter, r *http.Request, d *common.Deps) {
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
	var c addresslookup.Result
	var err error
	if r.PostForm.Get("mode") == "search" {
		q := strings.TrimSpace(r.PostForm.Get("q"))
		finder := addressFinderFor(d, r)
		if sr, ok := finder.(addresslookup.Searcher); ok {
			c, err = sr.Search(r.Context(), country, q)
		} else {
			c, err = addresslookup.OSMSearch(r.Context(), finder, country, q)
		}
		if err == nil { // search keeps the source's relevance order; only repeats go
			c.Addresses = addresslookup.DedupeRows(c.Addresses)
			c.Searched = true
		}
	} else {
		c, err = addressFinderFor(d, r).Lookup(r.Context(), country, r.PostForm.Get("postcode"))
	}
	if err == nil { // every row carries the standard fields (line1..line4, region, country)
		for i := range c.Addresses {
			c.Addresses[i].FillStandard(c.NumberAfter, country)
		}
	}
	switch {
	case err == nil:
		if !c.Searched {
			c.Addresses = addresslookup.TidyRows(c.Addresses)
		}
		c.StreetOnly = addresslookup.StreetOnly(c.Addresses)
		if c.Source == "" {
			c.Fallback = true // only OpenStreetMap answered (no cloud source named)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"data": c, "error": nil})
	case errors.Is(err, addresslookup.ErrInvalid):
		locateError(w, http.StatusBadRequest, "invalid")
	case errors.Is(err, addresslookup.ErrUnsupported):
		locateError(w, http.StatusUnprocessableEntity, "unsupported")
	case errors.Is(err, addresslookup.ErrNotFound):
		locateError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, addresslookup.ErrBusy):
		locateError(w, http.StatusTooManyRequests, "busy")
	default:
		locateError(w, http.StatusServiceUnavailable, "unavailable")
	}
}

func registerShopDetailsLookup(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/settings/shop-details/lookup", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		serveAddressLookup(w, r, d)
	})
}
