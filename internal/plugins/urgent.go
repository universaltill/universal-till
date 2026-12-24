package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
	return nil
}
