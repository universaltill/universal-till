package plugins

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/universaltill/universal-till/catimport"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/uislot"
)

// Manifest represents the plugin.json schema
type Manifest struct {
	ID          string `json:"id"`          // e.g. "com.example.loyalty"
	Name        string `json:"name"`        // Human-readable name
	Version     string `json:"version"`     // Semver e.g. "1.0.0"
	Description string `json:"description"` // Short description
	Author      string `json:"author"`
	Website     string `json:"website"`
	Entrypoint  string `json:"entrypoint"` // Executable path or module (deprecated, use Executable)
	Executable  string `json:"executable"` // Executable filename (marketplace standard)
	Runtime     string `json:"runtime"`    // go|wasm|node|python|native

	// Marketplace fields (T016 - 009-cloud-marketplace)
	CanonicalType string `json:"canonical_type"`  // one of CanonicalTypes (see manifest_verifier.go)
	DeviceArch    string `json:"device_arch"`     // linux/amd64, darwin/arm64, any
	MinPOSVersion string `json:"min_pos_version"` // Minimum POS version required
	Signature     string `json:"signature"`       // Ed25519 signature of manifest (hex)
	ArtifactHash  string `json:"artifact_hash"`   // SHA256 of the plugin artifact
	// Signed content digest (ADR-0165, ut-docs#4546): ContentDigest covers
	// every file in the package but manifest.json (ComputeContentDigest);
	// ContentSignature is the marketplace's signature over the manifest
	// with the digest kept. Both omitempty, so Signature's canonical bytes
	// are unchanged for tills without this change.
	ContentDigest    string `json:"content_digest,omitempty"`
	ContentSignature string `json:"content_signature,omitempty"`
	// PublisherSignature (ADR-0266 E266-1): Universal Till's first-party
	// publisher key's Ed25519 signature (hex) over the manifest with
	// content_digest kept and the three signatures emptied, so it covers the
	// whole package. omitempty and emptied in every marketplace canonical
	// form, so a manifest without it signs and verifies exactly as before.
	// Checked only by IsFirstPartyRelease.
	PublisherSignature string `json:"publisher_signature,omitempty"`

	// Entries: pages, buttons, popups, etc.
	Entries []ManifestEntry `json:"entries,omitempty"`

	// Settings: configuration keys
	Settings []ManifestSetting `json:"settings,omitempty"`

	// Hooks: event subscriptions
	Hooks []ManifestHook `json:"hooks,omitempty"`

	// Permissions: requested capabilities
	Permissions []string `json:"permissions,omitempty"`

	// ProviderPermissions (ut-docs#7838, ADR-0226 amendment 2026-12-03):
	// {"<provider key>": ["net:<host>"]}, counting only while the shop's
	// selected signing provider equals the key and its environment is the one
	// the host belongs to (permission_provider.go). omitempty, so a manifest without it
	// marshals byte-identically and old signatures verify; ut-cloud's
	// signing.CanonicalManifest must mirror it right after permissions.
	ProviderPermissions map[string][]string `json:"provider_permissions,omitempty"`

	// Provides names what this plugin IS, from a closed set
	// (manifest_provides.go, ADR-0129 §2), so core finds a plugin by
	// capability instead of by hard-coded ID. Markets scopes where it is
	// for (ISO 3166-1 alpha-2, upper case; empty = every market, ADR-0129
	// §3) — never where it is mandated. Both omitempty: a manifest without
	// them marshals byte-identically to before, so old signatures verify.
	// ut-cloud's internal/signing.CanonicalManifest must mirror both (same
	// position, same tags) or the marketplace signer strips them.
	Provides []string `json:"provides,omitempty"`
	Markets  []string `json:"markets,omitempty"`

	// ADR-0121 §2 (ut-docs#3155): the ABI-3 fields. All omitempty, so a
	// manifest without them marshals byte-identically to before and old
	// signatures verify. Validated in manifest_abi3.go at both install
	// paths. ut-cloud's internal/signing.CanonicalManifest must mirror
	// every one (same position, same tags), and the nested types too.
	WasmABI   int                `json:"wasm_abi,omitempty"` // 0 = DefaultWasmABI
	Limits    *ManifestLimits    `json:"limits,omitempty"`   // requests; see EffectiveLimits
	Schedules []ManifestSchedule `json:"schedules,omitempty"`
	DB        *ManifestDB        `json:"db,omitempty"`
	Retention *ManifestRetention `json:"retention,omitempty"`
	ViewsUsed []string           `json:"views_used,omitempty"`

	// Plugin settings form v2 (ADR-0121 amendment, ut-docs#4156): S1 tabs,
	// S5 Test connection buttons and the S7 setup flow. All omitempty, so a
	// manifest without them marshals byte-identically to before and old
	// signatures verify. Validated in settings_v2.go at both install paths.
	// ut-cloud's internal/signing.CanonicalManifest must mirror every one
	// (same position, same tags), and the nested types too.
	SettingsTabs  []ManifestSettingsTab  `json:"settings_tabs,omitempty"`
	SettingsTests []ManifestSettingsTest `json:"settings_tests,omitempty"`
	SettingsSetup *ManifestSettingsSetup `json:"settings_setup,omitempty"`
	// Actions are the per-till actions my. can start (settings_actions.go,
	// ADR-0214 D6, ut-docs#7436). omitempty; mirrored in CanonicalManifest.
	Actions []ManifestAction `json:"actions,omitempty"`

	// Sales channels (ADR-0169, ut-docs#4759): where the plugin runs, and
	// the adapter block of a `channel` plugin (manifest_channel.go). All
	// omitempty, so a manifest without them marshals byte-identically to
	// before and old signatures verify. Hosts absent means ["till"].
	// ut-cloud's internal/signing.CanonicalManifest must mirror every one
	// (same position, same tags), and the nested types too.
	Hosts           []string         `json:"hosts,omitempty"`
	ChannelContract int              `json:"channel_contract,omitempty"`
	Channel         *ManifestChannel `json:"channel,omitempty"`

	// RecordsForward (ut-docs#3697, ADR-0149 §3): the collections a plugin
	// may forward to the main till and the snapshot collections it may
	// publish; needs the records:sync permission. omitempty, so a manifest
	// without it marshals byte-identically to before and old signatures
	// verify. ut-cloud's internal/signing.CanonicalManifest must mirror it
	// (same position, same tags), and the nested type too.
	RecordsForward *ManifestRecordsForward `json:"records_forward,omitempty"`

	// ShopTypes (ut-docs#7246, ADR-0149 item 5, ADR-0121 §2): the ADR-0026
	// shop types the plugin is built for. A hint for the setup suggestion and
	// the marketplace listing; never gates an install. Signed, omitempty, so a
	// manifest without it marshals byte-identically to before. ut-cloud's
	// internal/signing.CanonicalManifest must mirror it (last field, same
	// tag). Values are checked by validateShopTypes. Contract:
	// reference/contracts/plugin-shop-types.md.
	ShopTypes []string `json:"shop_types,omitempty"`

	// TestOnly (ADR-0215 amendment 2026-11-30 item 10, ut-docs#6988): the
	// plugin is built against a fake or uncertified platform. It is never
	// listed in the production marketplace and release tills refuse to
	// install it (enforced in the install path, not here: this is only the
	// signed field). Signed, omitempty, so a manifest without it marshals
	// byte-identically to before and old signatures verify. ut-cloud's
	// internal/signing.CanonicalManifest must mirror it (last field, same
	// tag). It can only restrict, never grant.
	TestOnly bool `json:"test_only,omitempty"`

	// MigrateSettings: one-time copies of core settings keys into this plugin's
	// own settings beyond a setting's legacy_key (legacy_key.go). Signed,
	// omitempty; sits between TestOnly and LinkHosts. ut-cloud's
	// signing.CanonicalManifest must mirror it at that position.
	MigrateSettings []ManifestSettingMigration `json:"migrate_settings,omitempty"`

	// LinkHosts: the hosts the plugin's `link` view components may point at
	// (exact hosts or one leading "*." label; see manifest_link_hosts.go).
	// Signed, omitempty, so a manifest without it marshals byte-identically
	// to before. ut-cloud's internal/signing.CanonicalManifest must mirror it
	// (last field, same tag).
	LinkHosts []string `json:"link_hosts,omitempty"`

	// Connect: the provider connection descriptor (provider framework). Core
	// never interprets it: it is carried, size-checked, signed and handed to the
	// cloud, which validates it. Signed, omitempty (ut-cloud's
	// signing.CanonicalManifest ends with LinkHosts, Connect, CloudRecords).
	Connect json.RawMessage `json:"connect,omitempty"`

	// CloudRecords: the cloud_records block (ADR-0270 §1, ut-docs#8637):
	// what a first-party plugin may ask core to upload to its cloud host.
	// Parsed by CloudRecordsBlock(), checked by validateCloudRecords. Signed,
	// omitempty, LAST field, after Connect: a manifest without it marshals
	// byte-identically to before. ut-cloud's signing.CanonicalManifest must
	// mirror it (same tag, same position).
	CloudRecords json.RawMessage `json:"cloud_records,omitempty"`
}

// ManifestRecordsForward names the plugin-records collections (and snapshot
// collections) a plugin declares. Names: ^[a-z][a-z0-9_]{0,31}$, at most 8
// each, unique.
type ManifestRecordsForward struct {
	Collections []string `json:"collections,omitempty"`
	Snapshots   []string `json:"snapshots,omitempty"`
}

// ManifestLimits are a plugin's resource requests (ADR-0121 §2). 0 means
// the platform default; the host clamps each to its platform ceiling
// (EffectiveLimits) and never writes the result back into the manifest.
type ManifestLimits struct {
	MemoryMB   int `json:"memory_mb,omitempty"`
	StorageMB  int `json:"storage_mb,omitempty"`
	HTTPBodyMB int `json:"http_body_mb,omitempty"`
	LongCallS  int `json:"long_call_s,omitempty"`
}

// ManifestSchedule is a periodic tick the host raises for the plugin
// (ADR-0121 §8; the scheduler is build card 9).
type ManifestSchedule struct {
	Event   string `json:"event"`
	EveryS  int    `json:"every_s"`
	JitterS int    `json:"jitter_s,omitempty"`
}

// ManifestDB declares the plugin's own SQLite database (ADR-0121 §4):
// Migrations is a directory inside the plugin's code tree.
type ManifestDB struct {
	Migrations string `json:"migrations"`
}

// ManifestRetention is how long the plugin's own data must be kept
// (ADR-0121 §4), with a locale key explaining why.
//
// KeepYears is the longest period and the fallback. KeepYearsByCountry
// (ut-docs#3708, ADR-0121 §8 amendment) optionally shortens it per shop
// country: ISO 3166-1 alpha-2 upper-case keys, "*" for any other country,
// every value at most KeepYears. A till that does not know the field ignores
// it and holds for KeepYears (over-retains, never under-retains). ut-cloud's
// signing mirror (signing.CanonicalRetention) must carry the field too, or the
// signer drops it from the signed bytes.
type ManifestRetention struct {
	KeepYears int    `json:"keep_years"`
	ReasonKey string `json:"reason_key,omitempty"`
	// KeepYearsByCountry is LAST on purpose: ut-cloud's CanonicalRetention
	// declares it last and the signed bytes follow field order
	// (TestCanonicalManifestMirrorsPOS).
	KeepYearsByCountry map[string]int `json:"keep_years_by_country,omitempty"`
}

