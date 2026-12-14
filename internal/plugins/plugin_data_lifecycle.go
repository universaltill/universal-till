package plugins

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
)

// Plugin data lifecycle (ut-docs#3157 P5). Uninstalling a plugin touches the
// code tree only; its data (data/plugin-data/<id>) is moved aside by the data
// manager and kept for the soft-delete window and, when the manifest declares
// retention.keep_years, for that many years with deletion refused meanwhile.

// errRetentionUnreadable marks a plugin tree whose retention could not be
// established (ut-docs#7240). It is never a "no retention" answer.
var errRetentionUnreadable = errors.New("plugin retention unreadable")

// retentionFromTree reads the retention declaration from the manifests left
// under pluginBaseDir/<id> (live version dirs and versions/ snapshots). The
// longest period wins, so an older snapshot can never shorten a legal
// retention period. Each manifest's period is first resolved for the shop's
// country (resolveKeepYears), so with no keep_years_by_country the result is
// exactly keep_years as before.
//
// It fails closed (ut-docs#7240): a missing fact never shortens a legal
// period. err wraps errRetentionUnreadable when the tree is missing, empty or
// not a real directory, or when ANY manifest is not a regular file or cannot
// be read or decoded, or decodes to a manifest whose "id" is not exactly this
// plugin's id (null, {}, another plugin's manifest): an unreadable snapshot may
// be the one that declared the longest period, so the answer is never computed
// over a partial set. A manifest of this plugin without a retention block is
// readable: 0 years.
// id must be validated.
func retentionFromTree(pluginBaseDir, id, country string) (years int, reasonKey string, err error) {
	root := filepath.Join(pluginBaseDir, id)
	unreadable := func(p string, cause error) (int, string, error) {
		return 0, "", fmt.Errorf("%w: %s: %v", errRetentionUnreadable, p, cause)
	}
	fi, err := os.Lstat(root)
	if err != nil {
		return unreadable(root, err)
	}
	if !fi.IsDir() {
		return unreadable(root, errors.New("not a real directory"))
	}
	paths, err := retentionManifestPaths(root)
	if err != nil {
		return unreadable(root, err)
	}
	decoded := 0
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil {
			return unreadable(p, err)
		}
		if !fi.Mode().IsRegular() {
			return unreadable(p, errors.New("not a regular file"))
		}
		f, err := os.Open(p)
		if err != nil {
			return unreadable(p, err)
		}
		var mf struct {
			ID        string             `json:"id"`
			Retention *ManifestRetention `json:"retention"`
		}
		err = json.NewDecoder(io.LimitReader(f, 4<<20)).Decode(&mf)
		f.Close()
		if err != nil {
			return unreadable(p, err)
		}
		if mf.ID != id {
			// null, {}, another plugin's manifest: decodable but not this
			// plugin's, so it says nothing about its retention (ut-docs#7240).
			got := mf.ID
			if len(got) > 128 { // a 4 MiB id must not become a 4 MiB log line
				got = got[:128] + "..."
			}
			return unreadable(p, fmt.Errorf("manifest id %q is not %q", got, id))
		}
		decoded++
		if mf.Retention == nil {
			continue
		}
		y := resolveKeepYears(mf.Retention.KeepYears, mf.Retention.KeepYearsByCountry, country)
		if y <= years {
			continue
		}
		years, reasonKey = y, mf.Retention.ReasonKey
	}
	if decoded == 0 {
		return unreadable(root, errors.New("no manifest.json found"))
	}
	return years, reasonKey, nil
}

// retentionManifestPaths lists every manifest.json that can declare retention
// under a plugin root: root/manifest.json, root/<version>/manifest.json and
// root/versions/<version>/manifest.json. It lists with os.ReadDir, not
// filepath.Glob, because Glob drops every directory I/O error and would hand
// back a partial set (ut-docs#7240). Any listing or Lstat error is returned,
// except a missing versions dir or a missing manifest.json in a candidate dir.
// A version dir or versions itself that is a symlink is an error. Temp working
// dirs (isTempVersionDirName) are copies of a dir read anyway and are skipped.
func retentionManifestPaths(root string) ([]string, error) {
	var paths []string
	addManifest := func(dir string) error {
		p := filepath.Join(dir, "manifest.json")
		if _, err := os.Lstat(p); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		paths = append(paths, p)
		return nil
	}
	versionDirs := func(dir, skip string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if name == skip || isTempVersionDirName(name) {
				continue
			}
			if e.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("%s is a symlink", filepath.Join(dir, name))
			}
			if !e.IsDir() {
				continue
			}
			if err := addManifest(filepath.Join(dir, name)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := addManifest(root); err != nil {
		return nil, err
	}
	if err := versionDirs(root, "versions"); err != nil {
		return nil, err
	}
	vdir := filepath.Join(root, "versions")
	fi, err := os.Lstat(vdir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return paths, nil
		}
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a real directory", vdir)
	}
	if err := versionDirs(vdir, ""); err != nil {
		return nil, err
	}
	return paths, nil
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

// PluginHasData reports whether plugin id holds saved data of its own, which
// the uninstall dialog offers to delete along with the plugin. A failure to
// tell reads as "no data", so the dialog never promises a delete it cannot do.
func PluginHasData(id string) bool {
	ok, err := DataManager().HasData(id)
	return err == nil && ok
}

// PluginRetention reports the legal keep period (years, 0 = none) and its reason
// key that uninstalling plugin id would put on its data: the same rule
// UninstallPluginTree applies (manifest retention.keep_years, resolved for the
// shop's country, longest when the country is unreadable). unknown reports that
// the manifests could not be read (ut-docs#7240): uninstall then keeps the data
// with no end date, so the dialog must not offer a delete either. The uninstall
// dialog uses it to not offer a delete that data/delete would refuse with a 409.
func PluginRetention(ctx context.Context, db *sql.DB, pluginBaseDir, id string) (years int, reasonKey string, unknown bool) {
	if validatePluginID(id) != nil {
		return 0, "", false
	}
	country := ""
	if db != nil {
		if c, _, err := data.NewSettingsRepo(db).Get(ctx, data.StoreCountrySettingsKey); err == nil {
			country = c
		}
	}
	y, r, err := retentionFromTree(pluginBaseDir, id, country)
	return y, r, err != nil
}
