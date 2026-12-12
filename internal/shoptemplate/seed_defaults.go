package shoptemplate

import (
	"fmt"
	"io/fs"
	"sort"
)

// SeedDefaults is the code-embedded default of every whitelisted seed key per
// shop type: {shop type: {setting key: value}}, with extends resolved. It is
// the offline fallback under the till's shop_type_default cache (ADR-0254
// decision 17): a fresh till with no cloud still has every default. Only keys
// on the closed seed whitelist and with an allowed value are returned.
func SeedDefaults() (map[string]map[string]string, error) {
	names, err := fs.Glob(embedded, "templates/*.json")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	byID := map[string]*Template{}
	var all []*Template
	for _, n := range names {
		raw, err := fs.ReadFile(embedded, n)
		if err != nil {
			return nil, err
		}
		var t Template
		if err := strictUnmarshal(raw, &t); err != nil {
			return nil, fmt.Errorf("shoptemplate: %s: %w", n, err)
		}
		byID[t.ID] = &t
		all = append(all, &t)
	}
	out := map[string]map[string]string{}
	for _, t := range all {
		if t.Extends != "" && byID[t.Extends] == nil {
			return nil, fmt.Errorf("shoptemplate: %s extends unknown %q", t.ID, t.Extends)
		}
		eff := effective(t, byID)
		for _, st := range t.ShopTypes {
			m := map[string]string{}
			for _, s := range eff.Seed {
				if SeedValueValid(s.Key, s.Value) {
					m[s.Key] = s.Value
				}
			}
			out[st] = m
		}
	}
	return out, nil
}