// ManifestEntry represents a UI/integration entry
type ManifestEntry struct {
	Type  string `json:"type"`  // page|button|popup|payment|device|etc.
	Key   string `json:"key"`   // unique within plugin
	Label string `json:"label"` // display name
	// IconPath is BUTTON-ONLY: a real on-disk file path served by
	// internal/pages/plugin_icons.go's traversal-guarded route (from
	// data.ButtonEntryRow.IconPath). type:"page" entries never read this
	// field — they use IconName below. Kept distinct on purpose (ut-docs#1734)
	// so one field never means "file path" for one entry type and
	// "closed-set name" for another.
	IconPath string `json:"icon_path,omitempty"`
	// IconName is PAGE-ONLY (ut-docs#1734, follow-up from #1722): a plugin's
	// declared default menu-tile icon for a type:"page" entry, which must be
	// one of httpx.IconNames() — validated at install time by
	// validatePageEntryIcon. Never a file path (that's IconPath, button-only,
	// above). A `layout` plugin cannot re-icon this tile today: Decision H
	// amendments may only key core menu destinations
	// (uislot.ParseAmendmentsJSON refuses any other key at install), and a
	// page whose route collides with a core key renders as that core entry.
	// Should plugin tiles ever become amendable, uislot.Resolve already lets
	// the amendment win and keeps this default as IconFallback.
	//
	// ut-cloud's internal/signing.CanonicalEntry must mirror this field
	// (same position, same tag) or the marketplace signer strips it.
	IconName      string                 `json:"icon_name,omitempty"`
	SortOrder     int                    `json:"sort_order,omitempty"`
	ParentPageKey string                 `json:"parent_page_key,omitempty"` // for buttons/popups
	MenuGroup     string                 `json:"menu_group,omitempty"`      // for pages
	Route         string                 `json:"route,omitempty"`           // for pages
	TargetAction  string                 `json:"target_action,omitempty"`   // for buttons
	TriggerEvent  string                 `json:"trigger_event,omitempty"`   // for popups/hooks
	Config        map[string]interface{} `json:"config,omitempty"`          // arbitrary JSON

	// Entities/FileFormats declare what an import/export entry handles
	// (ut-docs#599): Entities names the data sets the entry covers (e.g.
	// "items", "categories", "tax_codes", "stock", "customers", "sales") —
	// the import dispatcher only forwards entities the entry both declares
	// here AND holds the matching "<entity>:write" grant for. FileFormats
	// lists accepted file extensions/formats (e.g. ".bkp", ".csv",
	// ".xlsx") for pickers/validation. Both optional — every other entry
	// type simply omits them.
	Entities    []string `json:"entities,omitempty"`
	FileFormats []string `json:"file_formats,omitempty"`
	// Source is IMPORT-ONLY (ADR-0161, ut-docs#4429): "api" marks an entry
	// that pulls from another system over its API instead of reading an
	// uploaded file — POST /api/data/import then takes no file, and the
	// plugin hands rows back through import_rows_submit. "file" (ADR-0164
	// §2, ut-docs#4526) marks a file-rows entry: it parses the uploaded
	// file in the import sandbox (file + rows + log only, no network, no
	// settings or secrets) and hands rows back the same way, so the same
	// .wasm also runs in ut-cloud's import host. "" = a legacy file entry
	// (ut-docs#599: it answers counts, never rows). validateImportEntrySource.
	// ut-cloud's CanonicalEntry must mirror it (same position, same tag) or
	// the marketplace signer strips it.
	Source string `json:"source,omitempty"`
	// FileHeaders is FILE-ROWS-ONLY (ADR-0164 §2, ut-docs#4526): the
	// column names that identify this system's export. A file is offered
	// to the entry when its extension is one of FileFormats AND its header
	// row holds every one of these (trimmed, case-insensitive) —
	// FileClaims. Required when FileFormats names a generic spreadsheet
	// extension (genericSheetFormats), so no plugin claims every .csv.
	// ut-cloud's CanonicalEntry must mirror it.
	FileHeaders []string `json:"file_headers,omitempty"`

	// View names the plugin view this entry renders and Slot the core
	// content slot it fills (ADR-0121 §7; one of contentSlots). Both
	// optional; ut-cloud's CanonicalEntry mirrors them.
	View string `json:"view,omitempty"`
	Slot string `json:"slot,omitempty"`
	// OpensView is BUTTON-ONLY (ADR-0149 §6, ut-docs#3699): the view of
	// one of the plugin's own page entries that pressing the button opens
	// in the sell-screen overlay, instead of publishing an event
	// (validateButtonOpensView). ut-cloud's CanonicalEntry mirrors it.
	OpensView string `json:"opens_view,omitempty"`
}

