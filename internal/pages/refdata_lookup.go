package pages

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/refdata"
)

// registerRefdataLookup: GET /ui/refdata/lookup, the address form's local
// suggestions out of the downloaded reference data packs. A read of local
// files only (no network, nothing leaves the till); every answer is a
// suggestion, never a rule, and a country without a pack answers "none" so the
// fields stay free text. kind = regions (country) | cities (country, region
// code, q; no q = the biggest ones) | postcode (country, q) | known (country,
// region code, city, postcode: whether that town and postcode are places there).
// Places carry the name in the shop's own language where the country has it.
func registerRefdataLookup(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/refdata/lookup", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, customersAction) && !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		q := r.URL.Query()
		country := strings.ToUpper(strings.TrimSpace(q.Get("country")))
		path := refdata.CountryPath(country)
		ctx, lang := r.Context(), httpx.DefaultLocale()
		out := map[string]any{"attribution": refdata.Attribution(ctx, path)}
		if path == "" && len(country) == 2 {
			// A country with no pack yet: queue it for the background download
			// (never inline); the form stays free text and asks again later.
			if refdata.Request(country) {
				out["pending"] = true
			}
		}
		if path != "" {
			out["pack"] = true // the till has this country's data, also when it has no regions
			rd := refdata.Reader()
			switch q.Get("kind") {
			case "regions":
				if rg, err := rd.Regions(ctx, path, country, lang); err == nil && rg.HasRegions && len(rg.Regions) > 0 {
					list := make([]map[string]any, 0, len(rg.Regions))
					for _, x := range rg.Regions {
						row := map[string]any{"code": x.Code, "name": x.Name}
						if len(x.Also) > 0 {
							row["also"] = x.Also
						}
						list = append(list, row)
					}
					out["regions"], out["level"] = list, rg.Level
				}
			case "cities":
				text := strings.TrimSpace(q.Get("q"))
				limit := 8
				if text == "" { // the box was only opened: enough to scroll through
					limit = 30
				}
				if cs, err := rd.Cities(ctx, path, country, lang, strings.TrimSpace(q.Get("region")), text, limit); err == nil && len(cs) > 0 {
					list := make([]map[string]string, 0, len(cs))
					for _, c := range cs {
						list = append(list, map[string]string{"name": c.Name, "region": c.Region, "region_code": c.RegionCode})
					}
					out["cities"] = list
				}
			case "known":
				if k, err := rd.Known(ctx, path, country, strings.TrimSpace(q.Get("region")), q.Get("city"), q.Get("postcode")); err == nil {
					out["known"] = map[string]bool{"city": k.City, "postcode": k.Postcode, "postcodes": k.HasPostcodes}
				}
			case "postcode":
				if ps, scope, err := rd.Postcode(ctx, path, country, lang, q.Get("q")); err == nil && len(ps) > 0 {
					list := make([]map[string]string, 0, len(ps))
					for _, p := range ps {
						list = append(list, map[string]string{"place": p.Place, "region": p.Region, "region_code": p.RegionCode})
					}
					out["places"], out["scope"] = list, scope
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out, "error": nil})
	})
}
