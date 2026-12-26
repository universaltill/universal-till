package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/buildinfo"
)

// Urgent safety fixes for payment plugins (ADR-0287; contract: ut-docs
// reference/contracts/plugin-urgent-updates-feed.md). The feed says which
// releases Universal Till marked as urgent. It is a hint, never a permission:
// VerifyUrgentRelease decides on the downloaded, signature-verified manifest.

const (
	// CanonicalTypePayment is the only type an urgent update may have.
	CanonicalTypePayment = "payment"

	urgentFeedPath     = "/v1/plugins/urgent-updates"
	urgentFeedMaxBytes = 1 << 20
	urgentReasonMax    = 500
)

// UrgentUpdate is one marked release.
type UrgentUpdate struct {
	ListingID     string    `json:"listing_id"`
	PluginID      string    `json:"plugin_id"`
	Version       string    `json:"version"`
	MinPOSVersion string    `json:"min_pos_version"`
	Reason        string    `json:"reason"`
	MarkedAt      time.Time `json:"marked_at"`
}

// FetchUrgentUpdates reads the marketplace's list. A marketplace without the
// route (404) has nothing urgent; any other failure is an error, so the
// caller keeps the list it has. Entries that cannot be used are dropped.
func FetchUrgentUpdates(ctx context.Context, client *http.Client, endpoint string) ([]UrgentUpdate, error) {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if endpoint == "" {
		return nil, fmt.Errorf("urgent updates: no marketplace address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+urgentFeedPath, nil)
	if err != nil {
		return nil, fmt.Errorf("urgent updates: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("urgent updates: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("urgent updates: marketplace answered %d", resp.StatusCode)
	}
	var body struct {
		Data *struct {
			Updates []UrgentUpdate `json:"updates"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, urgentFeedMaxBytes)).Decode(&body); err != nil {
		return nil, fmt.Errorf("urgent updates: %w", err)
	}
	if body.Data == nil {
		return nil, fmt.Errorf("urgent updates: answer without data")
	}
	out := make([]UrgentUpdate, 0, len(body.Data.Updates))
	for _, u := range body.Data.Updates {
		if u.ListingID == "" || ValidatePluginID(u.PluginID) != nil || ValidatePluginVersion(u.Version) != nil {
			continue
		}
		if !utf8.ValidString(u.Reason) {
			u.Reason = ""
		}
		if r := []rune(u.Reason); len(r) > urgentReasonMax {
			u.Reason = string(r[:urgentReasonMax])
		}
		out = append(out, u)
	}
	return out, nil
}

// UrgentCandidates are the marked releases of pluginID newer than installed
// and newer than floor ("" = none; the version a manager rolled back from),
// highest first.
func UrgentCandidates(feed []UrgentUpdate, pluginID, installed, floor string) []UrgentUpdate {
	var out []UrgentUpdate
	for _, u := range feed {
		if u.PluginID != pluginID || !VersionNewer(u.Version, installed) || (floor != "" && !VersionNewer(u.Version, floor)) {
			continue
		}
		out = append(out, u)
	}
	sort.SliceStable(out, func(i, j int) bool { return VersionNewer(out[i].Version, out[j].Version) })
	return out
}

// IsUrgent reports whether exactly this release is marked.
func IsUrgent(feed []UrgentUpdate, pluginID, version string) bool {
	for _, u := range feed {
		if u.PluginID == pluginID && u.Version == version {
			return true
		}
	}
	return false
}

// urgentHostVersion is the running till version; a var so a test can pin it.
var urgentHostVersion = func() string { return buildinfo.Version }

// TillCanRun reports whether this till is new enough for minVersion. A build
// without a release version (a source build) runs everything, like the
// catalogue does.
func TillCanRun(minVersion string) bool {
	host := strings.TrimPrefix(strings.TrimSpace(urgentHostVersion()), "v")
	if minVersion == "" || host == "" || host[0] < '0' || host[0] > '9' {
		return true
	}
	return compareVersions(strings.TrimPrefix(minVersion, "v"), host) <= 0
}

// AddedPermissions are the permission rows next declares and the installed
// manifest does not, sorted. It counts every declared row, also one that
// would only be stored and not granted: an update that installs by itself
// may not ask for anything new (ADR-0287).
func AddedPermissions(installed, next *Manifest) []string {
	have := map[string]bool{}
	for _, p := range installed.declaredPermissionRows() {
		have[p] = true
	}
	var out []string
	for _, p := range next.declaredPermissionRows() {
		if !have[p] {
			have[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// UrgentRefusal says why an urgent release may not install by itself.
type UrgentRefusal struct {
	// Code: "not_ours", "till_too_old", "permissions".
	Code   string
	Detail string
}

func (e *UrgentRefusal) Error() string { return "urgent update refused: " + e.Code + ": " + e.Detail }

// VerifyUrgentRelease decides whether next, a manifest already verified
// against the marketplace key and its package, may replace installed without
// a manager. nil = yes.
func VerifyUrgentRelease(installed, next *Manifest, want UrgentUpdate) error {
	refuse := func(code, format string, a ...any) error {
		return &UrgentRefusal{Code: code, Detail: fmt.Sprintf(format, a...)}
	}
	switch {
	case installed == nil || next == nil:
		return refuse("not_ours", "manifest missing")
	case next.ID != want.PluginID || next.ID != installed.ID || next.Version != want.Version:
		return refuse("not_ours", "got %s@%s, want %s@%s", next.ID, next.Version, want.PluginID, want.Version)
	case next.CanonicalType != CanonicalTypePayment || installed.CanonicalType != CanonicalTypePayment:
		return refuse("not_ours", "type %q is not payment", next.CanonicalType)
	case !VersionNewer(next.Version, installed.Version):
		return refuse("not_ours", "%s is not newer than %s", next.Version, installed.Version)
	case !IsFirstPartyRelease(next):
		return refuse("not_ours", "no valid publisher signature")
	case !TillCanRun(next.MinPOSVersion):
		return refuse("till_too_old", "needs till %s", next.MinPOSVersion)
	}
	if added := AddedPermissions(installed, next); len(added) > 0 {
		return refuse("permissions", "%s", strings.Join(added, ", "))
	}
	if changed := UrgentManifestChanges(installed, next); len(changed) > 0 {
		return refuse("permissions", "changes %s", strings.Join(changed, ", "))
	}
	return nil
}

// Manifest fields an urgent version may change freely: none of them changes
// what the plugin may do or how it keeps its data. min_pos_version is checked
// on its own (TillCanRun).
var urgentFreeFields = map[string]bool{
	"version": true, "name": true, "description": true, "website": true, "min_pos_version": true,
	"signature": true, "artifact_hash": true, "content_digest": true, "content_signature": true, "publisher_signature": true,
}

// Lists of rights an urgent version may shorten but never lengthen. Only the
// permissions: a hook, host or schedule that goes away changes what happens
// to a sale (a removed authorize hook lets a sale complete without
// authorisation), so those must stay identical (review R5).
var urgentShrinkFields = map[string]bool{"permissions": true}

// Lists in which an urgent version may not name an item twice (review R5).
var urgentNoDuplicateFields = map[string]bool{"permissions": true, "hooks": true}

// UrgentManifestChanges names the manifest fields (JSON keys, sorted) in which
// next could do more than installed, or keeps its data differently (reviewer
// H1 and M3 of ADR-0287). Empty = next may replace installed without a
// manager. Every field not named above must be identical, so a field added to
// the manifest later blocks until somebody decides it is harmless.
func UrgentManifestChanges(installed, next *Manifest) []string {
	a, errA := manifestFields(installed)
	b, errB := manifestFields(next)
	if errA != nil || errB != nil {
		return []string{"manifest"}
	}
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		if urgentFreeFields[k] {
			continue
		}
		switch {
		case k == "provider_permissions":
			if !subsetOf(providerRows(next), providerRows(installed)) {
				out = append(out, k)
			}
		case urgentNoDuplicateFields[k] && hasDuplicate(rawItems(b[k])):
			out = append(out, k)
		case urgentShrinkFields[k]:
			if !subsetOf(rawItems(b[k]), rawItems(a[k])) {
				out = append(out, k)
			}
		case string(a[k]) != string(b[k]):
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func manifestFields(m *Manifest) (map[string]json.RawMessage, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var out map[string]json.RawMessage
	return out, json.Unmarshal(raw, &out)
}

// rawItems is a JSON list as its items' canonical text; anything else is one item.
func rawItems(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return []string{string(raw)}
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, string(it))
	}
	return out
}

func hasDuplicate(items []string) bool {
	seen := map[string]bool{}
	for _, x := range items {
		if seen[x] {
			return true
		}
		seen[x] = true
	}
	return false
}

// urgentRawHarmless are manifest keys the Manifest struct does not read and
// that are known not to change what a plugin may do: its shipped languages
// and the countries it is offered in (review R6).
var urgentRawHarmless = map[string]bool{"locales": true, "countries": true}

// UrgentRawManifestChanged compares the raw manifest.json of the installed
// version and the urgent one on everything the Manifest struct does not read,
// at any depth: ParseManifest drops an unknown key, at the top or inside an
// entry, hook or setting, so UrgentManifestChanges cannot see it. Any
// difference in that unknown part refuses the urgent install, except the
// harmless top-level keys (review R6 and round 3).
func UrgentRawManifestChanged(installedDir, nextDir string) error {
	a, errA := unknownManifestPart(installedDir)
	b, errB := unknownManifestPart(nextDir)
	if errA != nil || errB != nil {
		return &UrgentRefusal{Code: "permissions", Detail: "manifest cannot be compared"}
	}
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var changed []string
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if !reflect.DeepEqual(a[k], b[k]) {
			changed = append(changed, k)
		}
	}
	if len(changed) > 0 {
		return &UrgentRefusal{Code: "permissions", Detail: "changes " + strings.Join(changed, ", ")}
	}
	return nil
}

// unknownManifestPart is the part of dir/manifest.json the Manifest struct
// does not read, without the harmless top-level keys, keyed by top-level key.
func unknownManifestPart(dir string) (map[string]any, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var whole any
	if err := json.Unmarshal(raw, &whole); err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	again, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var known any
	if err := json.Unmarshal(again, &known); err != nil {
		return nil, err
	}
	top, ok := whole.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("manifest is not an object")
	}
	for k := range urgentRawHarmless {
		delete(top, k)
	}
	out, _ := unknownPart(top, known).(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// unknownPart keeps what raw has and known (the same manifest after a parse
// and a marshal) does not: whole subtrees under unknown keys, and unknown keys
// inside known objects and list items. nil = nothing unknown.
func unknownPart(raw, known any) any {
	switch r := raw.(type) {
	case map[string]any:
		k, _ := known.(map[string]any)
		out := map[string]any{}
		for key, v := range r {
			kv, ok := k[key]
			if !ok {
				out[key] = v
				continue
			}
			if u := unknownPart(v, kv); u != nil {
				out[key] = u
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []any:
		k, _ := known.([]any)
		out := make([]any, len(r))
		found := false
		for i, v := range r {
			if i >= len(k) {
				out[i], found = v, true
				continue
			}
			if u := unknownPart(v, k[i]); u != nil {
				out[i], found = u, true
			}
		}
		if !found {
			return nil
		}
		return out
	}
	return nil
}

func providerRows(m *Manifest) []string {
	var out []string
	for key, hosts := range m.ProviderPermissions {
		for _, h := range hosts {
			out = append(out, key+"\x00"+h)
		}
	}
	return out
}

func subsetOf(small, big []string) bool {
	have := map[string]bool{}
	for _, x := range big {
		have[x] = true
	}
	for _, x := range small {
		if !have[x] {
			return false
		}
	}
	return true
}

// UrgentMigrationsChanged refuses an urgent version whose plugin data
// migrations (the files in the folder its db block names) differ from the
// installed version's: such a fix goes the manual way (reviewer M3).
func UrgentMigrationsChanged(installedDir, nextDir string, next *Manifest) error {
	if next == nil || next.DB == nil || next.DB.Migrations == "" {
		return nil
	}
	a, errA := migrationSums(installedDir, next.DB.Migrations)
	b, errB := migrationSums(nextDir, next.DB.Migrations)
	if errA != nil || errB != nil || !maps.Equal(a, b) {
		return &UrgentRefusal{Code: "permissions", Detail: "plugin data migrations differ"}
	}
	return nil
}

// migrationSums maps each file under dir/rel to its sha256. A missing folder
// is empty; any other read error fails.
func migrationSums(dir, rel string) (map[string]string, error) {
	root := filepath.Join(dir, filepath.FromSlash(rel))
	if !strings.HasPrefix(filepath.Clean(root), filepath.Clean(dir)+string(os.PathSeparator)) {
		return nil, fmt.Errorf("migrations folder %q leaves the package", rel)
	}
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if p == root && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipDir
			}
			return err
		}
		if e.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(root, p)
		sum := sha256.Sum256(raw)
		out[filepath.ToSlash(name)] = hex.EncodeToString(sum[:])
		return nil
	})
	return out, err
}