// entryConfigJSON renders the config_json blob persisted for one manifest
// entry: the author's arbitrary Config map, plus the typed Entities/
// FileFormats declarations folded in under fixed keys ("entities",
// "file_formats") so they survive into plugin_entries without a schema
// change and can be read back by data.PluginRepo.ListImportEntries. The
// typed fields win over same-named Config keys — the declared schema field
// is the contract, not a config convention. Returns "" when there is
// nothing to persist (matches the previous behaviour for config-less
// entries). Used by both PersistManifest and Rollback so the two persist
// paths cannot drift.
//
// ADR-0121 §7 (ut-docs#3160): View is folded under "view" (read back as
// data.PageEntryRow.View) and Slot under "content_slot" -- not "slot",
// which is a layout entry's own config key (uislot.ParseAmendmentsJSON).
func entryConfigJSON(e ManifestEntry) string {
	if len(e.Config) == 0 && len(e.Entities) == 0 && len(e.FileFormats) == 0 && e.Source == "" && len(e.FileHeaders) == 0 && e.View == "" && e.Slot == "" && e.OpensView == "" {
		return ""
	}
	m := make(map[string]interface{}, len(e.Config)+5)
	for k, v := range e.Config {
		m[k] = v
	}
	// ut-docs#3699: "opens_view" is only ever the typed, validated field;
	// a config key of that name never reaches the button row.
	delete(m, "opens_view")
	if e.OpensView != "" {
		m["opens_view"] = e.OpensView
	}
	if len(e.Entities) > 0 {
		m["entities"] = e.Entities
	}
	if len(e.FileFormats) > 0 {
		m["file_formats"] = e.FileFormats
	}
	// ADR-0161: "source" is only ever the typed, validated field.
	delete(m, "source")
	if e.Source != "" {
		m["source"] = e.Source
	}
	// ADR-0164 §2: likewise "file_headers" (trimmed, as validated).
	delete(m, "file_headers")
	if hs := trimmedFileHeaders(e.FileHeaders); len(hs) > 0 {
		m["file_headers"] = hs
	}
	if e.View != "" {
		m["view"] = e.View
	}
	if e.Slot != "" {
		m["content_slot"] = e.Slot
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// entryIconColumn resolves what goes into plugin_entries.icon_path for one
// manifest entry (ut-docs#1734): that column is generic TEXT already, and
// rather than a schema change, a type:"page" entry's closed-set IconName is
// persisted there, while every other entry type keeps persisting its
// file-path IconPath verbatim (unaffected by the new page-only field). Used
// by both PersistManifest and Rollback so their two independent
// ManifestEntry -> data.PluginEntryRow conversion loops cannot drift on this
// field the way entryConfigJSON above prevents drift on Config.
func entryIconColumn(e ManifestEntry) string {
	if e.Type == "page" {
		return e.IconName
	}
	return e.IconPath
}

// ManifestSetting represents a configuration key
type ManifestSetting struct {
	Key          string      `json:"key"`
	DefaultValue interface{} `json:"default_value,omitempty"`
	Scope        string      `json:"scope,omitempty"` // global|register|user
	// Type is ""|SettingTypeSecret|SettingTypeEndpoint. "secret" (ADR-0082)
	// masks the value on the settings page and seals it at rest, regardless
	// of the key name; "endpoint" (ADR-0121 §2) only accepts an http(s) URL
	// when an operator saves it (ValidEndpointURL). Validated in
	// ParseManifest; see secret_settings.go. Settings form v2 adds text,
	// bool, number, percent, money, list and map (settings_v2.go).
	Type string `json:"type,omitempty"`
	// Settings-form metadata (ut-docs#2832, choice_settings.go): Label and
	// Help are i18n keys (the plugin's own locales or core's) the settings
	// page shows instead of the raw key; Options are a `type: "choice"`
	// setting's allowed values, rendered as a dropdown; ShowWhen shows the
	// field only while another setting holds one of the listed values. All
	// omitempty so manifests signed before these fields existed still
	// verify; ut-cloud's CanonicalSetting mirrors them.
	Label    string                    `json:"label,omitempty"`
	Help     string                    `json:"help,omitempty"`
	Options  []ManifestSettingOption   `json:"options,omitempty"`
	ShowWhen *ManifestSettingCondition `json:"show_when,omitempty"`
	// Settings form v2 (ADR-0121 amendment S1–S6, ut-docs#4156,
	// settings_v2.go): Tab names a settings_tabs id; Required/Min/Max/
	// MaxLen/Placeholder are S2 constraints (Min/Max in the type's stored
	// unit: bps for percent, minor units for money); Fields/TitleField/
	// MinItems/MaxItems describe a `list`'s records (S3, one level);
	// MapOver/Value a `map` (S4); OptionsAsk/DependsOn a choice filled by
	// the plugin (S5); Guide/GuideURL/Paste/Notice are S6 guidance. All
	// omitempty; ut-cloud's CanonicalSetting mirrors them.
	Tab         string                   `json:"tab,omitempty"`
	Required    bool                     `json:"required,omitempty"`
	Min         *int64                   `json:"min,omitempty"`
	Max         *int64                   `json:"max,omitempty"`
	MaxLen      int                      `json:"max_len,omitempty"`
	Placeholder string                   `json:"placeholder,omitempty"`
	Fields      []ManifestSetting        `json:"fields,omitempty"`      // list
	TitleField  string                   `json:"title_field,omitempty"` // list
	MinItems    int                      `json:"min_items,omitempty"`   // list
	MaxItems    int                      `json:"max_items,omitempty"`   // list
	MapOver     string                   `json:"map_over,omitempty"`    // map
	Value       *ManifestSettingMapValue `json:"value,omitempty"`       // map
	OptionsAsk  bool                     `json:"options_ask,omitempty"`
	DependsOn   []string                 `json:"depends_on,omitempty"`
	Guide       string                   `json:"guide,omitempty"`
	GuideURL    string                   `json:"guide_url,omitempty"`
	Paste       bool                     `json:"paste,omitempty"`
	Notice      string                   `json:"notice,omitempty"`
	// ADR-0214 (ut-docs#6969): how the setting is reported to my. SecretLast4
	// lets a `type: "secret"` setting's value of 16+ characters report its
	// last four; Report=false withholds a non-secret value from the report
	// (nil = true). Both additive and omitempty; ut-cloud's CanonicalSetting
	// mirrors them. The report never carries a secret value.
	SecretLast4 bool  `json:"secret_last4,omitempty"`
	Report      *bool `json:"report,omitempty"`
	// ADR-0214 D3 (ut-docs#7435): a change to this setting raises a notice on
	// the till and an email to the shop owner. Top-level, global or
	// register scope, scalar settings only. ut-cloud's CanonicalSetting mirrors it.
	NotifyOnChange bool `json:"notify_on_change,omitempty"`
	// LegacyKey names a core settings key this setting replaces (legacy_key.go):
	// on install or update, when this setting is unset (or still its default) and
	// the core key has a value, core copies the value in once. Top-level, global
	// scope, non-secret only. ut-cloud's CanonicalSetting mirrors it.
	LegacyKey string `json:"legacy_key,omitempty"`
}

// ManifestSettingOption is one allowed value of a `type: "choice"` setting:
// Value is what gets stored, Label the i18n key shown for it.
type ManifestSettingOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// ManifestSettingCondition shows a setting only while the setting named Key
// holds one of In.
type ManifestSettingCondition struct {
	Key string   `json:"key"`
	In  []string `json:"in"`
}

// ManifestSettingMapValue is the per-record value of a `type: "map"`
// setting (S4): one scalar kind (SettingMapValueTypes) with that kind's
// constraints.
type ManifestSettingMapValue struct {
	Type    string                  `json:"type"`
	Min     *int64                  `json:"min,omitempty"`
	Max     *int64                  `json:"max,omitempty"`
	MaxLen  int                     `json:"max_len,omitempty"`
	Options []ManifestSettingOption `json:"options,omitempty"`
}

// ManifestSettingsTab is one settings tab (S1), in display order: Label and
// Help are i18n keys; ShowWhen hides the whole tab like a field's.
type ManifestSettingsTab struct {
	ID       string                    `json:"id"`
	Label    string                    `json:"label"`
	Help     string                    `json:"help,omitempty"`
	ShowWhen *ManifestSettingCondition `json:"show_when,omitempty"`
}

// ManifestSettingsTest is a Test connection button (S5), answered by the
// plugin's ui.settings.test.ask: on a tab, or (Record) in each list
// record's panel.
type ManifestSettingsTest struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Tab    string `json:"tab,omitempty"`
	Record bool   `json:"record,omitempty"`
}

// ManifestSettingsSetup is the plugin's re-runnable setup flow (S7).
type ManifestSettingsSetup struct {
	Steps []ManifestSettingsSetupStep `json:"steps"`
}

// ManifestSettingsSetupStep is one setup screen: Fields name top-level
// setting keys; Test names a non-record settings_tests id run after the
// step saves.
type ManifestSettingsSetupStep struct {
	Title  string   `json:"title"`
	Help   string   `json:"help,omitempty"`
	Fields []string `json:"fields"`
	Test   string   `json:"test,omitempty"`
}

// ManifestHook represents an event subscription
type ManifestHook struct {
	Event    string                 `json:"event"`  // e.g. "sale.completed"
	Action   string                 `json:"action"` // e.g. "loyalty.awardPoints"
	Priority int                    `json:"priority,omitempty"`
	Config   map[string]interface{} `json:"config,omitempty"`
}

// ParseManifest reads plugin.json and returns a Manifest struct
func ParseManifest(r io.Reader) (*Manifest, error) {
	var m Manifest
	if err := json.NewDecoder(r).Decode(&m); err != nil {
		return nil, fmt.Errorf("parse manifest json: %w", err)
	}

	// Basic validation
	if m.ID == "" {
		return nil, fmt.Errorf("manifest missing required field: id")
	}
	if m.Name == "" {
		return nil, fmt.Errorf("manifest missing required field: name")
	}
	if m.Version == "" {
		return nil, fmt.Errorf("manifest missing required field: version")
	}
	if err := validatePluginID(m.ID); err != nil {
		return nil, err
	}
	if err := validatePluginVersion(m.Version); err != nil {
		return nil, err
	}
	// Asset-only plugins (runtime "none", e.g. themes) ship no executable, so
	// entrypoint is only required for runnable runtimes.
	if m.Entrypoint == "" && m.Runtime != "none" {
		return nil, fmt.Errorf("manifest missing required field: entrypoint")
	}
	if m.Runtime == "" {
		// ut-docs#2891: the old default was "go" — the out-of-process
		// runtime, the most privileged one — so a manifest that merely
		// forgot the field ran unsandboxed. Older signed manifests rely on
		// a default, so it is now the sandbox, which fails closed if the
		// entrypoint is not a wasm module.
		m.Runtime = defaultManifestRuntime
		warnDefaultRuntimeOnce(m.ID)
	}
	// Entry types must be in the canonical taxonomy — fail here with a clear
	// message instead of a DB CHECK-constraint error at persist time.
	for _, e := range m.Entries {
		if !isValidCanonicalType(e.Type) {
			return nil, fmt.Errorf("manifest entry %q has invalid type %q (allowed: %s)",
				e.Key, e.Type, strings.Join(CanonicalTypes, "|"))
		}
	}
	// Setting types likewise (ADR-0082, ADR-0121 §2, ut-docs#4156): see
	// isValidSettingType — an unknown value is a typo that would otherwise silently
	// leave a credential unsealed at rest, so it fails here, not at persist
	// time.
	for _, s := range m.Settings {
		if !isValidSettingType(s.Type) {
			return nil, fmt.Errorf("manifest setting %q has invalid type %q (allowed: %s)",
				s.Key, s.Type, allowedSettingTypes())
		}
	}
	if err := validateLegacyKeys(&m); err != nil {
		return nil, err
	}
	// Settings-form metadata (ut-docs#2832): choice options, label/help
	// keys, show_when; and the v2 form (ut-docs#4156): tabs, constraints,
	// list/map, asked options, guidance, tests and setup.
	if err := validateSettingForm(&m); err != nil {
		return nil, err
	}
	if err := validateSettingsV2(&m); err != nil {
		return nil, err
	}
	// An "endpoint"-typed setting's default_value, if present and non-empty,
	// must itself be a valid http(s) URL (ut-docs#3552) — PersistManifest
	// persists it unchecked otherwise.
	if err := validateSettingDefaults(&m); err != nil {
		return nil, err
	}
	// Setting-bound grants (ut-docs#2899) must be well-formed and name keys
	// this manifest declares.
	if err := validateSettingBoundPermissions(&m); err != nil {
		return nil, err
	}
	// Validation-data grants (ut-docs#3226) name one exact host; a malformed
	// or wildcard form is refused rather than silently matching nothing.
	if err := validateValidationPermissions(&m); err != nil {
		return nil, err
	}
	// Every other permission must be a shape core recognises (ut-docs#3328,
	// ADR-0121 §2) — an unknown string would otherwise be persisted and
	// offered to an operator for granting while nothing ever checks it.
	if err := validatePermissions(&m); err != nil {
		return nil, err
	}
	// provides/markets are closed-set (ADR-0129): a typo would otherwise
	// silently match nothing, so it fails here.
	if err := validateProvidesAndMarkets(&m); err != nil {
		return nil, err
	}
	if err := validateABI3Fields(&m); err != nil {
		return nil, err
	}
	// Sales-channel fields (ADR-0169): hosts, channel_contract, channel.
	if err := validateChannelFields(&m); err != nil {
		return nil, err
	}
	// Report plugins are data only (ADR-0280 §3.4).
	if err := validateReportManifest(&m); err != nil {
		return nil, err
	}
	if err := validateRelayRefundRefs(&m); err != nil {
		return nil, err
	}

	return &m, nil
}

// relayRefundRefRe is a JSON pointer of 1 to 4 plain segments; core reads it
// in the refund envelope's body (paybroker.refundReference).
var relayRefundRefRe = regexp.MustCompile(`^(/[A-Za-z0-9_]{1,64}){1,4}$`)

// validateRelayRefundRefs refuses a payment entry whose connect.relay_refund.ref
// names nothing: not a plain pointer, or a "/params/" ref without exactly one
// name (ut-docs#8587). An entry without relay_refund is not checked.
func validateRelayRefundRefs(m *Manifest) error {
	for _, e := range m.Entries {
		connect, _ := e.Config["connect"].(map[string]interface{})
		rr, present := connect["relay_refund"]
		if !present {
			continue
		}
		obj, _ := rr.(map[string]interface{})
		ref, _ := obj["ref"].(string)
		bad := !relayRefundRefRe.MatchString(ref)
		if name, isParam := strings.CutPrefix(ref, "/params/"); isParam && (name == "" || strings.Contains(name, "/")) {
			bad = true
		}
		if ref == "/params" {
			bad = true
		}
		if bad {
			return fmt.Errorf("manifest entry %q: connect.relay_refund.ref %q must be a JSON pointer or /params/<name>", e.Key, ref)
		}
	}
	return nil
}

// ComputeSHA256 calculates the SHA256 checksum of a file.
//
// The two shipped paths that produce a bundle hash on the way in compute it
// inline while streaming the bytes they already have in hand
// (DownloadManager.Download hashes as it writes the .part file, Exporter
// hashes the tar.gz as it writes it). The one shipped path that re-hashes a
// finished file on disk — ManifestVerifier.VerifyArtifact
// (manifest_verifier.go), wired into installBundleFile by ut-docs#2241 to
// re-check a staged bundle right before extraction — calls this directly
// (ut-docs#2398; it used to carry its own duplicate open/io.Copy/sha256/hex
// loop). It is also the independent "hash the file on disk" oracle the
// streaming hashes are checked against (exporter_test.go, and
// internal/pages' plugins_store_api_test.go across the package boundary),
// plus its own TestComputeSHA256* cases, which ut-docs'
// pos-acceptance-matrix.md cites.
func ComputeSHA256(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("open file: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash file: %w", err)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// reservedTenderSentinelKeys are the literal strings pos.deriveTenderType
// can itself produce (zero payments -> "unknown"; 2+ distinct method IDs on
// one sale -> "split"), after normalizing every method ID the same way
// deriveTenderType does before it compares or returns one:
// strings.ToLower(strings.TrimSpace(...)). Any display code that renders a
// sale's derived tender type (e.g. a future locale-translation lookup for
// these two literal values) has to treat them as meaning "no payment"/
// "mixed payments", not as a real payment method — so a plugin payment key
// matching either, in any case, would let that derived state collide with,
// and potentially be mislabeled as, the plugin's own tender (ut-docs#1617).
// Reserved unconditionally: nothing about a specific plugin makes the
// collision safe.
var reservedTenderSentinelKeys = map[string]bool{
	"unknown": true,
	"split":   true,
}

// PersistManifest saves the manifest to database tables
// validatePaymentEntryKeys enforces ADR-0031's install-time half for every
// path that writes plugin_entries type='payment' (PersistManifest AND
// Rollback — a legacy on-disk manifest can carry keys that predate
// validation). Keys must be non-empty, whitespace-clean, contain no ':'
// (reserved namespace separator), and not collide with a non-plugin tender
// or another plugin's payment key. Labels (payment_methods.name is also
// UNIQUE) get the same collision check — ut-docs#16, ADR-0031's documented
// residual: without this, two tenders wanting the same label hard-failed
// the sync at every startup instead of getting a clear install-time error.
// The plugin's own keys/labels never self-conflict, so reinstall/upgrade
// pass. Labels must also be non-empty and unique WITHIN this manifest
// (ut-docs#168): FindPaymentNameConflicts only ever compares a candidate
// label against OTHER plugins' rows, so two sibling entries sharing one
// label — or an entry with an empty Label — previously installed cleanly
// and then silently lost one entry at sync time with no error and no
// warning, since neither case is a cross-plugin collision.
//
// Keys must also be unique WITHIN this manifest (ut-docs#363) — unlike the
// label case, this was never a silent-data-loss bug (plugin_entries has a
// real UNIQUE(plugin_id, key) constraint, so PersistManifest already failed
// and rolled back the whole transaction), but the caller saw the raw SQLite
// constraint message instead of a clean, actionable one naming the key like
// every check above. Checked here so the message is consistent and the DB
// round-trip is skipped for a mistake that's already fully knowable from
// the manifest alone.
func validatePaymentEntryKeys(ctx context.Context, repo *data.PluginRepo, tx *sql.Tx, pluginID string, entries []ManifestEntry) error {
	var paymentKeys, paymentNames []string
	seenKeys := make(map[string]bool, len(entries))
	seenLabels := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.Type != "payment" {
			continue
		}
		if e.Key == "" {
			return fmt.Errorf("payment entry has an empty key")
		}
		if e.Key != strings.TrimSpace(e.Key) {
			return fmt.Errorf("payment entry key %q has surrounding whitespace", e.Key)
		}
		if strings.Contains(e.Key, ":") {
			return fmt.Errorf("payment entry key %q must not contain ':'", e.Key)
		}
		// ut-docs#1811: FindPaymentKeyConflicts (plugin_repo.go) compares
		// candidate keys against existing ones with SQLite's default
		// case-sensitive TEXT collation, so a differently-cased key (e.g.
		// "OKC" alongside an existing "okc") would otherwise install
		// cleanly as a distinct tender instead of being caught as a
		// conflict, silently fragmenting reporting.
		if e.Key != strings.ToLower(e.Key) {
			return fmt.Errorf("payment entry key %q must be lowercase", e.Key)
		}
		if reservedTenderSentinelKeys[strings.ToLower(e.Key)] {
			return fmt.Errorf("payment entry key %q is reserved for the till's own \"no payment\"/\"mixed payments\" tender-type label — pick a different key", e.Key)
		}
		if seenKeys[e.Key] {
			return fmt.Errorf("payment entry key %q is used by more than one entry in this manifest — pick distinct keys", e.Key)
		}
		seenKeys[e.Key] = true
		if strings.TrimSpace(e.Label) == "" {
			return fmt.Errorf("payment entry %q has an empty label", e.Key)
		}
		if seenLabels[e.Label] {
			return fmt.Errorf("payment entry label %q is used by more than one entry in this manifest — pick distinct labels", e.Label)
		}
		seenLabels[e.Label] = true
		paymentKeys = append(paymentKeys, e.Key)
		paymentNames = append(paymentNames, e.Label)
	}
	if len(paymentKeys) == 0 {
		return nil
	}
	conflicts, err := repo.FindPaymentKeyConflicts(ctx, tx, pluginID, paymentKeys)
	if err != nil {
		return fmt.Errorf("check payment key conflicts: %w", err)
	}
	if len(conflicts) > 0 {
		c := conflicts[0]
		switch {
		case c.Owner == "":
			return fmt.Errorf("payment entry key %q collides with an existing built-in or shop-configured tender — pick a plugin-specific key", c.Key)
		case !c.OwnerInstalled:
			return fmt.Errorf("payment entry key %q belongs to plugin %s, which is no longer installed — its tender row is retained for sales history; reinstall it or pick a different key", c.Key, c.Owner)
		default:
			return fmt.Errorf("payment entry key %q is already provided by plugin %s — pick a different key", c.Key, c.Owner)
		}
	}
	nameConflicts, err := repo.FindPaymentNameConflicts(ctx, tx, pluginID, paymentNames)
	if err != nil {
		return fmt.Errorf("check payment name conflicts: %w", err)
	}
	if len(nameConflicts) == 0 {
		return nil
	}
	c := nameConflicts[0]
	switch {
	case c.Owner == "":
		return fmt.Errorf("payment entry label %q collides with an existing built-in or shop-configured tender's name — pick a distinct label", c.Key)
	case !c.OwnerInstalled:
		return fmt.Errorf("payment entry label %q belongs to plugin %s, which is no longer installed — its tender row is retained for sales history; reinstall it or pick a different label", c.Key, c.Owner)
	default:
		return fmt.Errorf("payment entry label %q is already used by plugin %s — pick a distinct label", c.Key, c.Owner)
	}
}

// validatePageEntryKeys enforces the install-time half of ut-docs#472:
// internal/plugins.Manager.MenuPlugins (and the /ext/{key} dispatch it
// backs) is keyed by bare entry key across ALL plugins, so an unchecked
// collision between two plugins' type:"page" entries silently overwrites
// one plugin's menu tile/route with another's — no error, no warning.
// Called from both PersistManifest and Rollback, same shape as
// validatePaymentEntryKeys, including the same key-format hygiene checks
// (non-empty, no surrounding whitespace, no ':' — the reserved namespace
// separator) applied to every type:"page" entry, docs included, since a
// malformed key is invalid regardless of the collision exemption below.
//
// DocsEntryKey ("docs", ADR-0037) is EXEMPT from the cross-plugin
// collision check specifically (not the format checks above): a docs
// entry never enters MenuPlugins (loadMenuEntries skips it explicitly)
// and the Docs-button feature looks docs entries up per plugin ID
// (plugins_page.go's docsRouteByPlugin), not by bare key — so two plugins
// both using key:"docs" never collide via MenuPlugins/GET /ext/{key} in
// any live code path today, and rejecting on it would break the very
// convention ADR-0037 asks every plugin author to reuse verbatim. This is
// an implementation decision for the MenuPlugins namespace specifically,
// not a resolution of ADR-0037's own "Not decided here" footnote (a
// different question — a single plugin's manifest declaring two docs
// entries — already prevented by the DB's UNIQUE(plugin_id, key)
// constraint); that footnote stays open for the docs author to settle in
// the ADR itself. Plugins can also still collide on a shared docs
// *route* rather than key (internal/pages/plugin_page.go's /plugin/{...}
// dispatch matches by route, first-row-wins) — a distinct gap, filed
// separately rather than folded into this key-collision fix.
//
// Only type:"page" is checked — it's the only entry type ListMenuEntries
// feeds into MenuPlugins. A within-manifest duplicate page key (two
// entries in the SAME manifest sharing a key) is out of scope here, same
// as it was for payment keys before ut-docs#363: the DB's existing
// UNIQUE(plugin_id, key) constraint already rejects it, just with a raw
// SQLite error rather than a clean one — unchanged by this fix.
func validatePageEntryKeys(ctx context.Context, repo *data.PluginRepo, tx *sql.Tx, pluginID string, entries []ManifestEntry) error {
	var checkKeys []string
	for _, e := range entries {
		if e.Type != "page" {
			continue
		}
		if e.Key == "" {
			return fmt.Errorf("page entry has an empty key")
		}
		if e.Key != strings.TrimSpace(e.Key) {
			return fmt.Errorf("page entry key %q has surrounding whitespace", e.Key)
		}
		if strings.Contains(e.Key, ":") {
			return fmt.Errorf("page entry key %q must not contain ':'", e.Key)
		}
		// ut-docs#1812: FindPageKeyConflicts (plugin_repo.go) compares
		// candidate keys against existing ones with SQLite's default
		// case-sensitive TEXT collation, so a differently-cased key (e.g.
		// "Docs2" alongside an existing "docs2") would otherwise install
		// cleanly as a distinct menu entry instead of being caught as a
		// conflict — the same gap ut-docs#1811 fixed for payment keys.
		if e.Key != strings.ToLower(e.Key) {
			return fmt.Errorf("page entry key %q must be lowercase", e.Key)
		}
		// A setup card (ProvidersSlot) has no menu tile either: core addresses
		// it by plugin and key, and ADR-0266 gives every payment plugin the key
		// "setup". Counting it kept a shop from having two of them.
		if e.Key == DocsEntryKey || e.Slot == ProvidersSlot {
			continue
		}
		checkKeys = append(checkKeys, e.Key)
	}
	if len(checkKeys) == 0 {
		return nil
	}
	conflicts, err := repo.FindPageKeyConflicts(ctx, tx, pluginID, checkKeys, ProvidersSlot)
	if err != nil {
		return fmt.Errorf("check page key conflicts: %w", err)
	}
	if len(conflicts) == 0 {
		return nil
	}
	c := conflicts[0]
	return fmt.Errorf("page entry key %q is already provided by plugin %s — pick a different key", c.Key, c.Owner)
}

// validatePageEntryRoutes enforces the install-time guard for ut-docs#499: a
// second, independent namespace from validatePageEntryKeys above.
// internal/pages/plugin_page.go's findPageEntry resolves GET /plugin/… by
// matching route against ListPageEntries' rows and returning the first hit
// (ORDER BY sort_order, plugin_id, key) — unguarded, so two plugins
// declaring *different* keys but the *same* route both install cleanly, and
// whichever sorts first silently serves every request to that route; the
// second plugin's page (its Docs button included) opens the first plugin's
// content instead, with no error and no signal to either author or the shop
// owner.
//
// Unlike validatePageEntryKeys, there is no docs exemption here: ADR-0037
// has every docs entry declare its own route ("/plugin/<its-usual-route>"),
// so two plugins sharing a route — key:"docs" or otherwise — is always a
// genuine authoring conflict, never the expected shape.
//
// A page entry with no route (Route == "") isn't dispatchable via
// findPageEntry at all — it can't collide, so it's skipped rather than
// checked or rejected.
//
// Routes must also be unique WITHIN this manifest (independent review
// finding, ut-docs#499): unlike page entry keys, plugin_entries has no
// unique constraint on route, so two entries in the SAME manifest
// declaring distinct keys but the same route would otherwise install
// cleanly — the identical silent-shadowing bug this whole check exists to
// close, just intra-plugin instead of cross-plugin. Checked the same way
// validatePaymentEntryKeys' seenKeys/seenLabels catches the analogous
// within-manifest case for payment entries.
//
// A route under a core-reserved namespace (reservedPageRoutePrefixes) is
// refused too (ut-docs#3786): any path no core mux pattern claims falls
// through to the "/" catch-all, which renders a plugin page for an exact
// route match — so without this a signed plugin could render a page at an
// unrouted /api/*, /ui/* or /v1/* path and shadow a core namespace, or
// under an auth-exempt one (/self-order/*) and reach anonymous customers.
func validatePageEntryRoutes(ctx context.Context, repo *data.PluginRepo, tx *sql.Tx, pluginID string, entries []ManifestEntry) error {
	var checkRoutes []string
	seenRoutes := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.Type != "page" || e.Route == "" {
			continue
		}
		if prefix, ok := ReservedPageRoutePrefix(e.Route); ok {
			return fmt.Errorf("page entry route %q is under the core-reserved prefix %q/ — plugin pages may not shadow core namespaces; pick a different route (e.g. under /plugin/)", e.Route, prefix)
		}
		if seenRoutes[e.Route] {
			return fmt.Errorf("page entry route %q is used by more than one entry in this manifest — pick distinct routes", e.Route)
		}
		seenRoutes[e.Route] = true
		checkRoutes = append(checkRoutes, e.Route)
	}
	if len(checkRoutes) == 0 {
		return nil
	}
	conflicts, err := repo.FindPageRouteConflicts(ctx, tx, pluginID, checkRoutes)
	if err != nil {
		return fmt.Errorf("check page route conflicts: %w", err)
	}
	if len(conflicts) == 0 {
		return nil
	}
	c := conflicts[0]
	return fmt.Errorf("page entry route %q is already provided by plugin %s — pick a different route", c.Route, c.Owner)
}

