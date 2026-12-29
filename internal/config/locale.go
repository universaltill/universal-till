package config

import (
	"maps"
	"sort"

	"github.com/universaltill/universal-till/internal/localetag"
)

// normalizeLocaleKeys re-keys a locale -> key -> message layer by the
// normalised tag, merging spellings of one language. Where two carry the same
// key, the already normalised spelling wins, then the one sorting last. The
// result is a copy; the caller's maps are not mutated.
func normalizeLocaleKeys(layer map[string]map[string]string) map[string]map[string]string {
	raw := make([]string, 0, len(layer))
	for loc := range layer {
		raw = append(raw, loc)
	}
	sort.Slice(raw, func(a, b int) bool {
		an, bn := raw[a] == localetag.Normalize(raw[a]), raw[b] == localetag.Normalize(raw[b])
		if an != bn {
			return bn
		}
		return raw[a] < raw[b]
	})
	out := make(map[string]map[string]string, len(layer))
	for _, loc := range raw {
		n := localetag.Normalize(loc)
		if out[n] == nil {
			out[n] = make(map[string]string, len(layer[loc]))
		}
		maps.Copy(out[n], layer[loc])
	}
	return out
}
