package pages

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/devicepay"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Owner ruling 2026-12-16: core names no payment provider. Which provider
// takes a card tap on this device, and which plugin may be granted the tap
// permissions, come only from the active plugins' manifests: a payment entry
// whose config declares "tap": true (validated at install: the plugin holds
// device:tap_to_pay and is canonical_type payment) and names its broker
// provider in "provider".

// tapDecl is one active tap entry's declaration.
type tapDecl struct {
	PluginID string
	Method   string // the payment entry key
	Provider string // the entry config's "provider"
}

// tapDecls lists the active tap entries, in ListPaymentEntries' order. A
// read error lists nothing (fail closed).
func tapDecls(ctx context.Context, d *common.Deps) []tapDecl {
	if d == nil || d.Db == nil {
		return nil
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return nil
	}
	var out []tapDecl
	for _, e := range entries {
		if !plugins.IsTapEntryConfig(e.ConfigJSON) {
			continue
		}
		var c struct {
			Provider string `json:"provider"`
		}
		if json.Unmarshal([]byte(e.ConfigJSON), &c) != nil || !tapProviderRE.MatchString(c.Provider) {
			continue
		}
		out = append(out, tapDecl{PluginID: e.PluginID, Method: e.EntryKey, Provider: c.Provider})
	}
	return out
}

// tapChoiceSetting is this till's Tap to Pay plugin choice: "<plugin id>/<entry
// key>" of the tap entry a manager picked on the Tap to Pay settings page
// (ADR-0266 E266-1). Per till: it is this device's card tap.
const tapChoiceSetting = "card_readers.tap_entry"

// tapFirstPartyTTL bounds how long a passing first-party check is reused,
// for the same installed build (tapBuildKey), by page views, the 2 s status
// poll and the plugin_event port (each check re-hashes the package). Only a
// pass is cached: a "no" or an "unknown" is checked again on the next call.
// The Tap to Pay grant and choice always check fresh.
const tapFirstPartyTTL = 30 * time.Second

// tapFirstParty reports whether pluginID's installed release is Universal
// Till's own (ADR-0266 E266-1, Fable review 2026-12-16): its manifest verifies
// again now against the marketplace key and the package on disk, and
// plugins.IsFirstPartyRelease accepts its first-party publisher signature.
// The reserved id prefix alone is never enough. The tap pages ask it through
// tapFirstPartyCached; the plugin_event port does not use it (it needs the
// three-way verdict: tapFirstPartyVerdictCached). A var so a test can stand
// in for the signed package.
var tapFirstParty = tapFirstPartyVerified

func tapFirstPartyVerified(ctx context.Context, d *common.Deps, pluginID string) bool {
	return tapFirstPartyVerdict(ctx, d, pluginID) == firstPartyYes
}

// firstPartyVerdict tells a release verified as NOT first-party (final)
// from one that could not be verified right now (review I3).
type firstPartyVerdict int

const (
	// firstPartyUnknown: the package or manifest could not be read or did
	// not verify now (being replaced by an update reads the same as an
	// edited package), or the plugin has no active build.
	firstPartyUnknown firstPartyVerdict = iota
	firstPartyYes
	// firstPartyNo: no reserved id prefix, no marketplace key to verify
	// with, or a verified release without the first-party signature.
	firstPartyNo
)

func tapFirstPartyVerdict(ctx context.Context, d *common.Deps, pluginID string) firstPartyVerdict {
	if d == nil || d.Db == nil || d.Cfg == nil || !strings.HasPrefix(pluginID, plugins.FirstPartyIDPrefix) {
		return firstPartyNo
	}
	mv, err := plugins.NewManifestVerifier(enroll.Effective(d.Cfg).Marketplace.PublicKey)
	if err != nil {
		return firstPartyNo
	}
	m, ok, err := plugins.VerifiedManifestSettings(ctx, d.Db, mv, pluginID)
	if err != nil || !ok {
		return firstPartyUnknown
	}
	if plugins.IsFirstPartyRelease(m) {
		return firstPartyYes
	}
	return firstPartyNo
}

// tapFirstPartyVerdictFn is the check behind tapFirstPartyVerdictCached:
// the plugin_event port asks it once per event, on a cache miss, and acts on
// that one verdict (review S1). A var so a test can stand in for the package.
var tapFirstPartyVerdictFn = tapFirstPartyVerdict

// tapFirstPartyCache holds passing checks only (a refusal is never cached),
// keyed by plugin id, each for one installed build (tapBuildKey: an
// install, update or uninstall in between makes the entry miss; review I3);
// bounded by the number of tap entries, and cleared whole past
// tapFirstPartyCacheMax.
var tapFirstPartyCache = struct {
	sync.Mutex
	until map[string]time.Time
	build map[string]string
}{until: map[string]time.Time{}, build: map[string]string{}}

// tapBuildKey names the plugin's installed build: active version plus the
// manifest file's size and modification time ("" when unknown: no reuse).
func tapBuildKey(ctx context.Context, d *common.Deps, pluginID string) string {
	if d == nil || d.Db == nil {
		return ""
	}
	version, ok, err := data.NewPluginRepo(d.Db).GetActivePluginVersion(ctx, pluginID)
	if err != nil || !ok {
		return ""
	}
	base := filepath.Clean(paths.Plugins())
	path := filepath.Join(base, pluginID, version, "manifest.json")
	if !strings.HasPrefix(path, base+string(os.PathSeparator)) {
		return ""
	}
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return version + "|" + strconv.FormatInt(fi.Size(), 10) + "|" + strconv.FormatInt(fi.ModTime().UnixNano(), 10)
}

const tapFirstPartyCacheMax = 16