// reservedPageRoutePrefixes are the namespaces core owns (ut-docs#3786):
// /api, /ui, /v1 carry core's handlers; /public, /ext, /plugin-icons,
// /plugin-fonts are core subtrees (defense-in-depth — the mux never lets
// their children reach the catch-all); /self-order, /o, /themes are auth-exempt (auth.exempt), so
// a plugin page there would reach anonymous customers and the kiosk.
// /help, /orders, /journal, /plugins, /refund, /invoice, /kitchen-display,
// /vouchers (ut-docs#4251), /customers (ut-docs#7946) have {wildcard} children (GET /help/{topic}), so a deeper path
// (/help/a/b) is unclaimed and would fall through to the catch-all inside
// core's namespace (ut-docs#3791).
// /settings, /catalog, /users, /open-orders, /recovery, /shifts (POST
// /shifts/x-report, ut-docs#5797), /reports (POST /reports/eod/x-report,
// ut-docs#5800) register only
// literal multi-segment children (/settings/menu, /catalog/tax-codes) and
// no subtree catch-all of their own, so any other child
// (/settings/vendor-x) is unclaimed and falls through to the catch-all the
// same way — the wildcard shape without a {wildcard} segment (ut-docs#3818).
// A single-segment exact core route (e.g. /admin) needs no entry — the
// mux's more specific pattern already beats the "/" catch-all that renders
// plugin pages, and it has no children to shadow.
// TestReservedPageRoutesCoverAuthExemptNamespaces pins the auth-exempt
// half; TestReservedPageRoutesCoverWildcardNamespaces and
// TestReservedPageRoutesCoverLiteralChildNamespaces pin the wildcard and
// literal-child halves against the real mux registrations.
var reservedPageRoutePrefixes = []string{
	"/api", "/ui", "/v1", "/public", "/ext", "/plugin-icons", "/plugin-fonts", "/self-order", "/o", "/themes",
	"/help", "/orders", "/journal", "/plugins", "/refund", "/invoice", "/kitchen-display", "/vouchers",
	"/settings", "/catalog", "/users", "/open-orders", "/recovery", "/channel-orders", "/notices", "/notifications",
	"/shifts", "/reports", "/backups", "/about", "/registers", "/customers",
	// ut-docs#6455: tap-to-pay "Check again" (POST /pay/tap/check) and the
	// manager's resolve (POST /manager/pay/tap/resolve) are literal-child
	// routes with no catch-all of their own.
	"/pay", "/manager",
	// ut-docs#7093: on-reader shell intercept targets (GET /reader/open/{name}).
	"/reader",
}

