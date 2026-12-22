package plugins

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0121 §2 (ut-docs#3155): the plugin ABI a till implements, and the
// validation of the ABI-3 manifest fields. The fields parse today so the
// signing contract and the marketplace can carry them; the host functions
// that act on them land in ADR-0121 build cards 4–9.

const (
	// DefaultWasmABI is the ABI of a manifest without `wasm_abi` — the host
	// functions every till ships today.
	DefaultWasmABI = 2
	// MaxSupportedWasmABI is the newest ABI this till implements. A plugin
	// asking for more is refused, never loaded half-working. The build card
	// that completes the ABI-3 host functions raises it to 3.
	MaxSupportedWasmABI = 2
)

// EffectiveWasmABI is the manifest's ABI with the default applied.
func (m *Manifest) EffectiveWasmABI() int {
	if m.WasmABI == 0 {
		return DefaultWasmABI
	}
	return m.WasmABI
}

// Default resource requests (ADR-0121 §2) for a limit the manifest omits.
const (
	defaultLimitMemoryMB   = 64
	defaultLimitStorageMB  = 50
	defaultLimitHTTPBodyMB = 8
	// A long call (ADR-0121 §8) gets the platform ceiling unless it asks
	// for less: the ADR names no lower default.
	defaultLimitLongCallS = 300
)

// limitCeilings returns the platform ceilings for goos (ADR-0121 §2
// "Platform ceilings"; host constants, never manifest-overridable).
func limitCeilings(goos string) ManifestLimits {
	if goos == "android" || goos == "ios" {
		return ManifestLimits{MemoryMB: 128, StorageMB: 512, HTTPBodyMB: 32, LongCallS: 300}
	}
	return ManifestLimits{MemoryMB: 256, StorageMB: 2048, HTTPBodyMB: 64, LongCallS: 300}
}

// EffectiveLimits returns the limits the host grants on goos: each request
// (0 = default) clamped to the platform ceiling. It never mutates the
// manifest — the signed bytes are the request as published.
func (m *Manifest) EffectiveLimits(goos string) ManifestLimits {
	var req ManifestLimits
	if m.Limits != nil {
		req = *m.Limits
	}
	ceil := limitCeilings(goos)
	pick := func(v, def, max int) int {
		if v <= 0 {
			v = def
		}
		if v > max {
			v = max
		}
		return v
	}
	return ManifestLimits{
		MemoryMB:   pick(req.MemoryMB, defaultLimitMemoryMB, ceil.MemoryMB),
		StorageMB:  pick(req.StorageMB, defaultLimitStorageMB, ceil.StorageMB),
		HTTPBodyMB: pick(req.HTTPBodyMB, defaultLimitHTTPBodyMB, ceil.HTTPBodyMB),
		LongCallS:  pick(req.LongCallS, defaultLimitLongCallS, ceil.LongCallS),
	}
}

// contentSlots are the core content slots of ADR-0121 §7, in its order.
// A new slot needs an ADR amendment and a core release.
var contentSlots = []string{
	"item.edit.actions",
	"reports.panels",
	"setup.wizard.steps",
	"eod.footer",
	"settings.sections",
	"admin.pages",
	ProvidersSlot,
}

// ProvidersSlot is the payments.providers content slot (ADR-0121 s7
// amendment, 2026-12-15): a card on Settings > Payments > Card readers for
// each installed payment plugin that declares it. Only a plugin whose
// canonical_type is payment may fill it.
const ProvidersSlot = "payments.providers"

// ContentSlots returns a copy of the core content slots, in ADR order --
// what core draws (internal/pages plugin_slot.go, ut-docs#3872).
func ContentSlots() []string {
	return append([]string(nil), contentSlots...)
}

func isContentSlot(s string) bool {
	for _, c := range contentSlots {
		if s == c {
			return true
		}
	}
	return false
}

// minScheduleEveryS is the shortest schedule interval (ADR-0121 §8: "min
// 30 s, jittered"). A shorter one is refused, not silently stretched.
const minScheduleEveryS = 30

// coreEventRoots are the first segments of core's own events and Ask
// points. ADR-0121 §2: a plugin can never raise a core event. A plugin's
// own namespace is its manifest id (2026-10-03 amendment, ut-docs#3329):
// a schedule event must start with `<id>.`, and validatePluginID refuses an
// id whose first segment is one of these roots. The core-root check on a
// schedule event stays as a second, clearer guard.
// Every root of a core Publish/Ask event name and every NewEventBus
// eventModes key must be here (TestCoreEventsHaveReservedRoots). ut-cloud
// pkg/manifest mirrors this map (TestCoreEventRootsMirrorPOS) — land both
// sides together.
var coreEventRoots = map[string]bool{
	"agent": true, "basket": true, "catalog": true, "charge": true,
	"cloud": true, "cloudsync": true, "customer": true, "device": true,
	"eod": true, "erp": true, "export": true, "fiscal": true,
	"fiscaldevice": true, "fiscalregister": true, "hardware": true,
	"import": true, "inventory": true, "kitchen": true, "loyalty": true,
	"orders": true, "payment": true, "payments": true, "plugin": true,
	"plugins": true, "receipt": true, "reconcile": true, "report": true,
	"reports": true, "sale": true, "sales": true, "shift": true,
	"shifts": true, "stock": true, "sync": true, "system": true,
	"tax": true, "tips": true, "till": true, "ui": true, // till.* is core's (till.drawer.no_sale, ut-docs#5758)
}

var (
	// scheduleEventRe: at least two dot-separated lower-case segments
	// (`com.universaltill.tax-de.tse_retry.tick`). Segments allow `-` so
	// any plugin id is a valid event prefix (own-id rule, ut-docs#3329).
	scheduleEventRe = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)+$`)
	// migrationsDirRe: the characters a migrations directory may use.
	migrationsDirRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	// coreViewNameRe: a versioned core read view (ADR-0121 §5),
	// `sales.by_day.v1`.
	coreViewNameRe = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*\.v[1-9][0-9]*$`)
	// pluginViewNameRe: a plugin's own view document name (`ask.home`).
	pluginViewNameRe = regexp.MustCompile(`^[a-z0-9_]+([.-][a-z0-9_]+)*$`)
	// localeKeyRe: a locale key from the plugin's own bundle.
	localeKeyRe = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*$`)
)

// validateABI3Fields refuses a manifest whose ADR-0121 §2 fields are
// malformed or that needs an ABI this till does not implement. Called by
// ParseManifest and ManifestVerifier.VerifyManifest.
func validateABI3Fields(m *Manifest) error {
	switch {
	case m.WasmABI < 0 || m.WasmABI == 1:
		return fmt.Errorf("manifest wasm_abi %d is not a plugin ABI (omit it, or use %d..%d)", m.WasmABI, DefaultWasmABI, MaxSupportedWasmABI)
	case m.WasmABI > MaxSupportedWasmABI:
		return fmt.Errorf("plugin %q needs plugin ABI %d; this till supports up to %d — update the till to install it", m.ID, m.WasmABI, MaxSupportedWasmABI)
	}

	if l := m.Limits; l != nil {
		for _, f := range []struct {
			name string
			v    int
		}{{"memory_mb", l.MemoryMB}, {"storage_mb", l.StorageMB}, {"http_body_mb", l.HTTPBodyMB}, {"long_call_s", l.LongCallS}} {
			if f.v < 0 {
				return fmt.Errorf("manifest limits.%s must not be negative (got %d)", f.name, f.v)
			}
		}
	}

	for i, s := range m.Schedules {
		switch err := checkPluginEventName(m.ID, s.Event); {
		case errors.Is(err, errEventNameMalformed):
			return fmt.Errorf("manifest schedules[%d].event %q must be dot-separated lower-case segments, like <plugin-id>.<name>", i, s.Event)
		case errors.Is(err, errEventNameCoreRoot):
			root, _, _ := strings.Cut(s.Event, ".")
			return fmt.Errorf("manifest schedules[%d].event %q is in core's %q namespace; a plugin may not raise core events (ADR-0121 §2)", i, s.Event, root)
		case errors.Is(err, errEventNameForeign):
			return fmt.Errorf("manifest schedules[%d].event %q must start with this plugin's own id (%q) — ADR-0121 §2", i, s.Event, m.ID+".")
		}
		if s.EveryS < minScheduleEveryS {
			return fmt.Errorf("manifest schedules[%d].every_s must be at least %d (got %d)", i, minScheduleEveryS, s.EveryS)
		}
		if s.JitterS < 0 || s.JitterS > s.EveryS {
			return fmt.Errorf("manifest schedules[%d].jitter_s must be between 0 and every_s (got %d)", i, s.JitterS)
		}
	}

	if m.DB != nil {
		if err := validateMigrationsDir(m.DB.Migrations); err != nil {
			return err
		}
	}

	if r := m.Retention; r != nil {
		if r.KeepYears < 0 {
			return fmt.Errorf("manifest retention.keep_years must not be negative (got %d)", r.KeepYears)
		}
		if r.ReasonKey != "" && !localeKeyRe.MatchString(r.ReasonKey) {
			return fmt.Errorf("manifest retention.reason_key %q is not a locale key", r.ReasonKey)
		}
		if err := validateKeepYearsByCountry(r); err != nil {
			return err
		}
	}

	seen := make(map[string]bool, len(m.ViewsUsed))
	for _, v := range m.ViewsUsed {
		if !coreViewNameRe.MatchString(v) {
			return fmt.Errorf("manifest views_used %q is not a versioned view name like sales.by_day.v1", v)
		}
		if seen[v] {
			return fmt.Errorf("manifest views_used %q more than once", v)
		}
		seen[v] = true
	}

	if err := validateRecordsForward(m); err != nil {
		return err
	}
	// ut-docs#7246: both install paths run validateABI3Fields.
	if err := validateShopTypes(m); err != nil {
		return err
	}
	if err := validateConnect(m); err != nil {
		return err
	}
	if err := validateCloudRecords(m); err != nil {
		return err
	}
	if err := validateLinkHosts(m); err != nil {
		return err
	}

	for _, e := range m.Entries {
		if e.View != "" && !pluginViewNameRe.MatchString(e.View) {
			return fmt.Errorf("manifest entry %q view %q must be lower-case letters, digits, '_', '.' or '-'", e.Key, e.View)
		}
		if e.Slot != "" && !isContentSlot(e.Slot) {
			return fmt.Errorf("manifest entry %q slot %q is not a content slot (allowed: %s)", e.Key, e.Slot, strings.Join(contentSlots, "|"))
		}
		if e.Slot == ProvidersSlot && m.CanonicalType != "payment" {
			return fmt.Errorf("manifest entry %q: slot %q is only for a plugin whose canonical_type is payment", e.Key, e.Slot)
		}
	}
	if err := validatePageEntryUploads(m.Entries); err != nil {
		return err
	}
	if err := validatePageEntryOverlayOnly(m.Entries); err != nil {
		return err
	}
	return validateButtonOpensView(m.Entries)
}

// validateButtonOpensView (ADR-0149 §6, ut-docs#3699): opens_view is
// button-only, and names the view of one of the same manifest's page
// entries that the overlay can serve -- a route under /plugin/ outside
// every reserved prefix (the overlay asks that route, ADR-0121 §7) and
// no content slot (a slot entry's route is gated by its host screen,
// ut-docs#3973, which the overlay is not). Static, so ParseManifest,
// the verifier, PersistManifest and Rollback all run it.
func validateButtonOpensView(entries []ManifestEntry) error {
	if err := validateButtonCoreActions(entries); err != nil {
		return err
	}
	for _, e := range entries {
		if e.OpensView == "" {
			continue
		}
		if e.Type != "button" {
			return fmt.Errorf("manifest entry %q: opens_view is only allowed on a button entry (type %q)", e.Key, e.Type)
		}
		if !pluginViewNameRe.MatchString(e.OpensView) {
			return fmt.Errorf("manifest entry %q opens_view %q must be lower-case letters, digits, '_', '.' or '-'", e.Key, e.OpensView)
		}
		if _, ok := overlayPageEntry(entries, e.OpensView); !ok {
			return fmt.Errorf("manifest entry %q opens_view %q names no page entry of this plugin with that view, a /plugin/ route and no slot", e.Key, e.OpensView)
		}
	}
	return nil
}

// overlayPageEntry returns the page entry among entries whose view is
// view and which the overlay can serve (validateButtonOpensView's rule).
func overlayPageEntry(entries []ManifestEntry, view string) (ManifestEntry, bool) {
	for _, p := range entries {
		if p.Type != "page" || p.View != view || !isOverlayServable(p) {
			continue
		}
		return p, true
	}
	return ManifestEntry{}, false
}

// isOverlayServable: a page entry the sell-screen overlay can serve -- a
// route under /plugin/ outside every reserved prefix and no content slot.
func isOverlayServable(p ManifestEntry) bool {
	if p.Slot != "" || !strings.HasPrefix(p.Route, "/plugin/") {
		return false
	}
	_, reserved := ReservedPageRoutePrefix(p.Route)
	return !reserved
}

// validatePageEntryOverlayOnly (ut-docs#7487): a page entry's
// config.overlay_only is a JSON boolean on a page entry. When true the page
// has no menu tile and no direct route, so it is only useful (and only
// allowed) when a same-manifest button opens its view in the sell-screen
// overlay. false means the same as absent. Config is part of the signed
// manifest, so no signing change follows (same as config.upload_max_mb).
// Static, so ParseManifest, the verifier, PersistManifest and Rollback all
// run it.
func validatePageEntryOverlayOnly(entries []ManifestEntry) error {
	for _, e := range entries {
		raw, present := e.Config["overlay_only"]
		if !present {
			continue
		}
		on, isBool := raw.(bool)
		if !isBool {
			return fmt.Errorf("manifest entry %q config.overlay_only must be true or false", e.Key)
		}
		if e.Type != "page" {
			return fmt.Errorf("manifest entry %q: config.overlay_only is only allowed on a page entry (type %q)", e.Key, e.Type)
		}
		if !on {
			continue
		}
		if e.View == "" {
			return fmt.Errorf("manifest entry %q config.overlay_only needs a view", e.Key)
		}
		if e.Slot != "" {
			return fmt.Errorf("manifest entry %q config.overlay_only cannot fill a content slot", e.Key)
		}
		if !isOverlayServable(e) {
			return fmt.Errorf("manifest entry %q config.overlay_only needs a route under /plugin/ outside every reserved prefix", e.Key)
		}
		if e.Key == DocsEntryKey {
			return fmt.Errorf("manifest entry %q config.overlay_only is not allowed on the %q entry (its Docs button would lead to a refusal)", e.Key, DocsEntryKey)
		}
		opened := false
		for _, b := range entries {
			if b.Type == "button" && b.OpensView == e.View {
				opened = true
				break
			}
		}
		if !opened {
			return fmt.Errorf("manifest entry %q config.overlay_only needs a button entry of this plugin with opens_view %q", e.Key, e.View)
		}
	}
	return nil
}

// MaxUploadMaxMB bounds a page entry's config.upload_max_mb (ut-docs#3793).
const MaxUploadMaxMB = 32

// validatePageEntryUploads: a page entry's config.upload_max_mb — the
// largest file, in MiB, its plugin view's file fields accept (ADR-0121 §7,
// ut-docs#3793) — is an integer 1..MaxUploadMaxMB when present. Static, so
// ParseManifest, the verifier, PersistManifest and Rollback all run it.
// Config is part of the signed manifest, so no signing change follows.
func validatePageEntryUploads(entries []ManifestEntry) error {
	for _, e := range entries {
		if e.Type != "page" {
			continue
		}
		raw, ok := e.Config["upload_max_mb"]
		if !ok {
			continue
		}
		if _, ok := UploadMaxMBValue(raw); !ok {
			return fmt.Errorf("manifest entry %q config.upload_max_mb must be an integer 1..%d (got %v)", e.Key, MaxUploadMaxMB, raw)
		}
	}
	return nil
}

// UploadMaxMBValue reads a config.upload_max_mb value as decoded from JSON:
// an integer 1..MaxUploadMaxMB, or false.
func UploadMaxMBValue(raw any) (int, bool) {
	var f float64
	switch v := raw.(type) {
	case float64:
		f = v
	case int:
		f = float64(v)
	case int64:
		f = float64(v)
	case json.Number:
		n, err := v.Float64()
		if err != nil {
			return 0, false
		}
		f = n
	default:
		return 0, false
	}
	if f != math.Trunc(f) || f < 1 || f > MaxUploadMaxMB {
		return 0, false
	}
	return int(f), true
}

// validateMigrationsDir requires a relative, forward-slash path that stays
// inside the plugin's code tree after cleaning.
func validateMigrationsDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("manifest db.migrations is required when db is declared")
	}
	if !migrationsDirRe.MatchString(dir) {
		return fmt.Errorf("manifest db.migrations %q must be a relative path with '/' separators", dir)
	}
	clean := path.Clean(dir)
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || clean == "." {
		return fmt.Errorf("manifest db.migrations %q must be a directory inside the plugin", dir)
	}
	return nil
}

// maxRecordsNames caps records_forward.collections and .snapshots each.
const maxRecordsNames = 8

// validateRecordsForward (ut-docs#3697): collection and snapshot names are
// ^[a-z][a-z0-9_]{0,31}$, unique, at most 8 each; the field, or a
// plugin.records.received.ask hook, needs the records:sync permission. A
// manifest with neither is untouched.
func validateRecordsForward(m *Manifest) error {
	hasPerm := slices.Contains(m.Permissions, RecordsSyncPermission)
	if rf := m.RecordsForward; rf != nil {
		if !hasPerm {
			return fmt.Errorf("manifest records_forward needs the %s permission", RecordsSyncPermission)
		}
		for _, f := range []struct {
			field string
			names []string
		}{{"collections", rf.Collections}, {"snapshots", rf.Snapshots}} {
			if len(f.names) > maxRecordsNames {
				return fmt.Errorf("manifest records_forward.%s lists %d names; at most %d", f.field, len(f.names), maxRecordsNames)
			}
			seen := make(map[string]bool, len(f.names))
			for _, n := range f.names {
				if !data.RecordCollectionRe.MatchString(n) {
					return fmt.Errorf("manifest records_forward.%s %q must match %s", f.field, n, data.RecordCollectionRe)
				}
				if seen[n] {
					return fmt.Errorf("manifest records_forward.%s %q more than once", f.field, n)
				}
				seen[n] = true
			}
		}
	}
	for _, h := range m.Hooks {
		if h.Event == RecordsReceivedEvent && !hasPerm {
			return fmt.Errorf("manifest hook %q needs the %s permission", RecordsReceivedEvent, RecordsSyncPermission)
		}
	}
	return nil
}

// maxKeepYearsByCountry bounds the map a manifest may carry.
const maxKeepYearsByCountry = 64

var retentionCountryKeyRe = regexp.MustCompile(`^([A-Z]{2}|\*)$`)

// validateKeepYearsByCountry checks retention.keep_years_by_country
// (ut-docs#3708): it needs keep_years > 0 (the longest period and the
// fallback), keys are upper-case ISO alpha-2 or "*", values are 0..keep_years.
func validateKeepYearsByCountry(r *ManifestRetention) error {
	if len(r.KeepYearsByCountry) == 0 {
		return nil
	}
	if r.KeepYears <= 0 {
		return fmt.Errorf("manifest retention.keep_years_by_country requires retention.keep_years > 0 (the longest period)")
	}
	if len(r.KeepYearsByCountry) > maxKeepYearsByCountry {
		return fmt.Errorf("manifest retention.keep_years_by_country has %d keys (max %d)", len(r.KeepYearsByCountry), maxKeepYearsByCountry)
	}
	for k, v := range r.KeepYearsByCountry {
		if !retentionCountryKeyRe.MatchString(k) {
			return fmt.Errorf("manifest retention.keep_years_by_country key %q must be an upper-case ISO 3166-1 alpha-2 code or \"*\"", k)
		}
		if v < 0 || v > r.KeepYears {
			return fmt.Errorf("manifest retention.keep_years_by_country[%q] = %d must be between 0 and keep_years (%d)", k, v, r.KeepYears)
		}
	}
	return nil
}

// CoreActionPrefix marks a button entry's target_action as a core action
// (owner 2026-12-22): the till runs its own, gated action for the button
// instead of publishing an event. The plugin only places the button.
const CoreActionPrefix = "core:"

// CoreActionNoSale opens the cash drawer through the till's own No Sale
// (cash_adjustment, manager PIN, counted and audited; ut-docs#2558).
const CoreActionNoSale = "core:no_sale"

// coreActions is every core action a button may name.
var coreActions = map[string]bool{CoreActionNoSale: true}

// validateButtonCoreActions: a "core:" target_action names a known core
// action, sits on a button, and is not combined with opens_view. Runs with
// validateButtonOpensView (ParseManifest, the verifier, PersistManifest,
// Rollback).
func validateButtonCoreActions(entries []ManifestEntry) error {
	for _, e := range entries {
		if !strings.HasPrefix(e.TargetAction, CoreActionPrefix) {
			continue
		}
		if !coreActions[e.TargetAction] {
			return fmt.Errorf("manifest entry %q target_action %q names no core action this till knows", e.Key, e.TargetAction)
		}
		if e.Type != "button" {
			return fmt.Errorf("manifest entry %q: a core action target_action is only allowed on a button entry (type %q)", e.Key, e.Type)
		}
		if e.OpensView != "" {
			return fmt.Errorf("manifest entry %q: a core action button cannot also set opens_view", e.Key)
		}
	}
	return nil
}