func tapFirstPartyCached(ctx context.Context, d *common.Deps, pluginID string, fresh bool) bool {
	now := time.Now()
	build := tapBuildKey(ctx, d, pluginID)
	if !fresh && build != "" {
		tapFirstPartyCache.Lock()
		u, ok := tapFirstPartyCache.until[pluginID]
		b := tapFirstPartyCache.build[pluginID]
		tapFirstPartyCache.Unlock()
		if ok && now.Before(u) && b == build {
			return true
		}
	}
	ok := tapFirstParty(ctx, d, pluginID)
	tapFirstPartyCache.Lock()
	defer tapFirstPartyCache.Unlock()
	if !ok || build == "" {
		delete(tapFirstPartyCache.until, pluginID)
		delete(tapFirstPartyCache.build, pluginID)
		return ok
	}
	if len(tapFirstPartyCache.until) >= tapFirstPartyCacheMax {
		tapFirstPartyCache.until = map[string]time.Time{}
		tapFirstPartyCache.build = map[string]string{}
	}
	tapFirstPartyCache.until[pluginID] = now.Add(tapFirstPartyTTL)
	tapFirstPartyCache.build[pluginID] = build
	return true
}

// tapFirstPartyVerdictCached is tapFirstPartyCached's verdict form: one
// tapFirstPartyVerdictFn call on a cache miss, and the same pass cache (a
// "yes" for this installed build is reused for tapFirstPartyTTL).
func tapFirstPartyVerdictCached(ctx context.Context, d *common.Deps, pluginID string) firstPartyVerdict {
	now := time.Now()
	build := tapBuildKey(ctx, d, pluginID)
	if build != "" {
		tapFirstPartyCache.Lock()
		u, ok := tapFirstPartyCache.until[pluginID]
		b := tapFirstPartyCache.build[pluginID]
		tapFirstPartyCache.Unlock()
		if ok && now.Before(u) && b == build {
			return firstPartyYes
		}
	}
	v := tapFirstPartyVerdictFn(ctx, d, pluginID)
	tapFirstPartyCache.Lock()
	defer tapFirstPartyCache.Unlock()
	if v != firstPartyYes || build == "" {
		delete(tapFirstPartyCache.until, pluginID)
		delete(tapFirstPartyCache.build, pluginID)
		return v
	}
	if len(tapFirstPartyCache.until) >= tapFirstPartyCacheMax {
		tapFirstPartyCache.until = map[string]time.Time{}
		tapFirstPartyCache.build = map[string]string{}
	}
	tapFirstPartyCache.until[pluginID] = now.Add(tapFirstPartyTTL)
	tapFirstPartyCache.build[pluginID] = build
	return firstPartyYes
}

// value is the tap entry's choice value ("<plugin id>/<entry key>"; a plugin
// id never holds "/").
func (t tapDecl) value() string { return t.PluginID + "/" + t.Method }

// tapEligible lists the active tap entries whose plugin is a first-party
// release (tapFirstParty). fresh skips the cache (grant, choice).
func tapEligible(ctx context.Context, d *common.Deps, fresh bool) []tapDecl {
	var out []tapDecl
	for _, t := range tapDecls(ctx, d) {
		if tapFirstPartyCached(ctx, d, t.PluginID, fresh) {
			out = append(out, t)
		}
	}
	return out
}

// tapChoice is the tap entry Tap to Pay uses on this till (ADR-0266 E266-1):
// with one eligible entry, that one (preselected); with several, only the one
// a manager chose (tapChoiceSetting), never "the first"; with none, none.
// needsChoice is true when several are eligible and none (still eligible) is
// chosen. A read error of the choice is "not chosen" (fail closed).
func tapChoice(ctx context.Context, d *common.Deps, fresh bool) (decl tapDecl, eligible []tapDecl, needsChoice bool) {
	eligible = tapEligible(ctx, d, fresh)
	switch len(eligible) {
	case 0:
		return tapDecl{}, nil, false
	case 1:
		return eligible[0], eligible, false
	}
	chosen := ""
	if d.Settings != nil {
		if v, _, err := d.Settings.Get(ctx, tapChoiceSetting); err == nil {
			chosen = strings.TrimSpace(v)
		}
	}
	for _, t := range eligible {
		if chosen != "" && t.value() == chosen {
			return t, eligible, false
		}
	}
	return tapDecl{}, eligible, true
}

// tapEntryLabels maps each active payment entry's choice value to
// "<plugin name>: <entry label>" for the choice list (plugin data, not core
// copy). A read error maps nothing (the entry key is shown instead).
func tapEntryLabels(ctx context.Context, d *common.Deps) map[string]string {
	out := map[string]string{}
	if d == nil || d.Db == nil {
		return out
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return out
	}
	for _, e := range entries {
		label := strings.TrimSpace(e.PluginName)
		if l := strings.TrimSpace(e.Label); l != "" {
			if label != "" {
				label += ": "
			}
			label += l
		}
		out[tapDecl{PluginID: e.PluginID, Method: e.EntryKey}.value()] = label
	}
	return out
}

// tapSetupDecl is the tap entry the Tap to Pay settings page prepares
// (tapChoice). ok=false when there is none or a choice is still needed.
func tapSetupDecl(ctx context.Context, d *common.Deps) (tapDecl, bool) {
	t, _, _ := tapChoice(ctx, d, false)
	return t, t.PluginID != ""
}

// wireTapProviders makes devicepay's allow-list the providers the active
// plugins declare a tap entry for.
func wireTapProviders(d *common.Deps) {
	devicepay.SetProviderSource(func(provider string) bool {
		for _, t := range tapDecls(context.Background(), d) {
			if t.Provider == provider {
				return true
			}
		}
		return false
	})
}