// ReservedPageRoutePrefix returns the core-reserved prefix route falls under
// (route == prefix, or route starts with prefix+"/"). Exact and
// case-sensitive, mirroring findPageEntry's exact route match, so /apix is
// not reserved. Install/rollback refuse such a route
// (validatePageEntryRoutes); for a plugin installed before the check
// existed, internal/pages' findPageEntry skips one at dispatch, and
// common.BuildMenu and the Plugins page's Docs button skip it too, so no
// tile or button leads to that 404 (ut-docs#3817).
func ReservedPageRoutePrefix(route string) (string, bool) {
	for _, p := range reservedPageRoutePrefixes {
		if route == p || strings.HasPrefix(route, p+"/") {
			return p, true
		}
	}
	return "", false
}

// ManifestEntry.Source values: ImportSourceAPI (ADR-0161) and
// ImportSourceFile (ADR-0164 §2). "" is a legacy file entry.
const (
	ImportSourceAPI  = "api"
	ImportSourceFile = "file"
)

// File-rows entry bounds (ADR-0164 §2): FileHeadersMin..FileHeadersMax
// claim columns, each 1..FileHeaderMaxBytes bytes once trimmed. Two at
// least, so one common column ("Name") never claims every file.
const (
	FileHeadersMin     = 2
	FileHeadersMax     = 16
	FileHeaderMaxBytes = 128
)

// genericSheetFormats are the extensions many systems' files share — any
// spreadsheet or data export, and the formats the till's standard importer
// reads itself (.bkp). A file-rows entry reading one must claim files by
// header (file_headers), or it would take over every upload of that kind.
var genericSheetFormats = map[string]bool{
	"csv": true, "tsv": true, "txt": true, "xlsx": true, "xls": true, "xlsm": true, "ods": true,
	"json": true, "xml": true, "zip": true, "bkp": true,
}

// NormalizeFileFormat lower-cases a declared or uploaded extension and
// drops its leading dot (".CSV" → "csv").
func NormalizeFileFormat(f string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(f), "."))
}

// trimmedFileHeaders is FileHeaders as stored: trimmed, blanks dropped.
func trimmedFileHeaders(hs []string) []string {
	var out []string
	for _, h := range hs {
		if h = strings.TrimSpace(h); h != "" {
			out = append(out, h)
		}
	}
	return out
}

// validateImportEntrySource (ADR-0161 ut-docs#4429, ADR-0164 §2
// ut-docs#4526): source is import-only, with the values "api" and "file".
// An api entry reads no file, so it declares no file_formats. A file-rows
// entry reads the file formats it declares, submits items (so it declares
// the items entity), and claims a generic spreadsheet only by its header
// row. file_headers belongs to file-rows entries alone.
func validateImportEntrySource(entries []ManifestEntry) error {
	for _, e := range entries {
		if e.Source == "" && len(e.FileHeaders) == 0 {
			continue
		}
		if e.Type != "import" {
			return fmt.Errorf("entry %q: source and file_headers are only valid on an import entry", e.Key)
		}
		switch e.Source {
		case ImportSourceAPI:
			if len(e.FileFormats) > 0 {
				return fmt.Errorf("import entry %q: an api source reads no file, so it declares no file_formats", e.Key)
			}
			if len(e.FileHeaders) > 0 {
				return fmt.Errorf("import entry %q: an api source reads no file, so it declares no file_headers", e.Key)
			}
		case ImportSourceFile:
			if err := validateFileRowsEntry(e); err != nil {
				return err
			}
		case "":
			return fmt.Errorf("import entry %q: file_headers needs \"source\": %q (a file-rows entry)", e.Key, ImportSourceFile)
		default:
			return fmt.Errorf("import entry %q: unknown source %q (the values are %q and %q)", e.Key, e.Source, ImportSourceAPI, ImportSourceFile)
		}
	}
	return nil
}

// validateFileRowsEntry checks one "source": "file" entry.
func validateFileRowsEntry(e ManifestEntry) error {
	if len(e.FileFormats) == 0 {
		return fmt.Errorf("import entry %q: a file source declares the file_formats it reads", e.Key)
	}
	items := false
	for _, ent := range e.Entities {
		items = items || ent == "items"
	}
	if !items {
		return fmt.Errorf("import entry %q: a file source submits item rows, so it declares the items entity", e.Key)
	}
	if len(e.FileHeaders) > FileHeadersMax || (len(e.FileHeaders) > 0 && len(e.FileHeaders) < FileHeadersMin) {
		return fmt.Errorf("import entry %q: %d to %d file_headers", e.Key, FileHeadersMin, FileHeadersMax)
	}
	vendorColumn := false
	for _, h := range e.FileHeaders {
		h = strings.TrimSpace(h)
		if h == "" || len(h) > FileHeaderMaxBytes {
			return fmt.Errorf("import entry %q: each file_headers name is 1 to %d bytes", e.Key, FileHeaderMaxBytes)
		}
		vendorColumn = vendorColumn || !catimport.NeutralHeader(h)
	}
	// A claim of neutral catalogue columns only (name, price, sku, …, as
	// the standard importer reads them — catimport.NeutralHeader) would
	// take over ordinary catalogue files; the export's own column must
	// identify it.
	if len(e.FileHeaders) > 0 && !vendorColumn {
		return fmt.Errorf("import entry %q: file_headers must name at least one column specific to the export, not only neutral catalogue columns (name, price, sku, barcode, category, …)", e.Key)
	}
	if len(e.FileHeaders) == 0 {
		for _, f := range e.FileFormats {
			if genericSheetFormats[NormalizeFileFormat(f)] {
				return fmt.Errorf("import entry %q: a file source reading %q must declare file_headers, the header row that identifies its export", e.Key, f)
			}
		}
	}
	return nil
}

// validatePageEntryIcon enforces the install-time half of ut-docs#1734
// (follow-up from #1722): a type:"page" entry's IconName is the plugin's own
// declared default menu-tile icon, and it must be one of
// uislot.IsKnownIconName's closed set (the same closed set httpx.IconNames() draws SVGs
// from — internal/plugins cannot import internal/httpx directly, since
// httpx already imports internal/plugins for its self-update badge helpers;
// uislot/icon_names_test.go pins that mirror so the two
// never drift apart). Unlike a `layout` plugin's Decision H re-icon
// amendment (uislot.ParseAmendmentsJSON, deliberately unchecked at parse
// time because httpx.Icon's bounded lookup already makes an unknown amended
// name safe by construction at render), a plugin's OWN declared default is
// rejected loudly here rather than silently degrading to
// genericFallbackIcon — the same "fail here, not at render" posture as
// validatePageEntryKeys/validatePageEntryRoutes above.
//
// A pure static check: no DB/tx read is needed (an icon name has no
// collision to check, only membership in a fixed enum), unlike the
// key/route validators it sits beside. Only type:"page" entries are
// checked — IconName is documented as page-only, and a button entry's
// IconPath (a file path) is a completely different field never touched
// here.
func validatePageEntryIcon(entries []ManifestEntry) error {
	for _, e := range entries {
		if e.Type != "page" || e.IconName == "" {
			continue
		}
		if !uislot.IsKnownIconName(e.IconName) {
			return fmt.Errorf("page entry %q declares icon_name %q, which is not in the drawn-icon set (see httpx.IconNames())", e.Key, e.IconName)
		}
	}
	return nil
}

// validateLayoutEntries is ADR-0088's install-time half for every path that
// writes plugin_entries type='layout' (PersistManifest AND Rollback, the
// same two sites as validatePageEntryKeys). Each layout entry's config is
// an amendment document over ONE slot (internal/uislot — Menu or Items as
// of ut-docs#1911, generalizing what was Menu-only): it must parse (a
// typo'd field or an unknown key is refused, never a silent render-time
// no-op), it may not hide a protected destination (Decision E — the error
// names the key), and it may not restructure — reorder, re-label,
// re-group, re-icon — a key ANOTHER installed plugin already restructures
// in the SAME slot (Decision F — the error names the incumbent and the
// key; uislot.FindConflict is slot-scoped, so a Menu key and an Items key
// that happen to share a string never falsely conflict). Two plugins
// hiding the same key is idempotent and accepted. Every slot here is
// `shared` in ADR-0041's vocabulary; this is that ADR's Decision B
// refusal shape, deliberately not a "first registration wins".
func validateLayoutEntries(ctx context.Context, repo *data.PluginRepo, tx *sql.Tx, pluginID string, entries []ManifestEntry) error {
	var candidate []uislot.Amendment
	seenKeys := map[string]string{} // "slot\x00key" -> entry key that amended it
	for _, e := range entries {
		if e.Type != "layout" {
			continue
		}
		// Validate the PERSISTED form (entryConfigJSON), not e.Config: it is
		// the exact bytes Manager.loadLayoutEntries parses back at reload, so
		// nothing can pass here and then be skipped there.
		amendments, err := uislot.ParseAmendmentsJSON(pluginID, entryConfigJSON(e))
		if err != nil {
			return fmt.Errorf("layout entry %q: %w", e.Key, err)
		}
		for _, a := range amendments {
			seenKey := a.Slot + "\x00" + a.Key
			if prev, dup := seenKeys[seenKey]; dup {
				return fmt.Errorf("layout entry %q amends %s-slot key %q, which layout entry %q of this manifest already amends — amend each key once", e.Key, a.Slot, a.Key, prev)
			}
			seenKeys[seenKey] = e.Key
		}
		candidate = append(candidate, amendments...)
	}
	if len(candidate) == 0 {
		return nil
	}
	others, err := repo.ListLayoutEntriesExcept(ctx, tx, pluginID)
	if err != nil {
		return fmt.Errorf("check layout conflicts: %w", err)
	}
	var installed []uislot.Amendment
	for _, row := range others {
		amendments, err := uislot.ParseAmendmentsJSON(row.PluginID, row.ConfigJSON)
		if err != nil {
			// A row that passed this same validation at its own install
			// cannot normally be malformed; if core's key set changed
			// underneath it, it amends nothing and cannot hold a key.
			logging.L().Warnf("plugin %s: layout entry %q no longer parses (%v) — ignored for conflict checking", row.PluginID, row.EntryKey, err)
			continue
		}
		installed = append(installed, amendments...)
	}
	if c, ok := uislot.FindConflict(candidate, installed); ok {
		return fmt.Errorf("layout amendment of key %q conflicts with plugin %s, which already restructures that destination — uninstall it first or amend a different key", c.Key, c.Incumbent)
	}
	return nil
}

// validateSettingKeys enforces the within-manifest half of ut-docs#808:
// PersistManifest had no in-manifest duplicate-key check for type:"settings"
// entries at all, unlike the equivalent payment/page entry checks above.
//
// Two settings entries sharing a key at the default "global" scope both
// attempt to INSERT during ReconcilePluginSettings — on a fresh install
// there's no existing DB row to reconcile against, so both go straight to
// the insert branch, and the second trips ux_plugin_settings_global
// (migration 053's partial UNIQUE INDEX on (plugin_id, key) WHERE
// scope='global'), surfacing as a raw SQLite "UNIQUE constraint failed"
// error instead of a clean one naming the key, like every check above.
//
// register/user-scoped duplicates are a milder, distinct gap this also
// closes: the table-level UNIQUE(plugin_id, key, scope, scope_id) never
// fires for them (scope_id is always NULL, and SQLite treats NULLs as
// distinct), so today both rows insert silently with no error at all.
//
// Keyed on (key, effective scope) rather than key alone: a manifest
// declaring the same key at two genuinely different scopes is not a
// conflict — ReconcilePluginSettings already treats moving a key between
// scopes as a normal upgrade path. An empty Scope defaults to "global" here,
// mirroring PersistManifest's own defaulting below, so an explicit-"global"
// entry and an implicit-empty one are correctly compared as the same scope.
func validateSettingKeys(settings []ManifestSetting) error {
	type scopedKey struct{ key, scope string }
	seen := make(map[scopedKey]bool, len(settings))
	for _, s := range settings {
		scope := s.Scope
		if scope == "" {
			scope = "global"
		}
		sk := scopedKey{s.Key, scope}
		if seen[sk] {
			if scope == "global" {
				return fmt.Errorf("setting key %q is used by more than one entry in this manifest — pick distinct keys", s.Key)
			}
			return fmt.Errorf("setting key %q (scope %q) is used by more than one entry in this manifest — pick distinct keys", s.Key, scope)
		}
		seen[sk] = true
	}
	return nil
}

