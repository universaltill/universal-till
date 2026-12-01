package plugins

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Plugin data lifecycle (ut-docs#3157 P5). Uninstalling a plugin touches the
// code tree only; its data (data/plugin-data/<id>) is moved aside by the data
// manager and kept for the soft-delete window and, when the manifest declares
// retention.keep_years, for that many years with deletion refused meanwhile.

// retentionFromTree reads the retention declaration from the manifests left
// under pluginBaseDir/<id> (live version dirs and versions/ snapshots). The
// longest period wins, so an older snapshot can never shorten a legal
// retention period; unreadable manifests are skipped. Each manifest's period
// is first resolved for the shop's country (resolveKeepYears), so with no
// keep_years_by_country the result is exactly keep_years as before.
// id must be validated.
func retentionFromTree(pluginBaseDir, id, country string) (years int, reasonKey string) {
	root := filepath.Join(pluginBaseDir, id)
	var paths []string
	for _, pat := range []string{"manifest.json", "*/manifest.json", "versions/*/manifest.json"} {
		if m, err := filepath.Glob(filepath.Join(root, pat)); err == nil {
			paths = append(paths, m...)
		}
	}
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		var mf struct {
			Retention *ManifestRetention `json:"retention"`
		}
		err = json.NewDecoder(io.LimitReader(f, 4<<20)).Decode(&mf)
		f.Close()
		if err != nil || mf.Retention == nil {
			continue
		}
		y := resolveKeepYears(mf.Retention.KeepYears, mf.Retention.KeepYearsByCountry, country)
		if y <= years {
			continue
		}
		years, reasonKey = y, mf.Retention.ReasonKey
	}
	return years, reasonKey
}

// resolveKeepYears is the one rule for a manifest's retention period
// (ut-docs#3708, ADR-0121 §8 amendment): the country's own entry, else "*",
// else keepYears. An empty country (unset or unreadable) is not "any other
// country": it takes keepYears, the longest, so a missing fact never shortens
// a legal period. Neither is a value that is not an ISO alpha-2 code
// ("Germany", "de-DE", "*"): it is unknown, so it takes keepYears too, never
// "*". Core holds no country list; the map is the plugin's data.
func resolveKeepYears(keepYears int, byCountry map[string]int, country string) int {
	country = strings.ToUpper(strings.TrimSpace(country))
	if !isAlpha2(country) || len(byCountry) == 0 {
		return keepYears
	}
	if y, ok := byCountry[country]; ok {
		return y
	}
	if y, ok := byCountry["*"]; ok {
		return y
	}
	return keepYears
}

// isAlpha2 reports whether c is two upper-case ASCII letters.
func isAlpha2(c string) bool {
	return len(c) == 2 && c[0] >= 'A' && c[0] <= 'Z' && c[1] >= 'A' && c[1] <= 'Z'
}

// DeletePluginDataNow is the operator's explicit "delete data now" for an
// uninstalled plugin's retained data. It is refused with plugindb.ErrRetained
// while the manifest's keep_years period runs. The id is validated like every
// other join.
func DeletePluginDataNow(ctx context.Context, id string) error {
	if err := validatePluginID(id); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return DataManager().DeleteNow(id)
}

// PrunePluginData purges soft-deleted plugin data whose soft-delete window and
// retention period have both passed. The daily housekeeping job calls it.
func PrunePluginData() ([]string, error) {
	return DataManager().Prune()
}