// FiscalSignAskEvent is the tender-phase fiscal signing extension point
// (ADR-0044 Decision 1, ut-docs#675) — an ADR-0041 `exclusive` point, which
// is why manifest persistence enforces single ownership below. The dispatch
// side lives in internal/pages (fiscal_sign_hook.go), which aliases this
// constant; the contract is ut-docs/reference/contracts/fiscal-sign-ask.md.
const FiscalSignAskEvent = "fiscal.sign.ask"

// FiscalSignStartEvent is the new, additive, best-effort-correlated dispatch
// ADR-0077 Decision 1 adds alongside FiscalSignAskEvent — fired once the
// ADR-0048 hard gate has already allowed the sale/refund/return to proceed,
// before the payment.<key>.authorize (or .refund) loop, so it runs in
// parallel with that loop's own latency instead of adding to it. Deliberately
// a SEPARATE event key rather than a new field/action on FiscalSignAskEvent
// (ADR-0077 D1's load-bearing compatibility choice): a signer plugin that
// only subscribes to fiscal.sign.ask is never asked this one — nothing
// changes for a till running an older plugin build.
//
// One member of the FiscalSignExclusiveEvents group (ADR-0077 D3, ut-docs#1520):
// it inherits fiscal.sign.ask's single-owner enforcement at both persist and
// enable time — see validateExclusiveHookOwnership below.
const FiscalSignStartEvent = "fiscal.sign.start"

// FiscalSignReconcileAskEvent is the ADR-0077 Decision 3 recovery point
// (ut-docs#1520): a read-only, checked retrieval of a signature fiskaly's
// own service may have already produced for a sale that completed UNSIGNED
// at tender time with a backend-level failure. Dispatched by a periodic
// sweep in internal/pages (fiscal_sign_reconcile.go) via EventBus.Ask; the
// answer can only confirm or deny — the wire shape has no state that lets a
// plugin say "sign it now" (ADR-0056's belated-signing prohibition stays
// structurally enforced). The ".ask" suffix is deliberate: it is what
// wasm_runtime.go keys blocking/value-returning dispatch and ".ask"
// response-log redaction off, and this answer carries the signature itself.
// One member of the FiscalSignExclusiveEvents group.
const FiscalSignReconcileAskEvent = "fiscal.sign.reconcile.ask"

// FiscalOrderStartEvent is the ADR-0138 Decision 2 order-capture dispatch
// (ut-docs#3310): fired once per GENUINE new gastro order capture — a first
// park of a held/table order (internal/pages hold_api.go parkCurrentBasket,
// never a re-park of an already-held order) and every pay-at-counter kiosk
// checkout (self_order_shop.go completeCounterOrderCheckout) — so a German
// signer can open a Bestellung-V1 TSE transaction at the point AEAO zu §146a
// says the process begins, distinct from the Kassenbeleg-V1 transaction
// fiscal.sign.start/fiscal.sign.ask cover at tender. Deliberately a SEPARATE
// event key rather than an earlier fiscal.sign.start (ADR-0138 D1): a
// different process type with a much longer-lived open window. Dispatched
// via EventBus.Ask on a background goroutine, best-effort, exactly like
// FiscalSignStartEvent. Its sibling is FiscalOrderCancelEvent below.
//
// One member of the FiscalSignExclusiveEvents group (ADR-0138 D2): only the
// till's one verified, exclusive signer may answer it.
const FiscalOrderStartEvent = "fiscal.order.start"

// FiscalOrderCancelEvent is FiscalOrderStartEvent's sibling (ADR-0138 D2,
// first dispatched by ut-docs#3582): fired once when a cashier explicitly
// cancels a held, table or pay-at-counter order (internal/pages
// hold_api.go's POST /api/pos/held/cancel), so a German signer can cancel
// the Bestellung-V1 TSE transaction fiscal.order.start opened for it.
// Never fired for a resume, a re-park, a tender or any sync cleanup -- only
// for the one cashier action that abandons an order. Reserved wire shape:
// {"order_id","tx_id","tx_revision","cancelled_at"} (tx_* omitted when no
// start was captured). Dispatched via EventBus.Ask on a background
// goroutine, best-effort, exactly like FiscalOrderStartEvent; nothing is
// persisted from the answer.
//
// One member of the FiscalSignExclusiveEvents group: ADR-0138 D2 has it join
// "in the same change that first dispatches it".
const FiscalOrderCancelEvent = "fiscal.order.cancel"

// FiscalProviderStatusAskEvent is the owner-fired test/recovery seam of the
// connect screen (ADR-0226 amendment 2026-12-03, ut-docs#7296; contract
// fiscal-sign-ask.md section fiscal.provider.status.ask): blocking, 5000 ms,
// to the active signer only. One member of the FiscalSignExclusiveEvents
// group so only the one verified signer can answer it. The ".ask" suffix keeps
// the answer out of the response log.
const FiscalProviderStatusAskEvent = "fiscal.provider.status.ask"

// FiscalRecordAskEvent hands the active signer an event that is not a sale: a
// closed day or a cash movement (contract fiscal-sign-ask.md section
// fiscal.record.ask, ut-docs#8927). Blocking, after the fact: its answer never
// undoes what happened at the till.
const FiscalRecordAskEvent = "fiscal.record.ask"

// FiscalExportAskEvent asks the active signer how to download an export of its
// own (contract fiscal-sign-ask.md section fiscal.export.ask, ut-docs#8977).
// The signer only describes the request; the till makes it (FetchFor). Never
// part of a sale.
const FiscalExportAskEvent = "fiscal.export.ask"

// FiscalSignExclusiveEvents is the ONE exclusivity group ADR-0077 D3 fixes
// for the fiscal signing extension points: fiscal.sign.ask (the tender-time
// "finish"), fiscal.sign.start (D1) and fiscal.sign.reconcile.ask (D3) —
// joined by fiscal.order.start (ADR-0138 D2, ut-docs#3310) and
// fiscal.order.cancel (ADR-0138 D2, ut-docs#3582).
// fiscal.provider.status.ask is the sixth member (ADR-0226 amendment of
// 2026-12-03, ut-docs#7296): same rules, so only the one verified signer can
// answer the connect screen's test and recovery.
// Declaring ANY one of the group while a DIFFERENT active plugin holds ANY
// one of the group is refused — at persist time by
// validateExclusiveHookOwnership below, at enable time by
// internal/pages' setPluginActiveHandler — because all of them hand the
// answering plugin real sale/order data or take its answer as authoritative for a
// compliance-bearing record. Before this group existed, only the literal
// fiscal.sign.ask key was checked, so a second plugin declaring only
// fiscal.sign.start or only fiscal.sign.reconcile.ask passed both checks
// (the gap ADR-0077 D3 records as found on independent review). Exported so
// the enable-time check and this package share one definition; a test pins
// the exact membership.
var FiscalSignExclusiveEvents = []string{FiscalSignAskEvent, FiscalSignStartEvent, FiscalSignReconcileAskEvent, FiscalOrderStartEvent, FiscalOrderCancelEvent, FiscalProviderStatusAskEvent, FiscalRecordAskEvent, FiscalExportAskEvent}

// DeclaredFiscalSignExclusiveEvent reports the first FiscalSignExclusiveEvents
// member among hooks (group order), or ("", false) when the manifest declares
// none of the group.
func DeclaredFiscalSignExclusiveEvent(hooks []ManifestHook) (string, bool) {
	for _, ev := range FiscalSignExclusiveEvents {
		for _, h := range hooks {
			if h.Event == ev {
				return ev, true
			}
		}
	}
	return "", false
}

// FiscalSignExclusiveOwner reports the ACTIVE plugin other than pluginID
// currently holding an active hook on ANY FiscalSignExclusiveEvents member —
// the group-wide form of data.PluginRepo.ActiveHookOwner, which stays
// per-event. heldEvent names which member the owner holds (for the refusal
// message). tx is the install transaction when called from PersistManifest
// (a consistent snapshot), nil from the enable handler. found=false means
// the group is unowned, or owned only by pluginID itself (a re-enable or a
// self-update never conflicts with its own registration). A DB error is
// returned as-is for the caller to fail CLOSED on.
func FiscalSignExclusiveOwner(ctx context.Context, repo *data.PluginRepo, tx *sql.Tx, pluginID string) (ownerID, ownerName, heldEvent string, found bool, err error) {
	for _, ev := range FiscalSignExclusiveEvents {
		id, name, ok, err := repo.ActiveHookOwner(ctx, tx, ev, pluginID)
		if err != nil {
			return "", "", "", false, err
		}
		if ok {
			return id, name, ev, true, nil
		}
	}
	return "", "", "", false, nil
}

// validateExclusiveHookOwnership enforces ADR-0041 Decision B's `exclusive`
// marker for the fiscal signing group (FiscalSignExclusiveEvents — ADR-0077
// D3 widened it from the single fiscal.sign.ask key) at manifest-persist
// time (independent review of ut-docs#675, finding B2). The enable-time
// check in setPluginActiveHandler alone is bypassable: PersistManifest
// activates the plugin unconditionally (UpsertPluginManifest sets
// is_active = 1 on both its INSERT and its ON CONFLICT UPDATE branch), so a
// fresh install of a second group-declaring plugin — or an update of an
// already-active plugin whose new version starts declaring any member —
// would silently create two active answerers without ever passing through
// POST /api/plugins/{id}/enable. Same call-site shape as
// validatePageEntryKeys above: run inside PersistManifest's transaction
// before anything is written, so a refusal rolls the whole install back.
//
// The plugin's own prior registration is excluded from the ownership query,
// so a plugin updating or re-installing ITSELF never conflicts with itself —
// including today's ask-only signer gaining start + reconcile in one release.
// A DB error fails CLOSED (the persist is refused with the error): on a
// compliance-relevant exclusive point, "couldn't verify ownership" must
// never degrade to "allowed" — the same posture the enable-time check
// applies.
func validateExclusiveHookOwnership(ctx context.Context, repo *data.PluginRepo, tx *sql.Tx, pluginID string, hooks []ManifestHook) error {
	declared, ok := DeclaredFiscalSignExclusiveEvent(hooks)
	if !ok {
		return nil
	}
	ownerID, ownerName, heldEvent, found, err := FiscalSignExclusiveOwner(ctx, repo, tx, pluginID)
	if err != nil {
		return fmt.Errorf("check fiscal signing exclusivity: %w", err)
	}
	if found {
		return fmt.Errorf("%s (%s) is already the active fiscal signing provider (holds %s) — %s is an exclusive extension point, one owner across %s; disable or uninstall it before installing %s",
			ownerName, ownerID, heldEvent, declared, strings.Join(FiscalSignExclusiveEvents, ", "), pluginID)
	}
	return nil
}

// DeclaredLayoutPresetEntry reports the key of the first `layout` entry
// whose Config carries uislot.RoleField = uislot.PresetRole (ADR-0106
// Decision B, ut-docs#1905), or ("", false) when the manifest declares no
// preset. The pre-persist counterpart of data.PluginRepo.HasActiveLayoutRole:
// at PersistManifest time no row exists yet, so the manifest's own Config
// map is what there is to read — the same two-callsite split as
// DeclaredFiscalSignExclusiveEvent (manifest) vs HasActiveHook (row).
// entryConfigJSON persists Config verbatim, so what is read here is exactly
// what the enable-time query reads back later.
func DeclaredLayoutPresetEntry(entries []ManifestEntry) (string, bool) {
	for _, e := range entries {
		if e.Type != "layout" {
			continue
		}
		if role, _ := e.Config[uislot.RoleField].(string); role == uislot.PresetRole {
			return e.Key, true
		}
	}
	return "", false
}

// LayoutPresetOwner reports the ACTIVE plugin other than pluginID currently
// holding an active role:"preset" layout entry — FiscalSignExclusiveOwner's
// twin for ADR-0106's second, independent exclusivity group (unrelated
// domains get their own grouping, not a shared constant list — ADR-0106
// Decision C). tx is the install transaction when called from
// PersistManifest, nil from the enable handler. found=false means no
// preset is active, or only pluginID's own is (a re-enable or a self-update
// never conflicts with its own registration). A DB error is returned as-is
// for the caller to fail CLOSED on.
func LayoutPresetOwner(ctx context.Context, repo *data.PluginRepo, tx *sql.Tx, pluginID string) (ownerID, ownerName string, found bool, err error) {
	return repo.ActiveLayoutRoleOwner(ctx, tx, uislot.PresetRole, pluginID)
}

// validateLayoutPresetExclusivity enforces ADR-0106 Decision C at
// manifest-persist time, mirroring validateExclusiveHookOwnership above for
// the same reason: PersistManifest activates the plugin unconditionally, so
// a fresh install of a second preset — or an update of an already-active
// layout plugin whose new version starts declaring role:"preset" — would
// silently create two active presets without ever passing through
// POST /api/plugins/{id}/enable. Two presets simultaneously active is
// incoherent (their amendments would race for the same keys or silently
// interleave), so it is refused HERE, inside the transaction, before
// anything is written — the refusal rolls the whole install back.
//
// Only preset-vs-preset is exclusive: a vertical-flavoured layout plugin
// (a barber layout, say) never sets the role and is unaffected, and a
// preset coexists with any number of them (ADR-0088's slots stay shared;
// Decision F still refuses same-key restructuring separately). The
// plugin's own prior registration is excluded, so a preset updating or
// re-installing ITSELF never conflicts with itself. A DB error fails
// CLOSED: "couldn't verify ownership" must never degrade to "allowed" on a
// shop-visible structural change — the same posture as the fiscal-sign
// check and the enable-time check in internal/pages.
func validateLayoutPresetExclusivity(ctx context.Context, repo *data.PluginRepo, tx *sql.Tx, pluginID string, entries []ManifestEntry) error {
	declared, ok := DeclaredLayoutPresetEntry(entries)
	if !ok {
		return nil
	}
	ownerID, ownerName, found, err := LayoutPresetOwner(ctx, repo, tx, pluginID)
	if err != nil {
		return fmt.Errorf("check layout preset exclusivity: %w", err)
	}
	if found {
		return fmt.Errorf("%s (%s) is already the active layout preset — layout entry %q declares role:%q, and only one preset can be active at a time (ADR-0106); disable or uninstall it before installing %s",
			ownerName, ownerID, declared, uislot.PresetRole, pluginID)
	}
	return nil
}

func PersistManifest(ctx context.Context, db *sql.DB, m *Manifest, opts InstallOptions) error {
	// A cloud-hosted plugin (ADR-0169: the `channel` type) is listed by the
	// marketplace but never installed on a till — this is the backstop for
	// every install path, whichever of them forgot to check first.
	if err := m.RefuseOnTill(); err != nil {
		return err
	}
	// App Store channel (ADR-0194): a code plugin persists only when the
	// bundled loader vouched for its bytes — the backstop for restore,
	// replica and directive paths that never went through an installer.
	if !opts.BundledLockVerified {
		if err := RefuseCodeRuntime(m.Runtime); err != nil {
			return err
		}
	}
	repo := data.NewPluginRepo(db)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()

	now := time.Now().UTC()

	// 0-. A release the marketplace revoked is never persisted, whichever
	// install path got here (ut-docs#5658). Nothing is written: the tx is
	// rolled back. A different version of the same id passes.
	if err := CheckNotRevoked(ctx, repo, tx, m.ID, m.Version); err != nil {
		return err
	}

	// 0-a. Replica plugin sync only (ut-docs#6928, ADR-0031 amendment): claim
	// the ownerless tender rows the main till says this plugin owns, so the
	// checks below take the self-match path. Same tx: a later refusal rolls
	// the claim back; a DB error fails closed.
	if len(opts.AdoptPaymentKeys) > 0 {
		if keys := adoptablePaymentKeys(m.Entries, opts.AdoptPaymentKeys); len(keys) > 0 {
			adopted, err := repo.AdoptOwnerlessPaymentMethods(ctx, tx, m.ID, keys)
			if err != nil {
				return fmt.Errorf("adopt synced payment methods: %w", err)
			}
			if len(adopted) > 0 {
				logging.L().Infof("plugin %s: adopting tender rows %v its main till reports it owns (ADR-0031, ut-docs#6928)", m.ID, adopted)
			}
		}
	}

	// 0. Payment-entry keys become payment_methods ids verbatim — a key
	// colliding with a built-in tender or another plugin's method must be
	// rejected here, loudly, instead of silently never materializing
	// (the sync layer's ownership guard refuses the capture; ADR-0031).
	if err := validatePaymentEntryKeys(ctx, repo, tx, m.ID, m.Entries); err != nil {
		return err
	}

	// 0b. Page-entry keys feed the global MenuPlugins map (/menu, /ext/{key})
	// keyed by bare key alone — a key colliding with another installed
	// plugin's page entry must be rejected here, loudly, instead of
	// silently overwriting that plugin's menu tile/route (ut-docs#472).
	if err := validatePageEntryKeys(ctx, repo, tx, m.ID, m.Entries); err != nil {
		return err
	}

	// 0c. Page-entry routes back GET /plugin/… dispatch (first-row-wins) —
	// a route colliding with another installed plugin's page entry must be
	// rejected here too, the same shape as the key check above but a
	// distinct namespace (ut-docs#499).
	if err := validatePageEntryRoutes(ctx, repo, tx, m.ID, m.Entries); err != nil {
		return err
	}

	// 0h. A page entry's own declared icon_name must be one of
	// uislot.IsKnownIconName's closed set — a typo'd/invalid name is rejected here,
	// loudly, instead of silently degrading to genericFallbackIcon at
	// render time (ut-docs#1734).
	if err := validatePageEntryIcon(m.Entries); err != nil {
		return err
	}

	// 0i. A page entry's config.upload_max_mb (ut-docs#3793) is an integer
	// 1..MaxUploadMaxMB.
	if err := validatePageEntryUploads(m.Entries); err != nil {
		return err
	}

	// 0j. A button's opens_view names one of its own overlay-able page
	// views (ADR-0149 §6, ut-docs#3699).
	if err := validateButtonOpensView(m.Entries); err != nil {
		return err
	}

	// 0j2. A page entry's config.overlay_only (ut-docs#7487) is a bool and,
	// when true, needs an opens_view button of the same manifest.
	if err := validatePageEntryOverlayOnly(m.Entries); err != nil {
		return err
	}

	// 0k. An import entry's source is "api" or absent (ADR-0161).
	if err := validateImportEntrySource(m.Entries); err != nil {
		return err
	}

	// 0d. fiscal.sign.ask is an `exclusive` extension point (ADR-0041
	// Decision B): a manifest declaring it while a DIFFERENT active plugin
	// already holds the point must be rejected here, loudly, on BOTH
	// install and update — this persist activates the plugin (unless
	// opts.InstallInactive), so letting it through would mint a second active
	// answerer with no /enable ever involved (review of ut-docs#675, B2). An
	// install that lands inactive cannot mint a second ACTIVE answerer, so it
	// is not checked here when the replica sync asks to skip it
	// (SkipActiveOwnerChecks); the enable-time gate (pluginEnableRefusal)
	// checks it when it is switched on (ut-docs#6930, ADR-0041 B).
	if !(opts.InstallInactive && opts.SkipActiveOwnerChecks) {
		if err := validateExclusiveHookOwnership(ctx, repo, tx, m.ID, m.Hooks); err != nil {
			return err
		}
	}

	// 0g. A role:"preset" layout entry is mutually exclusive with any OTHER
	// active preset (ADR-0106 Decision C): same shape and same reasoning as
	// 0d — this persist activates the plugin (unless opts.InstallInactive), so
	// letting a second preset through would mint two active arrangements with
	// no /enable involved. An inactive install cannot (ADR-0106 C: "a second
	// ACTIVE preset owner"); it is checked when switched on (ut-docs#6930).
	// Runs before 0f so a DB error here is unambiguously this check's (its
	// query reads the same plugin_entries table 0f reads).
	if !(opts.InstallInactive && opts.SkipActiveOwnerChecks) {
		if err := validateLayoutPresetExclusivity(ctx, repo, tx, m.ID, m.Entries); err != nil {
			return err
		}
	}

	// 0i. A `fiscal.*` capability in `provides` is exclusive across
	// installed plugins (ADR-0129 §2): a second §146a register owner or
	// fiscal-device provider is refused here, before anything is written.
	// Runs for an inactive install too: `fiscal.*` exclusivity is
	// installed-based (ADR-0129 §2).
	if err := validateFiscalProvidesExclusivity(ctx, repo, tx, m.ID, m.Provides); err != nil {
		return err
	}

	// 0f. Layout amendments (ADR-0088): a protected destination can never
	// be hidden, and two plugins restructuring the same menu key is a
	// conflict — both refused here, naming the key (and incumbent), never
	// resolved silently at render time.
	if err := validateLayoutEntries(ctx, repo, tx, m.ID, m.Entries); err != nil {
		return err
	}

	// 0e. Settings keys must be unique within this manifest per effective
	// scope — a duplicate either trips the DB's global-scope unique index
	// with a raw error, or (register/user scope) silently double-inserts;
	// reject it here, loudly, instead (ut-docs#808).
	if err := validateSettingKeys(m.Settings); err != nil {
		return err
	}

	// 1. Ensure a plugin_catalog row exists — plugins(id,version) has a
	// foreign key onto plugin_catalog, and locally imported plugins have no
	// marketplace catalog entry. Existing rows are left untouched.
	if err := repo.EnsureCatalogEntry(ctx, tx, data.CatalogUpsertRow{
		ID:            m.ID,
		Version:       m.Version,
		Name:          m.Name,
		Description:   m.Description,
		Author:        m.Author,
		Website:       m.Website,
		Runtime:       m.Runtime,
		Entrypoint:    m.Entrypoint,
		PackageURL:    opts.InstalledFromURL,
		SHA256:        opts.SHA256,
		MinPOSVersion: m.MinPOSVersion,
		PublishedAt:   now.Format(time.RFC3339),
	}); err != nil {
		return fmt.Errorf("ensure catalog entry: %w", err)
	}

	// ADR-0260 s3 legacy migration: only a new plugin or a changed version
	// (update or rollback) copies legacy settings, once per (plugin, version).
	prevVersion, hadPrev := repo.InstalledVersion(ctx, tx, m.ID)
	runLegacy := !hadPrev || prevVersion != m.Version

	// 2. Insert into plugins table
	trustLevel := "untrusted"
	if opts.TrustLevel != "" {
		trustLevel = opts.TrustLevel
	}

	if err := repo.UpsertPluginManifest(ctx, tx, data.ManifestRow{
		ID:           m.ID,
		Name:         m.Name,
		Version:      m.Version,
		InstallState: "installed",
		Description:  m.Description,
		Author:       m.Author,
		Website:      m.Website,
		Entrypoint:   m.Entrypoint,
		Runtime:      m.Runtime,
		PackageURL:   opts.InstalledFromURL,
		SHA256:       opts.SHA256,
		TrustLevel:   trustLevel,
		InstalledAt:  now,
		UpdatedAt:    now,
	}); err != nil {
		return fmt.Errorf("insert plugin: %w", err)
	}

	// 2. Insert entries
	var entryRows []data.PluginEntryRow
	for _, e := range m.Entries {
		configJSON := entryConfigJSON(e)

		entryRows = append(entryRows, data.PluginEntryRow{
			ID:            uuid.NewString(),
			Type:          e.Type,
			Key:           e.Key,
			Label:         e.Label,
			IconPath:      entryIconColumn(e),
			SortOrder:     e.SortOrder,
			ParentPageKey: e.ParentPageKey,
			MenuGroup:     e.MenuGroup,
			Route:         e.Route,
			TargetAction:  e.TargetAction,
			TriggerEvent:  e.TriggerEvent,
			ConfigJSON:    configJSON,
		})
	}
	if err := repo.ReplacePluginEntries(ctx, tx, m.ID, entryRows); err != nil {
		return fmt.Errorf("insert plugin entry: %w", err)
	}

	// 2b. Provides and markets (ADR-0129 §2/§3): replaced on every
	// install/update, so a capability a new version drops is gone.
	if err := persistProvidesAndMarkets(ctx, repo, tx, m.ID, m); err != nil {
		return err
	}

	// 2c. Schedules (ADR-0121 §8, ut-docs#3161): replaced on every
	// install/update, so a tick a new version drops stops at the next Sync.
	if err := persistSchedules(ctx, repo, tx, m.ID, m); err != nil {
		return err
	}

	// 3. Insert settings with defaults
	var settingRows []data.PluginSettingRow
	for _, s := range m.Settings {
		scope := s.Scope
		if scope == "" {
			scope = "global"
		}

		valueJSON := ""
		if mapDefault, ok := s.DefaultValue.(map[string]interface{}); ok {
			// ut-docs#1946: a manifest declaring default_value as a JSON
			// object decodes to a Go map here, and the generic
			// json.Marshal below the bare object shape rather than
			// data.EncodeMapSettingValue's JSON-string-wrapped canonical
			// shape — the same divergence ut-docs#1269 already closed for
			// MergeAdditiveJSONMapSetting/taxOverridesWrite. Route through
			// the shared seam so a fresh install's row is canonical from
			// the start instead of depending on the first merge/save to
			// rewrite it.
			valueJSON, _ = data.EncodeMapSettingValue(mapDefault)
		} else if s.DefaultValue != nil {
			b, _ := json.Marshal(s.DefaultValue)
			valueJSON = string(b)
		}

		settingRows = append(settingRows, data.PluginSettingRow{
			ID:             uuid.NewString(),
			PluginID:       m.ID,
			Key:            s.Key,
			ValueJSON:      valueJSON,
			Scope:          scope,
			ScopeID:        sql.NullString{Valid: false},
			UpdatedAt:      now,
			DeclaredSecret: m.SettingDeclaredSecret(s.Key),
		})
	}
	if err := repo.ReconcilePluginSettings(ctx, tx, m.ID, settingRows); err != nil {
		return fmt.Errorf("insert plugin setting: %w", err)
	}
	if runLegacy {
		// A failed copy never blocks the update: the legacy read-through stays.
		applyLegacyKeys(ctx, repo, tx, m)
	}

	// 4. Insert hooks
	var hookRows []data.PluginHookRow
	for _, h := range m.Hooks {
		configJSON := ""
		if len(h.Config) > 0 {
			b, _ := json.Marshal(h.Config)
			configJSON = string(b)
		}

		priority := h.Priority
		if priority == 0 {
			priority = 100 // default
		}

		hookRows = append(hookRows, data.PluginHookRow{
			ID:         uuid.NewString(),
			PluginID:   m.ID,
			Event:      h.Event,
			Action:     h.Action,
			Priority:   priority,
			IsActive:   true,
			ConfigJSON: configJSON,
		})
	}
	if err := repo.InsertPluginHooks(ctx, tx, hookRows); err != nil {
		return fmt.Errorf("insert plugin hook: %w", err)
	}

	// 5. Insert permissions (initially not granted), then prune any the
	// current manifest no longer declares (ut-docs#2419) — mirrors how
	// ReconcilePluginSettings above reconciles settings to the latest
	// manifest rather than just accumulating.
	if err := repo.InsertPluginPermissions(ctx, tx, m.ID, m.declaredPermissionRows()); err != nil {
		return fmt.Errorf("insert plugin permission: %w", err)
	}
	if err := repo.PrunePluginPermissions(ctx, tx, m.ID, m.declaredPermissionRows()); err != nil {
		return fmt.Errorf("prune plugin permission: %w", err)
	}

	// The upsert above always writes is_active = 1. A caller that installs a
	// plugin switched off (the bundled first-party set, ADR-0194) gets that in
	// THIS transaction, so no committed state ever has it enabled.
	if opts.InstallInactive {
		if err := repo.SetPluginActive(ctx, tx, m.ID, false); err != nil {
			return fmt.Errorf("install inactive: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	// A LAN-sync replica pulls the primary's admin bundle only when its
	// fingerprint moves, and shop-wide (global) plugin settings for a plugin
	// this till lacks are skipped on apply. Clearing the pull cursor makes
	// the next tick re-apply the bundle, so a freshly installed plugin picks
	// up its shared settings within one pull instead of waiting for the
	// primary to change something. No-op on a primary/standalone till, and
	// best-effort — an install must not fail over sync bookkeeping.
	if err := data.NewSettingsRepo(db).Set(ctx, "sync.pull_version", ""); err != nil {
		logging.L().Warnf("plugin install: could not reset sync pull cursor: %v", err)
	}
	// Its permissions were written afresh (ut-docs#3945).
	forgetDenials(db, m.ID)

	return nil
}

// InstallOptions holds metadata about a plugin installation
type InstallOptions struct {
	InstalledFromURL string
	SHA256           string
	TrustLevel       string // untrusted|trusted|system
	Uploader         string // user/source identifier
	// BundledLockVerified is set ONLY by internal/plugins/bundled after it has
	// re-verified the embedded bytes against the compiled-in lock. It is the
	// one way a code plugin is persisted on the App Store channel (guard:
	// scripts/ci/guard-appstore-no-code-fetch.sh).
	BundledLockVerified bool
	// InstallInactive lands the plugin disabled, inside the persist
	// transaction (the default persist activates it). Used by the bundled set:
	// a first install is off until the shop turns it on, and an app update
	// keeps a plugin the shop had switched off, off. On its own it does NOT
	// skip the ACTIVE-owner exclusivity checks (see SkipActiveOwnerChecks); the
	// installed-based `fiscal.*` provides check always runs. Callers: the
	// bundled set and the replica plugin sync (ut-docs#6930).
	InstallInactive bool
	// SkipActiveOwnerChecks skips the two ACTIVE-owner exclusivity checks
	// (fiscal-sign hook group, layout preset) for this persist. Only honoured
	// together with InstallInactive; set only by the replica plugin sync,
	// which mirrors its main till's state and re-checks at enable time
	// (ADR-0011 amendment, ut-docs#6930). The bundled installer must not set
	// it: its later enables are not gated by pluginEnableRefusal.
	SkipActiveOwnerChecks bool
	// AdoptPaymentKeys: payment_methods ids the replica's main till reports as
	// owned by THIS plugin (PluginSyncRow.OwnedPaymentMethodIDs). Before the
	// payment-key check, PersistManifest claims those that are also payment
	// entries of this manifest, exist locally with no owner and are not
	// built-ins (ADR-0031 amendment, ut-docs#6928). Set only by the replica
	// plugin sync; every other installer leaves it nil.
	AdoptPaymentKeys []string
}

// The sales-channel manifest block (ADR-0169, ut-docs#4759; validation in
// manifest_channel.go). Kept in this file because ut-cloud's signing mirror
// test reads the struct definitions from here.

// ManifestChannel is the `channel` block of the contract (section 1).
type ManifestChannel struct {
	Kind          string `json:"kind"`
	Account       string `json:"account"`
	AccountSuffix string `json:"account_suffix"`
	// AccountModel, Hosts and StoreRef are the fixed-host model of a delivery
	// channel (ADR-0215 Decision 6, ut-docs#6989). omitempty: a webshop
	// manifest marshals byte-identically to before. ut-cloud's
	// signing.CanonicalChannel mirrors them in this order.
	AccountModel string                          `json:"account_model,omitempty"`
	Hosts        map[string]ManifestChannelHosts `json:"hosts,omitempty"`
	StoreRef     string                          `json:"store_ref,omitempty"`
	Auth         *ManifestChannelAuth            `json:"auth,omitempty"`
	// Capabilities hold raw JSON: a webshop capability is a direction string,
	// a delivery one may be a boolean or a number, and the signed bytes must
	// keep the type the publisher wrote.
	Capabilities   map[string]json.RawMessage `json:"capabilities,omitempty"`
	Limits         *ManifestChannelLimits     `json:"limits,omitempty"`
	PushFields     []string                   `json:"push_fields,omitempty"`
	StockLocations bool                       `json:"stock_locations,omitempty"`
	Webhooks       *ManifestChannelWebhook    `json:"webhooks,omitempty"`
	Schedules      []ManifestSchedule         `json:"schedules,omitempty"`
}

// ManifestChannelAuth says how the host obtains and injects the credential.
// The plugin never sees the credential.
type ManifestChannelAuth struct {
	Grants       []string                   `json:"grants,omitempty"`
	AuthorizeURL string                     `json:"authorize_url,omitempty"`
	TokenURL     string                     `json:"token_url,omitempty"`
	Scopes       []string                   `json:"scopes,omitempty"`
	Inject       *ManifestChannelAuthInject `json:"inject,omitempty"`
}

// ManifestChannelHosts is one mode's (live, sandbox) fixed API and token host
// of a delivery channel (ADR-0215 Decision 6).
type ManifestChannelHosts struct {
	API  string `json:"api"`
	Auth string `json:"auth"`
}

// ManifestChannelAuthInject names the request header that carries the
// credential on every call the host makes for the plugin.
type ManifestChannelAuthInject struct {
	Header string `json:"header"`
	Scheme string `json:"scheme,omitempty"`
}

// ManifestChannelLimits are the channel's own catalogue limits.
type ManifestChannelLimits struct {
	MaxOptions  int `json:"max_options,omitempty"`
	MaxVariants int `json:"max_variants,omitempty"`
}

// ManifestChannelWebhook lists the topics the channel sends and how the HOST
// verifies a signature (the plugin only parses a webhook already verified).
type ManifestChannelWebhook struct {
	Route  string                        `json:"route,omitempty"`
	Topics []string                      `json:"topics,omitempty"`
	Verify *ManifestChannelWebhookVerify `json:"verify,omitempty"`
	// The rest is for the cloud's delivery host (ADR-0288). A till never hosts
	// such a plugin; it keeps the fields because the signature covers them.
	Answer          string `json:"answer,omitempty"`
	StoreRefPointer string `json:"store_ref_pointer,omitempty"`
	OrderRefPointer string `json:"order_ref_pointer,omitempty"`
}

// ManifestChannelWebhookVerify is the signature rule.
type ManifestChannelWebhookVerify struct {
	Header   string `json:"header"`
	Alg      string `json:"alg"`
	Encoding string `json:"encoding"`
	// Canonical and SequenceHeader describe the signed string of a delivery
	// webhook (ADR-0215); the host, not the plugin, applies them.
	Canonical      string `json:"canonical,omitempty"`
	SequenceHeader string `json:"sequence_header,omitempty"`
	SecretSource   string `json:"secret_source,omitempty"`
	// ADR-0288 Decision 6, all omitempty: a manifest without them signs
	// exactly as before.
	Separator       string `json:"separator,omitempty"`
	TimestampHeader string `json:"timestamp_header,omitempty"`
	TimestampUnit   string `json:"timestamp_unit,omitempty"`
	MaxAgeS         int    `json:"max_age_s,omitempty"`
	TokenScheme     string `json:"token_scheme,omitempty"`
}

// adoptablePaymentKeys returns the hint keys that equal a payment entry key of
// this manifest, deduped, in manifest order. A hint key the manifest does not
// declare is ignored (ut-docs#6928).
func adoptablePaymentKeys(entries []ManifestEntry, hint []string) []string {
	if len(hint) == 0 {
		return nil
	}
	in := make(map[string]bool, len(hint))
	for _, k := range hint {
		in[k] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range entries {
		if e.Type == "payment" && in[e.Key] && !seen[e.Key] {
			seen[e.Key] = true
			out = append(out, e.Key)
		}
	}
	return out
}
