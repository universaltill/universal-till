package pages

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/catimport/barcode"
	"github.com/universaltill/universal-till/internal/approvalkey"
	"github.com/universaltill/universal-till/internal/catalogtypes"
	"github.com/universaltill/universal-till/internal/clock"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diagnostics"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/handover"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/iconid"
	"github.com/universaltill/universal-till/internal/keypull"
	"github.com/universaltill/universal-till/internal/kiosk"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/catalog"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/internal/pluginsettingsreport"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/shopdetails"
	"github.com/universaltill/universal-till/internal/ui"
)

// rejectRemoteFiscalPostureWrite refuses key when it names either of the
// two signing-device posture settings — the flat wire name or an explicit
// per-country row — for the cloud SetSetting directive specifically
// (ADR-0083, ut-docs#1767, independent review finding).
//
// Both keys are owner-only everywhere else: settings_page.go's upsert/save
// handlers both gate them behind canPerform("fiscal_tse_override"),
// because ADR-0048 treats them as a compliance-critical flag, not ordinary
// shop config. This directive has no HTTP session to check a role
// against, so — same as the country-change guard in SetSetting below,
// which also takes its fail-closed half unconditionally because nobody
// here can authorize the other half — it refuses these two names outright
// rather than silently writing them (or, worse, silently NOT writing: the
// per-country split would otherwise have turned a remote "set false"
// revocation into a no-op that still reported success, because the flat
// wire name resolves to a real per-country row everywhere else but this
// handler used to write it verbatim as a dead, un-suffixed key — fail-open
// in exactly the direction that matters, since the till keeps selling on
// the stale "true" row).
// refuseShopWideDirectiveOnAdditionalTill (ut-docs#2998): a cloud
// set_setting / set_till_setting for a key that is not per-till is main-till
// only, like the catalog directives (requirePrimaryDirective): on a till
// that follows a main till a local write would be reverted by the next admin
// pull, so it is refused with nothing written -- the till's fail-closed half
// of the cloud withholding both types from satellites (ut-cloud
// anyTillDirectiveTypes, ut-docs#2633). Not a write-through: a directive has
// no operator for the main till to authorise.
func refuseShopWideDirectiveOnAdditionalTill(ctx context.Context, d *common.Deps, key string) error {
	if data.SettingScope(key) == data.SettingPerTill {
		return nil
	}
	return requirePrimaryDirective(ctx, d)
}

func rejectRemoteFiscalPostureWrite(d *common.Deps, key string) error {
	logicalKey, _ := resolveFiscalPostureKey(d, key)
	if logicalKey == tseCredentialHeldKey { // ut-docs#7050: restore-detection bookkeeping, never remote
		return fmt.Errorf("%s is bookkeeping and cannot be set via a remote directive", logicalKey)
	}
	if tillOwnedFiscalKey(logicalKey) { // ut-docs#8922: provider choice, environment and proof come from the till's own screens
		return fmt.Errorf("%s is written by the till and cannot be set via a remote directive", logicalKey)
	}
	if logicalKey == wireKeySigningDeviceConfigured || logicalKey == wireKeySigningDeviceFailingSince ||
		(logicalKey == fiscal.KeySystemOfRecord && signingProviderMarket(d)) { // needs the owner's PIN (ADR-0241 point 6)
		return fmt.Errorf("fiscal posture (%s) is owner-only and cannot be set via a remote directive", logicalKey)
	}
	return nil
}

// allowedRemoteTillSettingKeys is the till-side whitelist for the
// set_till_setting directive (ut-docs#2289; Decision 1 of the shared
// portal-till configuration design in universaltill/ut-docs#2306). Since
// ut-docs#5349 it is DERIVED from the typed settings registry
// (data.AgentSettings, internal/data/settings_registry.go): the entries that
// are RemoteWritable and tier normal or sensitive. There is no second list --
// a key is remote-writable by adding a registry entry with a tier AND a
// validation rule in cloudSetTillSetting (a registry type that needs a
// special rule and has none is refused, fail closed). ut-cloud's
// AllowedTillSettingKeys derives from the artefact the registry generates
// (docs/till-settings-registry.json); this set is the one that holds when the
// portal is stale or wrong, so it is re-checked here rather than trusted.
//
// Never in it, by decision: printer addresses/device paths, payment-terminal
// pairing, fiscal/TSE credentials or posture, PINs, network or sync topology,
// store.country (its fiscal side-effects are SetSetting's job), anything
// tier secret or never. The read-only decisions of ut-docs#3390 (retention,
// currency, shop type) are registry entries without RemoteWritable.
var allowedRemoteTillSettingKeys = data.RemoteWritableKeys()

// reportedReadOnlyTillSettingKeys are reported to the cloud so my. can show
// them, but are never remote-writable (ut-docs#3390): shortening retention
// deletes records (the legal minimums and the confirm live at the till), the
// currency changes the meaning of every price and report, and the shop type
// drives tax/fiscal defaults. Derived from the registry: reportable
// (ReadValue, tier normal|sensitive) and not remote-writable.
//
// The one gated cloud-driven currency write is not a directive: ADR-0163
// amendment 2026-10-16 (ut-docs#4539) -- the main till adopts the shop
// currency from the cached entitlement block before its first sale, once
// per shop value and never mid-sale (reconcileShopCurrency,
// shop_currency.go).
var reportedReadOnlyTillSettingKeys = func() []string {
	var out []string
	for _, s := range data.AgentSettings {
		if !allowedRemoteTillSettingKeys[s.Key] && s.ReadValue && !s.Secret &&
			(s.Tier == data.SettingTierNormal || s.Tier == data.SettingTierSensitive) {
			out = append(out, s.Key)
		}
	}
	return out
}()

// cloudSetTillSetting is the set_till_setting hook: whitelist check, then the
// SAME value validation the local settings form for that key applies
// (ut-docs#2306's design: "the till still validates each payload exactly as
// it would the same action performed by hand"), then the write and the state
// re-derive the generic SetSetting hook also does (kiosk.idle_reset_seconds
// lives in the derived State, so without it the new window wouldn't apply
// until a restart). A refused key or value writes nothing and re-derives
// nothing.
//
// expect (ut-docs#5349, ADR-0175 amendment 13.4) is the compare-and-set: nil
// = no check; otherwise the stored value the proposer saw ("" = unset) must
// still be what the till holds -- the raw stored value, the entry's default
// where nothing is stored, or the value the heartbeat report shows for it --
// or the write is refused with a "changed since"
// message and nothing is written.
func cloudSetTillSetting(ctx context.Context, d *common.Deps, rederive func(context.Context), key, value string, expect *string) (string, error) {
	return cloudSetTillSettingCond(ctx, d, rederive, key, value, expect, cloudsync.TillSettingCond{})
}

// cloudSetTillSettingCond is cloudSetTillSetting plus the shop-config version
// rules (design-B 4.2/4.3): the tier the cloud believes the key has must be the
// till's own (tier_mismatch), and ver/base_ver are checked against the key's
// setting_meta -- base_ver older than the till's version is a conflict, a ver
// not newer is stale -- both refusing with nothing written. The version check
// repeats atomically inside the write (SettingsRepo.SetFromCloud). No fields =
// an older cloud's unconditional write, as before.
func cloudSetTillSettingCond(ctx context.Context, d *common.Deps, rederive func(context.Context), key, value string, expect *string, cond cloudsync.TillSettingCond) (string, error) {
	if !allowedRemoteTillSettingKeys[key] {
		return "", tillSettingRefusal(tillSettingNotAllowed, "%s is not a remote-configurable till setting", key)
	}
	if err := refuseShopWideDirectiveOnAdditionalTill(ctx, d, key); err != nil {
		return "", &cloudsync.ReasonError{Key: tillSettingMainTillOnly, Message: err.Error(), Cause: err}
	}
	entry, _ := data.LookupAgentSetting(key)
	// The till's registry is the authority: a portal that is stale about a
	// key's tier must not push it through a weaker (or different) gate.
	if cond.Tier != "" && cond.Tier != entry.Tier {
		return "", &cloudsync.ReasonError{Key: cloudsync.ReasonSettingTierMismatch,
			Message: key + " has a different protection tier on this till; nothing was changed"}
	}
	if err := settingVersionRefusal(key, d.Settings.CheckCloudVersion(ctx, key, cond.Ver, cond.BaseVer, cond.BaseOrigin)); err != nil {
		return "", err
	}
	if expect != nil {
		if err := checkExpectedTillSetting(ctx, d, entry, *expect); err != nil {
			return "", err
		}
	}
	// The prior value, for the audit row an applied change writes (review
	// of ut-docs#3390: a remote setting change has no operator at the till,
	// so — like rename_till and the quick-button layout — it is audited).
	oldValue, _, _ := d.Settings.Get(ctx, key)
	value = strings.TrimSpace(value)
	// Registry-driven validation (ut-docs#5349): bool, int and enum entries
	// are checked from their type, bounds and options, and stored in the
	// entry's own spelling. Free text needs nothing. A key whose type needs
	// a special rule is handled below; one that has none is refused.
	switch entry.Type {
	case data.SettingTypeBool:
		// Mirrors the local handlers: strconv.ParseBool, stored as the
		// entry's On/Off spelling.
		b, err := strconv.ParseBool(value)
		if err != nil {
			return "", tillSettingRefusal(tillSettingInvalidValue, "%s must be true or false", key)
		}
		value = entry.Stored(b)
	case data.SettingTypeInt:
		n, err := strconv.Atoi(value)
		if err != nil || n < entry.Min || n > entry.Max {
			return "", tillSettingRefusal(tillSettingInvalidValue, "%s must be between %d and %d %s", key, entry.Min, entry.Max, entry.Unit)
		}
		value = strconv.Itoa(n)
	case data.SettingTypeEnum:
		if len(entry.Options) > 0 {
			if key == keyPrinterReceiptPolicy {
				value = strings.ToLower(value) // the local form case-folds
			}
			if !slices.Contains(entry.Options, value) {
				return "", tillSettingRefusal(tillSettingInvalidValue, "%s must be one of %s", key, strings.Join(entry.Options, ", "))
			}
		}
	case data.SettingTypeText:
		if ok, err := entry.MatchesPattern(value); err != nil {
			return "", err
		} else if !ok {
			if key == keyEODTime || key == keyReportsBusinessDayStart {
				return "", tillSettingRefusal(tillSettingTimeFormat, "%s must be a time as HH:MM, for example 05:00", key)
			}
			return "", tillSettingRefusal(tillSettingInvalidValue, "%s does not have the expected form", key)
		}
	}
	undo := func() {}
	// Keys with a rule the type alone cannot express.
	switch key {
	case keyPrinterReceiptPolicy:
		// Permitted by the installed country plugin (ADR-0089 Decision 2).
		// The former DE-only lock (Decision 3) was removed core-wide by
		// ut-docs#2286/universal-till#1188. Unlike the local form, an
		// unknown value is refused rather than silently defaulted.
		if allowed, ok := receiptPolicyAskerFor(d.Db).AskReceiptPolicy(ctx); !receiptPolicyPermitted(value, allowed, ok) {
			return "", tillSettingRefusal(tillSettingInvalidValue, "%s is not permitted by the installed country plugin (allowed: %s)", key, strings.Join(allowed, ", "))
		}
	case common.KeyBrowsingMode:
		// The mode lives in RuntimeState (internal/ui reads d.CurrentState()
		// on every /ui/buttons render), so the generic rederive below is what
		// makes the sell screen's next paint pick it up.
		if common.ClampBrowsingMode(value) != value {
			return "", tillSettingRefusal(tillSettingInvalidValue, "%s must be one of category_tabs, all_filter_chips, strip_overflow", key)
		}
	case data.OrderTypePromptModeKey:
		// Fails closed, unlike the generic /api/settings door whose own case
		// leans on InitOrderTypePromptMode's fallback.
		if !validOrderTypePromptMode(value) {
			return "", tillSettingRefusal(tillSettingInvalidValue, "%s must be one of top, before_item, at_pay, off", key)
		}
	case data.BarcodeEnabledSymbologiesKey:
		// settings-barcode (ut-docs#3390): the whole set at once, as the JSON
		// id list the checklist stores; every id in the registry, never
		// empty (ErrEmptyBarcodeSymbologySet).
		v, err := remoteBarcodeSymbologySet(value)
		if err != nil {
			return "", fmt.Errorf("%s: %w", key, err)
		}
		value = v
	case common.KeyLocale:
		// The locale must be installed on this till. The local handler drops
		// an unknown one silently; a remote result says why nothing changed.
		if !httpx.InstalledLocale(value) {
			return "", tillSettingRefusal(tillSettingInvalidValue, "%s: language %q is not installed on this till", key, value)
		}
		msg, err := cloudSetShopLocale(ctx, d, rederive, value)
		if err == nil {
			_ = d.Settings.MarkCloudApplied(ctx, key, cond.Ver) // the language is written with its companions, then versioned
			auditRemoteTillSetting(ctx, d, key, oldValue, value)
		}
		return msg, err
	case common.KeyStaffLocales:
		// A comma-separated list, each matched to an installed locale, not
		// empty, the shop default always in it, stored in installed order.
		v, err := remoteStaffLocales(value)
		if err != nil {
			return "", fmt.Errorf("%s: %w", key, err)
		}
		value = v
	case keyEODEnabled, keyEODTime:
		// Never on without a time, and a change never closes the running day
		// at once, closes a day twice or drops its close (eod_carry.go).
		if key == keyEODEnabled && value == entry.On {
			if at, _, _ := d.Settings.Get(ctx, keyEODTime); !eodTimeRe.MatchString(strings.TrimSpace(at)) {
				return "", tillSettingRefusal(tillSettingTimeFirst, "%s: set the closing time first", key)
			}
		}
		u, err := carryEODChange(ctx, d, key, value)
		if err != nil {
			return "", err
		}
		undo = u
	default:
		// Fail closed: a list/enum entry with no rule above, or an unknown
		// type, has no remote validation on this till. Bool, int, plain enum
		// and text entries were fully checked by their type.
		switch entry.Type {
		case data.SettingTypeBool, data.SettingTypeInt, data.SettingTypeText:
		case data.SettingTypeEnum:
			if len(entry.Options) == 0 {
				return "", fmt.Errorf("%s has no remote validation rule on this till", key)
			}
		default:
			return "", fmt.Errorf("%s has no remote validation rule on this till", key)
		}
	}
	// settings-write:allow a cloud set_till_setting directive: a shop-wide key reaches this only on a main till (refuseShopWideDirectiveOnAdditionalTill, ut-docs#2998); a per-till key is local by definition
	if err := settingVersionRefusal(key, d.Settings.SetFromCloud(ctx, key, value, cond.Ver, cond.BaseVer, cond.BaseOrigin)); err != nil {
		undo()
		return "", err
	}
	auditRemoteTillSetting(ctx, d, key, oldValue, value)
	switch key {
	case data.OrderTypePromptModeKey:
		httpx.InitOrderTypePromptMode(value)
	case data.NotificationsEnabledSettingsKey:
		applyNotificationsEnabled(ctx, d, value == entry.On)
	}
	if rederive != nil {
		rederive(ctx)
	}
	return key + " = " + value, nil
}

// Codes of the refusals above (data.message_key); my. has the words.
const (
	tillSettingNotAllowed   = "till_settings.error.not_allowed"
	tillSettingMainTillOnly = "till_settings.error.main_till_only"
	tillSettingInvalidValue = "till_settings.error.invalid_value"
	tillSettingTimeFormat   = "till_settings.error.time_format"
	tillSettingTimeFirst    = "till_settings.error.time_first"
)

func tillSettingRefusal(code, format string, args ...any) error {
	return &cloudsync.ReasonError{Key: code, Message: fmt.Sprintf(format, args...)}
}

// settingVersionRefusal turns the repo's version errors into the reason codes
// my. translates; any other error passes through.
func settingVersionRefusal(key string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, data.ErrSettingConflict):
		return &cloudsync.ReasonError{Key: cloudsync.ReasonSettingConflict, Cause: err,
			Message: key + " was changed on this till after the edit was made; nothing was overwritten"}
	case errors.Is(err, data.ErrSettingStaleVersion):
		return &cloudsync.ReasonError{Key: cloudsync.ReasonSettingStale, Cause: err,
			Message: key + " already has this version or a newer one; nothing was changed"}
	}
	return err
}

// settingMetaReport is one core setting's version in the check-in report.
type settingMetaReport struct {
	Ver    int64  `json:"ver"`
	Origin string `json:"origin"`
	At     string `json:"at,omitempty"` // RFC 3339, display only (ordering is by ver)
}

// remoteTillSettingsMetaReport is the version of every reported registry key
// (design-B 4.3: the report reads the setting_meta rows, not a constant). A
// key never versioned reads ver 1, origin till. Only registry keys are ever
// reported and no value rides along, so a secret-tier key leaks nothing but
// its version.
func remoteTillSettingsMetaReport(ctx context.Context, d *common.Deps) map[string]settingMetaReport {
	stored, _ := d.Settings.SettingMetaAll(ctx)
	out := make(map[string]settingMetaReport, len(data.AgentSettings))
	for _, s := range data.AgentSettings {
		if s.Tier == data.SettingTierNever || !data.ValidSettingTier(s.Tier) {
			continue
		}
		m, ok := stored[s.Key]
		if !ok {
			m = data.SettingMeta{Ver: 1, Origin: data.SettingOriginTill}
		}
		r := settingMetaReport{Ver: m.Ver, Origin: m.Origin}
		if !m.At.IsZero() {
			r.At = m.At.UTC().Format(time.RFC3339)
		}
		out[s.Key] = r
	}
	return out
}

// checkExpectedTillSetting is the compare-and-set of set_till_setting's
// `expect`. Unchanged means the raw stored value equals expect, or the value
// the heartbeat reports for the key does (a proposer saw the report, which
// shows the applied default where nothing is stored).
//
// The check and the write are separate steps: a local Settings save landing
// between them is overwritten. Directives run one at a time on the cloud
// sync loop and the window is a few microseconds; a conditional UPDATE in
// the settings repo would close it if that ever matters.
func checkExpectedTillSetting(ctx context.Context, d *common.Deps, entry data.AgentSetting, expect string) error {
	expect = strings.TrimSpace(expect)
	raw, found, _ := d.Settings.Get(ctx, entry.Key)
	if strings.TrimSpace(raw) == expect {
		return nil
	}
	if (!found || strings.TrimSpace(raw) == "") && entry.Default != "" && expect == entry.Default {
		return nil // unset reads as the entry's default
	}
	if reported, ok := tillSettingsReportFor(ctx, d, []data.AgentSetting{entry})[entry.Key]; ok && reported == expect {
		return nil
	}
	return fmt.Errorf("changed since the proposal: %s is not %q any more, nothing was written", entry.Key, expect)
}

// auditRemoteTillSetting records an applied set_till_setting under the
// "system" actor (auditCloudDirective): entity "settings", the key, the
// value before and after. Every remote-writable key is shop configuration a
// shop owner sees on its Settings card (no secrets), so both values are
// recorded as-is.
func auditRemoteTillSetting(ctx context.Context, d *common.Deps, key, oldValue, newValue string) {
	auditCloudDirective(ctx, d, "settings", key, "cloud_till_setting_set", map[string]any{
		"key": key, "old": oldValue, "new": newValue, "via": "cloud",
	})
}

// remoteBarcodeSymbologySet validates a set_till_setting value for the
// barcode symbology set: a JSON array of registry ids, none unknown, none
// repeated, at least one. Returns the canonical JSON (registry order).
func remoteBarcodeSymbologySet(raw string) (string, error) {
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return "", errors.New(`must be a JSON list of barcode type ids, e.g. ["EAN13","CODE128"]`)
	}
	picked := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := barcode.Default().Lookup(id); !ok {
			return "", fmt.Errorf("unknown barcode type %q", id)
		}
		if picked[id] {
			return "", fmt.Errorf("barcode type %q is listed more than once", id)
		}
		picked[id] = true
	}
	if len(picked) == 0 {
		return "", data.ErrEmptyBarcodeSymbologySet
	}
	out := make([]string, 0, len(picked))
	for _, id := range barcode.Default().IDs() {
		if picked[id] {
			out = append(out, id)
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// remoteStaffLocales validates a set_till_setting value for the staff
// languages exactly as POST /api/settings/staff-languages does, the list
// arriving comma-separated instead of as repeated form fields.
func remoteStaffLocales(raw string) (string, error) {
	available := httpx.AvailableLocales()
	picked := map[string]bool{}
	for _, v := range strings.Split(raw, ",") {
		if strings.TrimSpace(v) == "" {
			continue
		}
		m := httpx.MatchLocale(v, available)
		if m == "" {
			return "", fmt.Errorf("language %q is not installed on this till", strings.TrimSpace(v))
		}
		picked[m] = true
	}
	if len(picked) == 0 {
		return "", errors.New("select at least one language")
	}
	if def := httpx.DefaultStaffLocale(); def != "" && !picked[def] {
		return "", fmt.Errorf("the shop's default language (%s) can't be removed from the list", def)
	}
	ordered := make([]string, 0, len(picked))
	for _, a := range available {
		if picked[a] {
			ordered = append(ordered, a)
		}
	}
	return strings.Join(ordered, ","), nil
}

// cloudSetShopLocale applies an already-validated shop language the way the
// Settings Language card does on a main till (POST /api/settings/save with
// locale): store.locale and the explicit-choice mark in one write (no
// country change may re-derive it afterwards, ut-docs#1074), then every
// browser's ut_lang override retired (ut-docs#2135), then the re-derive
// that republishes the default locale. The caller has already refused an
// additional till (shop-wide key).
func cloudSetShopLocale(ctx context.Context, d *common.Deps, rederive func(context.Context), locale string) (string, error) {
	locale = resolveShopLocalePick(ctx, d, locale, d.CurrentState().Country) // ut-docs#5751: keep the shop's region
	// settings-write:allow a cloud set_till_setting directive: shop-wide, so this runs only on a main till (refuseShopWideDirectiveOnAdditionalTill, ut-docs#2998)
	if err := d.Settings.SetMany(ctx, map[string]string{
		common.KeyLocale:          locale,
		common.KeyLocaleConfirmed: "true",
	}); err != nil {
		return "", err
	}
	retireLocaleOverrides(ctx, d.Settings)
	if rederive != nil {
		rederive(ctx)
	} else {
		httpx.SetDefaultLocale(locale)
	}
	return common.KeyLocale + " = " + locale, nil
}

// cloudRenameTill is the rename_till hook (ut-docs#3272): the owner renamed
// THIS till in the cloud. cloudsync.Tick only hands it a directive
// addressed to this till's own device id. The name is validated like the
// Settings rename (POST /api/settings/till-name) but refused rather than
// truncated (validateTillName), so the till reports back exactly the
// cloud's name. It is written to the key enroll.DeviceName reads for this
// till's role, so the next heartbeat reports it:
//   - main till: till.name, the Settings field — a plain local write (no
//     write-through: this IS the main till; no elevation: a cloud
//     directive has no operator, like every other hook);
//   - additional till: its own sync.till_name (per-till) — never till.name,
//     which there holds the main till's name (data.ShopWideSettingPrefixes)
//     and would be reverted by the next admin pull anyway.
//
// An unchanged name is applied with no write and no audit row.
func cloudRenameTill(ctx context.Context, d *common.Deps, raw string) (string, error) {
	name, err := validateTillName(raw)
	if err != nil {
		return "", err
	}
	if enroll.DeviceName(ctx, d.Settings) == name {
		return "name unchanged", nil
	}
	// ut-docs#3308: never a name another till in the shop uses. ut-cloud
	// refuses that before queueing; this is the till's own check, against
	// the roster it holds (the cloud's view can be behind it).
	if taken, err := tillNameTaken(ctx, d, name); err != nil {
		return "", err
	} else if taken {
		return "", errTillNameTaken
	}
	key := "till.name"
	if tillFollowsMain(ctx, d) {
		key = "sync.till_name"
		if err := d.Settings.Set(ctx, "sync.till_name", name); err != nil {
			return "", err
		}
	} else {
		// settings-write:allow a cloud rename_till on the main till (tillFollowsMain is false here): the main till owns till.name, so a local write is the write-through's own end
		if err := d.Settings.Set(ctx, "till.name", name); err != nil {
			return "", err
		}
	}
	auditCloudDirective(ctx, d, "settings", key, "till_name_changed", map[string]any{"name": name, "via": "cloud", "key": key})
	if key == "till.name" {
		renameOwnRegisterAfterTill(ctx, d, name) // ut-docs#4022
	}
	return "till renamed", nil
}

// remoteTillSettingsReport is the read side (ut-docs#2306 Decision 2,
// proposed ADR-0095, pending merge): the current value of every whitelisted
// key, unset ones as "", for the heartbeat's device record — the cloud's
// till-settings forms pre-fill from this so the merchant sees applied state,
// not just what was queued. Only whitelisted keys are ever reported; nothing
// else in the settings table rides along.
//
// ut-docs#3390: the read-only keys (reportedReadOnlyTillSettingKeys) ride
// along too, and the keys added then report the value the till actually
// applies — the default where nothing is stored — since my. renders them
// as checkboxes and checklists, where "" would read as "off".
func remoteTillSettingsReport(ctx context.Context, d *common.Deps) map[string]string {
	return tillSettingsReportFor(ctx, d, data.AgentSettings)
}

// tillSettingsReportMaxReadOnlyValue bounds a read-only text value in the
// report. Writable values are never truncated: they are the baseline a
// proposal's `expect` is compared against.
const tillSettingsReportMaxReadOnlyValue = 200

// tillSettingsReportFor builds the report from registry entries
// (ut-docs#5349): every normal/sensitive entry that is remote-writable or
// readable, with its value; a secret entry only as "set" / "not set"; a
// never entry, an entry without a valid tier and anything unreadable not at
// all. The key set is bounded by the registry, and only registry keys are
// ever reported.
func tillSettingsReportFor(ctx context.Context, d *common.Deps, entries []data.AgentSetting) map[string]string {
	out := make(map[string]string, len(entries))
	secret := map[string]bool{}
	writable := data.RemoteWritableKeysOf(entries)
	for _, s := range entries {
		v, found, _ := d.Settings.Get(ctx, s.Key)
		switch {
		case s.Tier == data.SettingTierNever || !data.ValidSettingTier(s.Tier):
			// invisible (fail closed), whatever the Secret flag says
		case s.Secret || s.Tier == data.SettingTierSecret:
			secret[s.Key] = true
			out[s.Key] = data.SettingSecretNotSet
			if found && strings.TrimSpace(v) != "" {
				out[s.Key] = data.SettingSecretSet
			}
		case writable[s.Key]:
			// An entry added after the registry reports what the till applies
			// while nothing is stored, so my. never shows an empty choice.
			if s.MinTillVersion != "" && strings.TrimSpace(v) == "" {
				v = s.Default
			}
			out[s.Key] = v
		case s.ReadValue:
			if len(v) > tillSettingsReportMaxReadOnlyValue {
				cut := tillSettingsReportMaxReadOnlyValue
				for cut > 0 && !utf8.RuneStart(v[cut]) {
					cut-- // never split a multi-byte character
				}
				v = v[:cut]
			}
			out[s.Key] = v
		}
	}
	// Keys whose applied value is not the raw row.
	set := func(key, v string) {
		if _, ok := out[key]; ok && !secret[key] {
			out[key] = v
		}
	}
	st := d.CurrentState()
	// Defaults that follow another choice of the shop (ut-docs#8963).
	set(keyReceiptShowTrackingQR, strconv.FormatBool(receiptDesignFromSettings(ctx, d).ShowTrackingQR))
	set(data.KeyCashierQuickAdd, strconv.FormatBool(cashierQuickAdd(ctx, d)))
	set(common.KeyCurrencyDisplay, common.ClampCurrencyDisplay(out[common.KeyCurrencyDisplay]))
	if ids, err := data.NewSettingsRepo(d.Db).EnabledBarcodeSymbologies(ctx); err == nil {
		if b, err := json.Marshal(ids); err == nil {
			set(data.BarcodeEnabledSymbologiesKey, string(b))
		}
	}
	for _, key := range []string{data.CatalogImportBarcodeFromSKUDefaultKey, data.CatalogPrePackUnitPriceEnabledKey} {
		if _, ok := out[key]; ok && !secret[key] && out[key] != "1" {
			out[key] = "0" // absent reads as off (data/barcode_settings.go)
		}
	}
	set(common.KeyAllowNegativeInventory, strconv.FormatBool(st.AllowNegativeInventory))
	set(common.KeyIdleLock, strconv.Itoa(st.IdleLockMinutes))
	set(common.KeyKioskPaymentMode, common.ClampKioskPaymentMode(st.KioskPaymentMode))
	set(common.KeyLocale, httpx.DefaultLocale())
	if _, ok := out[common.KeyStaffLocales]; ok && !secret[common.KeyStaffLocales] {
		out[common.KeyStaffLocales] = strings.Join(httpx.StaffLocalesFor(out[common.KeyStaffLocales], httpx.DefaultLocale(), httpx.AvailableLocales()), ",")
	}
	set(common.KeyCurrency, st.Currency)
	if v, ok := out[common.KeyReportRetentionMode]; ok && v == "" && !secret[common.KeyReportRetentionMode] {
		out[common.KeyReportRetentionMode] = common.ReportRetentionModeTill // unset means "till"
	}
	return out
}

// remoteTillSettingOptions is the choice list my. offers for a setting whose
// options exist only on the till (ut-docs#3390): the languages installed
// here, for the shop language and the staff languages.
func remoteTillSettingOptions() map[string][]string {
	locales := slices.Clone(httpx.AvailableLocales())
	return map[string][]string{
		common.KeyLocale:       locales,
		common.KeyStaffLocales: slices.Clone(locales),
	}
}

// cloudSetQuickButtonLayout is the set_quick_button_layout hook: reorders
// the sale-screen quick buttons from the cloud's layout panel through
// ui.ButtonStore.ApplyReportedLayout. Gated to the primary till
// (requirePrimaryDirective) for the same reason the LAN reorder route is
// (ut-docs#1697): shortcut_buttons syncs shop-wide as a primary-wins admin
// table, so a write applied on a replica would vanish on the next admin pull.
//
// ut-docs#2562: the payload must be exactly the set remoteQuickButtonsReport
// sends (the visible grid head, implicit tiles included); a hidden, unknown,
// duplicate or missing code is refused by name and nothing is written. The
// codes are dealt into the slots those tiles hold, hidden rows keeping theirs
// (ut-docs#2709), and implicit tiles at or before the last moved position are
// materialised in the same transaction.
func cloudSetQuickButtonLayout(ctx context.Context, d *common.Deps, barcodes []string) (string, error) {
	if len(barcodes) == 0 {
		return "", fmt.Errorf("missing barcodes")
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	n, err := cloudButtonStore(d).ApplyReportedLayout(ctx, barcodes)
	if err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "quick_buttons", "-", "quick_button_layout_set", map[string]any{"barcodes": barcodes})
	return fmt.Sprintf("layout applied to %d buttons", n), nil
}

// unrecognisedBackofficeReplica is true for a replica (a primary_url is
// set) in display.mode backoffice that has no valid sync.till_role yet, so
// its check-in carries no till_role for ut-cloud's seal-target exclusion
// (ut-docs#7970; till-user-directives.md §1a rule (b)). Such a till reports
// no directive_key.
func unrecognisedBackofficeReplica(ctx context.Context, d *common.Deps) bool {
	if d.SyncPrimaryURL(ctx) == "" {
		return false
	}
	if mode, _, _ := d.Settings.Get(ctx, "display.mode"); mode != "backoffice" {
		return false
	}
	role, _, _ := d.Settings.Get(ctx, tillRoleSettingsKey)
	return !data.ValidTillRole(strings.TrimSpace(role))
}

// remoteStoreNameReport is the read side for DeviceExtra's `store_name`
// (ut-docs#3246): the main till's store.name setting, normalised the way
// Settings → My shop saves it, so a name edited on the till shows up in my.
// Only the main till calls it (the caller gates on SyncPrimaryURL, like
// users): it is the one place the shop decides.
//
// The cloud adopts the reported name only while no cloud rename
// (a set_setting store.name directive) is still pending for the shop, so a
// rename made in my. wins until this till acks it, and after that the
// till's name is authoritative. The ordering is by that directive ack, never
// by comparing clocks: a till without an RTC can boot with a wrong clock.
//
// ok is false — and the key is left out, which the cloud reads as "nothing
// to adopt" — on a read error, an unset name, or one NormalizeStoreName
// refuses (blank, a placeholder such as "My Store", too long, control or
// bidi characters), so a default never overwrites the shop's real name.
func remoteStoreNameReport(ctx context.Context, d *common.Deps) (string, bool) {
	raw, found, err := d.Settings.Get(ctx, common.KeyStoreName)
	if err != nil {
		logging.L().Warnf("cloudsync: store name report failed: %v", err)
		return "", false
	}
	if !found {
		return "", false
	}
	name, err := config.NormalizeStoreName(raw)
	if err != nil {
		return "", false
	}
	return name, true
}

// remoteCityReport is the read side for DeviceExtra's `city` (ADR-0238 d1,
// ut-docs#7717): store.city through config.NormalizePlaceName. ok is false,
// and the key is left out, on a read error, an unset city or a refused one.
func remoteCityReport(ctx context.Context, d *common.Deps) (string, bool) {
	raw, found, err := d.Settings.Get(ctx, shopdetails.KeyCity)
	if err != nil || !found {
		return "", false
	}
	city, err := config.NormalizePlaceName(raw)
	if err != nil {
		return "", false
	}
	return city, true
}

// remoteCountryReport is the read side for DeviceExtra's `country`
// (ut-docs#4020): the shop's store.country choice from setup, so the shop
// profile in my. can show where the shop is registered. Any till reports it
// (it is shop-wide, like currency). Only a stored two-letter A-Z code is
// reported; an unset country (CurrentState defaults to "GB", which is not a
// choice), a read error or anything else is left out, which the cloud reads
// as "nothing to show". It never blocks a check-in.
func remoteCountryReport(ctx context.Context, d *common.Deps) (string, bool) {
	raw, found, err := d.Settings.Get(ctx, common.KeyCountry)
	if err != nil {
		logging.L().Warnf("cloudsync: country report failed: %v", err)
		return "", false
	}
	if !found {
		return "", false
	}
	c := strings.ToUpper(strings.TrimSpace(raw))
	if len(c) != 2 || c[0] < 'A' || c[0] > 'Z' || c[1] < 'A' || c[1] > 'Z' {
		return "", false
	}
	return c, true
}

// quickButtonsReportByteBudget bounds the marshalled quick_buttons list
// (ut-docs#2562). Realistic size is ~150 B per entry (about 75 KiB for the
// 500-entry cap); a var so tests can shrink it.
var quickButtonsReportByteBudget = 512 << 10

// remoteQuickButtonsReport returns the visible sale-screen grid head for
// DeviceExtra (ut-docs#2562): ui.ReportableTiles of LoadGrid, each entry
// {barcode, label (ui.ReportLabel), sort_order (index in the list), item_id,
// color}, plus total, the number of visible tiles. ok=false on a read error,
// a degraded read (hidden tiles could be listed) or an over-budget payload:
// the caller leaves both keys out and the cloud keeps its copy.
func remoteQuickButtonsReport(ctx context.Context, d *common.Deps) (list []map[string]any, total int, ok bool) {
	grid, degraded, err := cloudButtonStore(d).LoadGrid(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: quick button layout report failed: %v", err)
		return nil, 0, false
	}
	if degraded {
		logging.L().Warnf("cloudsync: quick button layout report skipped: sale-screen read degraded")
		return nil, 0, false
	}
	head, total := ui.ReportableTiles(grid)
	list = make([]map[string]any, 0, len(head))
	for i, b := range head {
		// item_id + color (ut-docs#2368): a tile has no colour of its own —
		// it shows its item's items.color — so the cloud panel recolours a
		// tile by queueing update_item_details for item_id. color is always
		// present ("" = none) so the cloud can tell an uncoloured item from
		// an older till that doesn't report colour at all.
		list = append(list, map[string]any{
			"barcode": b.Code, "label": ui.ReportLabel(b.Label), "sort_order": i,
			"item_id": b.ItemID, "color": b.Color,
		})
	}
	raw, err := json.Marshal(list)
	if err != nil || len(raw) > quickButtonsReportByteBudget {
		logging.L().Warnf("cloudsync: quick buttons report is %d bytes (budget %d, err %v); not sent", len(raw), quickButtonsReportByteBudget, err)
		return nil, 0, false
	}
	return list, total, true
}

// quickButtonsReportRefresh is how often the quick_buttons report is re-sent
// although the sell screen did not change; a var for tests.
var quickButtonsReportRefresh = 30 * time.Minute

// quickButtonsReportGate decides, per check-in, whether the `quick_buttons` /
// `quick_buttons_total` report rides along (ut-docs#2562): only when the sell
// screen's report version (ui.QuickButtonsReportVersion: the catalog-only sell
// generation + enabled symbologies, not sync_admin_version, which every
// check-in's settings rewrite bumps; two cheap reads) moved since the last
// report that got through, or quickButtonsReportRefresh passed. Absent keys
// mean "keep what you have". add runs in DeviceExtra, commit in AfterTick,
// both on the check-in goroutine (the mutex covers the rest).
type quickButtonsReportGate struct {
	mu      sync.Mutex
	sent    bool
	sentSum string
	sentAt  time.Time
	pending bool
	// pendingSum is the content fingerprint the pending report was built at.
	pendingSum string
	// salt is the newest fingerprint (cloudsync.Hooks.StateSalt): the report
	// version when tracked, else a hash of the built list, so a changed sell
	// screen moves the check-in state hash (the lists themselves are skipped
	// by it, ut-docs#7617) and an unchanged untracked one never forces a POST.
	salt string
	// posted: a /v1/stores/sync POST of this tick's body got a 2xx
	// (markPosted); only then may commit record the report as sent.
	posted bool
	// postFailed: this tick's same-tick follow-up report POST failed, so the
	// rebuilt report (pending) never reached the cloud (markPostFailed).
	postFailed bool
}

// markPosted is cloudsync.Hooks.ReportPosted's half (ut-docs#7617).
func (g *quickButtonsReportGate) stateSalt() []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	return []byte(g.salt)
}

func (g *quickButtonsReportGate) markPosted() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.posted = true
}

// markPostFailed is cloudsync.Hooks.ReportPostFailed's half: the tick ends
// contacted=true err=nil although the follow-up POST failed, so commit must
// not record the version that follow-up carried (ut-docs#2562).
func (g *quickButtonsReportGate) markPostFailed() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.postFailed = true
}

// add puts the report into extra when it should be sent. The version is read
// BEFORE the build, so a change in between moves it past the one recorded and
// the next check-in re-sends. An untracked version (no row, read error) is
// fingerprinted by its built list instead. The report is attached when its
// fingerprint differs from the last one a POST carried, or on the refresh
// timer; a refresh-only attach does not move the state hash, so it rides the
// next POST (ut-docs#7617).
func (g *quickButtonsReportGate) add(ctx context.Context, d *common.Deps, extra map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pending = false
	ver, tracked, err := cloudButtonStore(d).QuickButtonsReportVersion(ctx)
	tracked = tracked && err == nil
	sum := ""
	if tracked {
		sum = fmt.Sprintf("v:%d|%s", ver.Sell, ver.Symbologies)
		g.salt = sum
		if g.sent && sum == g.sentSum && time.Since(g.sentAt) < quickButtonsReportRefresh {
			return
		}
	}
	list, total, ok := remoteQuickButtonsReport(ctx, d)
	if !ok {
		return
	}
	if !tracked {
		raw, _ := json.Marshal(map[string]any{"l": list, "t": total})
		h := sha256.Sum256(raw)
		sum = "h:" + hex.EncodeToString(h[:])
		g.salt = sum
		if g.sent && sum == g.sentSum && time.Since(g.sentAt) < quickButtonsReportRefresh {
			return
		}
	}
	extra["quick_buttons"] = list
	extra["quick_buttons_total"] = total
	g.pending, g.pendingSum = true, sum
}

// commit is AfterTick's half: a tick whose POST carried the report and got a
// 2xx (markPosted) records its fingerprint and time. A 304 tick, a failed
// POST or a failed follow-up leaves the gate as it was, so the report stays
// pending for the next POST.
func (g *quickButtonsReportGate) commit(_ context.Context, _ bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending && g.posted && err == nil && !g.postFailed {
		g.sent, g.sentSum, g.sentAt = true, g.pendingSum, time.Now()
	}
	g.pending, g.posted, g.postFailed = false, false, false
}

// remoteReportMaxGroupItems caps the per-group `items` list in the
// modifier_groups device report (ut-docs#2472). The heartbeat is a status
// report, not a catalogue sync: a group directly linked to thousands of
// items would otherwise inflate every heartbeat. `items_total` always
// carries the real count so the cloud can say "and N more".
const remoteReportMaxGroupItems = 200

// Count caps for the config report, matching what ut-cloud keeps when it
// stores the report (handlers/stores.go), so the till never sends what the
// cloud would truncate anyway (2026-09-23 review, ut-docs#2472).
const (
	remoteReportMaxCategories = 1000
	remoteReportMaxGroups     = 500
	remoteReportMaxOptions    = 100
	remoteReportMaxIDs        = 500
	remoteReportMaxStations   = 200
)

// configReportByteBudget bounds the marshalled size of the three config
// lists in one heartbeat. ut-cloud refuses a sync body over 4 MiB, and a
// refused sync also means no directives for this till, so a shop whose menu
// is too big leaves the lists out (with a warning) instead of losing its
// whole heartbeat. A var so tests can shrink it.
var configReportByteBudget = 1 << 20

// configReportRefresh is how often an UNCHANGED config report is re-sent.
// Between refreshes the lists go only when their content changes; the cloud
// keeps its last copy when the keys are absent. The periodic re-send lets a
// cloud that lost its copy recover. A var so tests can set it to 0.
var configReportRefresh = 30 * time.Minute

// configReportGate decides, per heartbeat, whether the config lists ride
// along (content changed since the last POST that carried them, or the
// refresh period passed). One per hooks set. The lists are skipped by the
// check-in state hash (cloudsync.GatedReportKeys); contentSum is folded in
// through Hooks.StateSalt instead, so a content change forces a POST and a
// refresh-only attach rides the next one (ut-docs#7617). add runs in
// DeviceExtra, markPosted in ReportPosted, commit in AfterTick.
type configReportGate struct {
	mu         sync.Mutex
	contentSum [sha256.Size]byte // newest built content (the state salt)
	hasContent bool
	postedSum  [sha256.Size]byte // content of the last POST that carried the lists
	postedAt   time.Time
	hasPosted  bool
	pending    bool
	pendingSum [sha256.Size]byte
	posted     bool
	postFailed bool
}

func (g *configReportGate) markPosted() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.posted = true
}

func (g *configReportGate) markPostFailed() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.postFailed = true
}

// salt is the content fingerprint for the state hash (nil before the first
// successful build).
func (g *configReportGate) salt() []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.hasContent {
		return nil
	}
	return append([]byte(nil), g.contentSum[:]...)
}

// commit records the lists as sent only when this tick's POST carried them.
func (g *configReportGate) commit(_ context.Context, _ bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending && g.posted && err == nil && !g.postFailed {
		g.postedSum, g.postedAt, g.hasPosted = g.pendingSum, time.Now(), true
	}
	g.pending, g.posted, g.postFailed = false, false, false
}

// add puts categories / modifier_groups / kitchen_stations (and, on the
// main till, users) into extra when
// they should be sent. A read error, an over-budget payload or an unchanged
// config within the refresh period leaves all three keys out: the cloud
// reads a missing key as "keep what you have", whereas an empty list would
// wipe its copy.
func (g *configReportGate) add(ctx context.Context, d *common.Deps, extra map[string]any) {
	g.mu.Lock()
	g.pending = false
	g.mu.Unlock()
	cats := remoteCategoriesReport(ctx, d)
	groups := remoteModifierGroupsReport(ctx, d)
	stations := remoteKitchenStationsReport(ctx, d)
	optionSets := remoteOptionSetsReport(ctx, d)
	if cats == nil || groups == nil || stations == nil || optionSets == nil {
		return
	}
	lists := map[string]any{"categories": cats, "modifier_groups": groups, "kitchen_stations": stations, "option_sets": optionSets}
	for key, report := range shopSetupReports {
		if askedSetupReports[key] && !entitlement.AsksSetupReport(ctx, d.Settings, key) {
			continue
		}
		if v := report(ctx, d); v != nil {
			lists[key] = v
		}
	}
	// users (reference/till-user-directives.md §5) come from the main till
	// only: it is the one place user changes are decided (ADR-0115 §1).
	// Same hash gate and budget as the menu lists.
	if d.SyncPrimaryURL(ctx) == "" {
		users := remoteUsersReport(ctx, d)
		if users == nil {
			return
		}
		lists["users"] = users
	}
	raw, err := json.Marshal(lists)
	if err != nil {
		logging.L().Warnf("cloudsync: config report marshal failed: %v", err)
		return
	}
	if len(raw) > configReportByteBudget {
		logging.L().Warnf("cloudsync: config report is %d bytes, over the %d-byte budget; not sent", len(raw), configReportByteBudget)
		return
	}
	sum := sha256.Sum256(raw)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.contentSum, g.hasContent = sum, true
	if g.hasPosted && sum == g.postedSum && time.Since(g.postedAt) < configReportRefresh {
		return
	}
	g.pending, g.pendingSum = true, sum
	for k, v := range lists {
		extra[k] = v
	}
}

// cloudRoleReport is one entry of the main till's `roles` check-in report
// (ADR-0128 §5, ut-docs#3323): the immutable key, the label (a built-in
// role's in the till's UI language, a cloud role's as stored), the origin
// ("builtin" | "cloud") and the granted actions, sorted, never null.
type cloudRoleReport struct {
	Role   string   `json:"role"`
	Label  string   `json:"label"`
	Origin string   `json:"origin"`
	Grants []string `json:"grants"`
}

// rolesReportByteBudget bounds the marshalled roles report. ut-cloud
// refuses a sync body over 4 MiB, and the gate re-sends a report until a
// check-in gets through, so an oversized report would fail every heartbeat
// from then on; it is left out instead (review of ut-docs#3323). A var so
// tests can shrink it.
var rolesReportByteBudget = 1 << 20

// builtinRoleLabel is a built-in role's label in locale: its users.role.*
// key, or the stored label when no key exists (T falls back to the raw key,
// which must never reach my.).
func builtinRoleLabel(locale, role, stored string) string {
	key := "users.role." + role
	if v := httpx.T(locale, key); v != key {
		return v
	}
	return stored
}

// rolesReportGate decides, per check-in, whether the main till's `roles` /
// `permission_actions` report rides along (ADR-0128 §5, ut-docs#3323): only
// when the admin generation (sync_admin_version) moved since the last
// report that got through, so the steady state costs nothing. Separate
// from configReportGate: its trigger is the generation, not a content hash
// and a refresh period. One per hooks set: add runs in DeviceExtra, commit
// in AfterTick, both on the check-in goroutine (the mutex covers the rest).
type rolesReportGate struct {
	mu sync.Mutex
	// sent/sentGen: a report got through since process start, built at
	// generation sentGen. The first check-in after start always sends.
	sent    bool
	sentGen int64
	// pending/pendingGen: this check-in's DeviceExtra carried a report built
	// at a tracked generation pendingGen, waiting for the outcome.
	pending    bool
	pendingGen int64
	// postFailed: see quickButtonsReportGate.postFailed.
	postFailed bool
}

// markPostFailed: the tick's same-tick follow-up report POST failed though the
// tick ended contacted=true err=nil; commit must not record that report.
func (g *rolesReportGate) markPostFailed() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.postFailed = true
}

// add puts roles and permission_actions into extra when they should be
// sent. The generation is read BEFORE the snapshot, so a change between
// the two reads moves the generation past the one recorded and the next
// check-in re-sends. Untracked (no counter row): sent on every check-in.
// A read error leaves both keys out and logs (the cloud keeps its last
// copy) — never fails the heartbeat.
func (g *rolesReportGate) add(ctx context.Context, d *common.Deps, extra map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pending = false
	gen, tracked := data.NewSyncAdminRepo(d.Db).AdminGeneration(ctx)
	if tracked && g.sent && gen == g.sentGen {
		return
	}
	roles, actions, err := data.NewAuthRepo(d.Db).RolesReport(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: roles report: %v", err)
		return
	}
	locale := httpx.DefaultLocale()
	out := make([]cloudRoleReport, 0, len(roles))
	for _, r := range roles {
		label := r.Label
		if r.Origin != data.RoleOriginCloud {
			label = builtinRoleLabel(locale, r.Role, r.Label)
		}
		out = append(out, cloudRoleReport{Role: r.Role, Label: label, Origin: r.Origin, Grants: r.Grants})
	}
	raw, err := json.Marshal(map[string]any{"roles": out, "permission_actions": actions})
	if err != nil || len(raw) > rolesReportByteBudget {
		// Over budget: leave both keys out, and don't retry until the
		// generation moves, rather than re-reading every check-in.
		logging.L().Warnf("cloudsync: roles report is %d bytes (budget %d, err %v); not sent", len(raw), rolesReportByteBudget, err)
		if tracked {
			g.sent, g.sentGen = true, gen
		}
		return
	}
	extra["roles"] = out
	extra["permission_actions"] = actions
	g.pending, g.pendingGen = tracked, gen
}

// commit is AfterTick's half: a check-in that carried a report and got
// through records its generation; any other outcome leaves the gate as it
// was, so the next check-in re-sends. "Got through" is contacted && err ==
// nil, which tick() returns only after the /v1/stores/sync POST was
// accepted, or when the conditional check-in skipped the POST because this
// body's state hash (which covers DeviceExtra, this report included)
// equals the last accepted POST's, i.e. the cloud already holds it.
func (g *rolesReportGate) commit(_ context.Context, contacted bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending && contacted && err == nil && !g.postFailed {
		g.sent, g.sentGen = true, g.pendingGen
	}
	g.pending, g.postFailed = false, false
}

// reset forgets what was sent: called on a satellite, so a till promoted
// to main till later sends at its first check-in as main.
func (g *rolesReportGate) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sent, g.pending = false, false
}

// capIDs trims an id list to remoteReportMaxIDs.
func capIDs(ids []string) []string {
	ids = nonNilIDs(ids)
	if len(ids) > remoteReportMaxIDs {
		return ids[:remoteReportMaxIDs]
	}
	return ids
}

// nonNilIDs returns ids as-is, or an empty (never nil) slice, so a category
// with no links serialises as `[]` rather than `null` — the cloud decodes
// these lists into slices and must be able to tell "nothing linked" from
// "not reported".
func nonNilIDs(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
}

// remoteCategoriesReport is the read side for DeviceExtra's `categories`
// (ut-docs#2472, ADR-0095 Decision 2): every category, active or not, in
// ListCategories' own sort_order/name order, each with the ordered modifier
// groups linked to it and the kitchen stations it routes to — the three
// reads the categories admin screen itself makes, so the cloud's category
// editor pre-fills from applied state, not what was queued. Same "report
// what's actually there, never fail the heartbeat" pattern as
// remoteQuickButtonsReport above, except that a read error returns nil
// (never an empty list, which the cloud would store as "none").
func remoteCategoriesReport(ctx context.Context, d *common.Deps) []map[string]any {
	cats, err := data.NewCatalogRepo(d.Db).ListCategories(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: categories report failed: %v", err)
		return nil
	}
	groupLinks, err := data.NewModifierRepo(d.Db).AllCategoryModifierGroupLinks(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: categories report (modifier group links) failed: %v", err)
		return nil
	}
	stationRoutes, err := data.NewPOSRepo(d.Db).AllCategoryStationRoutes(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: categories report (station routes) failed: %v", err)
		return nil
	}
	if len(cats) > remoteReportMaxCategories {
		cats = cats[:remoteReportMaxCategories]
	}
	out := make([]map[string]any, 0, len(cats))
	for _, c := range cats {
		out = append(out, map[string]any{
			"id":        c.ID,
			"name":      c.Name,
			"parent_id": c.ParentID,
			"color":     c.Color,
			// Manage-shop catalog contract §3.6: the icon id ("" = none)
			// and the sale-screen flag, the wire's inverse of
			// categories.sell_screen_hidden. The icon is the one the sale
			// screen actually draws (ut-docs#2717): a library tile an
			// older till stored as a path reports as its id, a photo as
			// "" — so my. shows what the till shows.
			"icon": iconid.EffectiveIcon(c.ImagePath, c.Icon),
			// icon_stored is the raw icon column, set even while a photo
			// hides it (icon above is the displayed one), so my.'s picker
			// shows the icon actually stored (ut-docs#3585).
			"icon_stored":         c.Icon,
			"show_on_sale_screen": !c.SellScreenHidden,
			"sort_order":          c.SortOrder,
			"active":              c.IsActive,
			// Contract §3.9 rule 5: the SHA-256 of the photo the till
			// serves ("" for none or a library icon), so my. can tell an
			// image it set from one set on the till. Categories are not in
			// the catalog snapshot; they ride this report.
			"image_sha256":       cloudsync.ServedImageSHA256(c.ImagePath),
			"modifier_group_ids": capIDs(groupLinks[c.ID]),
			"station_ids":        capIDs(stationRoutes[c.ID]),
		})
	}
	return out
}

// remoteModifierGroupsReport is the read side for DeviceExtra's
// `modifier_groups` (ut-docs#2472, ADR-0095 Decision 2): every group in the
// shop once — active or not, assigned or not, the ADR-0101 shop-wide view —
// with its options, the categories it is linked to and the items it is
// DIRECTLY linked to (never category inheritance), all off the single
// ListAllModifierGroupsWithAssignments read behind /modifiers. `items` is
// capped at remoteReportMaxGroupItems; `items_total` is the real count.
// Option price deltas travel as integer minor units (`price_delta_minor`),
// the same boundary form the repo stores. A read error logs and returns nil
// (see configReportGate) rather than failing the heartbeat.
func remoteModifierGroupsReport(ctx context.Context, d *common.Deps) []map[string]any {
	groups, err := data.NewModifierRepo(d.Db).ListAllModifierGroupsWithAssignments(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: modifier groups report failed: %v", err)
		return nil
	}
	if len(groups) > remoteReportMaxGroups {
		groups = groups[:remoteReportMaxGroups]
	}
	// ut-docs#8365: each option's allergen declaration, the catalogue
	// snapshot's three keys. A read error reports not declared.
	declared, err := data.NewAllergenRepo(d.Db).All(ctx, data.AllergenOption)
	if err != nil {
		logging.L().Warnf("cloudsync: modifier option allergens report failed: %v", err)
	}
	examples := optionTaxExamples(ctx, d)
	out := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		opts := g.Options
		if len(opts) > remoteReportMaxOptions {
			opts = opts[:remoteReportMaxOptions]
		}
		options := make([]map[string]any, 0, len(opts))
		for _, o := range opts {
			row := map[string]any{
				"id":                o.ID,
				"name":              o.Name,
				"price_delta_minor": o.PriceDeltaMinor,
				"sort_order":        o.SortOrder,
				"active":            o.IsActive,
				"allergens":         nil, // not declared
				"may_contain":       nil,
				"dietary":           nil,
				// "" = none; a till that does not know the field leaves the
				// key out.
				"tax_code_id": o.TaxCodeID,
			}
			if a := declared[o.ID]; a != nil {
				row["allergens"], row["may_contain"], row["dietary"] = a.Allergens, a.MayContain, a.Dietary
			}
			options = append(options, row)
		}
		categoryIDs := make([]string, 0, len(g.Categories))
		for _, c := range g.Categories {
			categoryIDs = append(categoryIDs, c.ID)
		}
		reported := g.Items
		if len(reported) > remoteReportMaxGroupItems {
			reported = reported[:remoteReportMaxGroupItems]
		}
		items := make([]map[string]any, 0, len(reported))
		for _, it := range reported {
			items = append(items, map[string]any{"id": it.ID, "name": it.Name})
		}
		row := map[string]any{
			"id":           g.ID,
			"name":         g.Name,
			"required":     g.Required,
			"min_select":   g.MinSelect,
			"max_select":   g.MaxSelect,
			"sort_order":   g.SortOrder,
			"active":       g.IsActive,
			"options":      options,
			"category_ids": capIDs(categoryIDs),
			"items":        items,
			"items_total":  len(g.Items),
		}
		if ex := examples[g.ID]; ex != nil {
			row["tax_example"] = ex
		}
		out = append(out, row)
	}
	return out
}

// remoteOptionSetsReport is the read side for DeviceExtra's `option_sets`
// (ut-docs#3319), remoteModifierGroupsReport's twin: every option set once,
// active or not, in the till's own (creation) order, with its values in
// sort order and the items it is applied to (item_option_sets) — the
// cross-reference my. needs to disable Delete on a used set and name the
// items without a second round trip. Off the single
// ListOptionSetsWithItems read (two queries + one for links, never one per
// set). Caps reuse the modifier-group ones — sets at remoteReportMaxGroups,
// values at remoteReportMaxOptions, `items` at remoteReportMaxGroupItems with
// `items_total` the real count. A read error logs and returns nil (see
// configReportGate) rather than failing the heartbeat.
func remoteOptionSetsReport(ctx context.Context, d *common.Deps) []map[string]any {
	sets, err := data.NewOptionSetRepo(d.Db).ListOptionSetsWithItems(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: option sets report failed: %v", err)
		return nil
	}
	if len(sets) > remoteReportMaxGroups {
		sets = sets[:remoteReportMaxGroups]
	}
	out := make([]map[string]any, 0, len(sets))
	for _, s := range sets {
		vals := s.Values
		if len(vals) > remoteReportMaxOptions {
			vals = vals[:remoteReportMaxOptions]
		}
		values := make([]map[string]any, 0, len(vals))
		for _, v := range vals {
			values = append(values, map[string]any{"id": v.ID, "value": v.Value, "sort_order": v.SortOrder})
		}
		reported := s.Items
		if len(reported) > remoteReportMaxGroupItems {
			reported = reported[:remoteReportMaxGroupItems]
		}
		items := make([]map[string]any, 0, len(reported))
		for _, it := range reported {
			items = append(items, map[string]any{"id": it.ID, "name": it.Name})
		}
		out = append(out, map[string]any{
			"id":          s.ID,
			"name":        s.Name,
			"active":      s.IsActive,
			"values":      values,
			"items":       items,
			"items_total": len(s.Items),
		})
	}
	return out
}

// remoteKitchenStationsReport is the read side for DeviceExtra's
// `kitchen_stations` (ut-docs#2472, ADR-0095 Decision 2): of every station,
// enabled or not, its id, name, destination type (printer | display |
// both), enabled flag and has_printer (whether a printer address is set on
// this till), so my.'s kitchen stations node can list, edit and route to
// them (ADR-0255 Proposed, class 3b; review record
// 2026-12-20-kitchen-station-directives). The destination type used to stay
// on the till as "LAN topology"; it travels now by that decision. The
// printer ADDRESS still never leaves the till (the same line
// remoteTillSettingsReport draws by never whitelisting printer.address):
// has_printer is a bare boolean. A read error logs and returns nil (see
// configReportGate) rather than failing the heartbeat.
func remoteKitchenStationsReport(ctx context.Context, d *common.Deps) []map[string]any {
	stations, err := data.NewPOSRepo(d.Db).ListKitchenStations(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: kitchen stations report failed: %v", err)
		return nil
	}
	if len(stations) > remoteReportMaxStations {
		stations = stations[:remoteReportMaxStations]
	}
	out := make([]map[string]any, 0, len(stations))
	for _, s := range stations {
		out = append(out, map[string]any{
			"id": s.ID, "name": s.Name, "destination_type": s.DestinationType,
			"enabled": s.Enabled, "has_printer": strings.TrimSpace(s.PrinterAddress) != "",
		})
	}
	return out
}

// StartCloudSync wires the ADR-0018 directive hooks to the till's real
// action paths and starts the cloud sync loop. Every hook is the same move
// an operator makes locally — remote installs still go through the
// download-token + Ed25519 verification path, remote settings through the
// same store + state re-derive as the settings pages.
//
// The cloud link (ADR-0117, ut-docs#2824) plugs in here: its nudges kick a
// check-in through d.CloudSyncNow, and every check-in's outcome goes back
// to it so it re-reads its tier and role; its newest link_version feeds
// the conditional check-in (ut-docs#2827).
func StartCloudSync(ctx context.Context, d *common.Deps, rederive func(context.Context), wg *sync.WaitGroup) {
	hooks := buildCloudHooks(d, rederive)
	wireCloudLinkHooks(d, &hooks)
	wireKeyPullHooks(startKeyPull(ctx, d), &hooks)
	cloudsync.Start(ctx, d.Cfg, d.Db, hooks, wg)
	cloudsync.StartOrderTracking(ctx, d.Cfg, d.Db, d.OrderTrackingNow, wg)
}

// wireCloudLinkHooks connects the check-in loop to the cloud link: kicks
// in, and each check-in's start and outcome out — the start so a nudge is
// relayed to the replicas only after the check-in it caused (ut-docs#2893).
// d.CloudLink's methods are nil-safe.
func wireCloudLinkHooks(d *common.Deps, hooks *cloudsync.Hooks) {
	hooks.Kick = d.CloudSyncNow
	hooks.BeforeTick = func() { d.CloudLink.TickStarting() }
	// Chained, not replaced: buildCloudHooks' own AfterTick (the roles
	// report gate, ut-docs#3323) still sees every outcome.
	prev := hooks.AfterTick
	hooks.AfterTick = func(ctx context.Context, contacted bool, err error) {
		if prev != nil {
			prev(ctx, contacted, err)
		}
		d.CloudLink.CheckedIn(contacted)
	}
	hooks.LinkVersion = d.CloudLink.LinkVersion
}

// wireKeyPullHooks asks for the shop's provider keys after each check-in that
// reached the cloud (throttled inside the client; it never blocks the loop).
func wireKeyPullHooks(c *keypull.Client, hooks *cloudsync.Hooks) {
	prev := hooks.AfterTick
	hooks.AfterTick = func(ctx context.Context, contacted bool, err error) {
		if prev != nil {
			prev(ctx, contacted, err)
		}
		if contacted && err == nil {
			c.Kick(keypull.TriggerCheckIn)
		}
	}
}

// buildCloudHooks is StartCloudSync's hook set, split out so tests can
// exercise the wiring (which hook handles which directive, what the device
// report carries) without starting the sync goroutine.
func buildCloudHooks(d *common.Deps, rederive func(context.Context)) cloudsync.Hooks {
	configGate := &configReportGate{}
	rolesGate := &rolesReportGate{}
	qbGate := &quickButtonsReportGate{}
	// This till's directive key (till-user-directives.md §1): created
	// lazily by DeviceExtra at the first check-in on any till; opened only
	// by main-till hooks behind requirePrimaryDirective (user directives,
	// set_plugin_secret, import_customers).
	directiveKeys := directivekey.Shared()
	perTill := newPerTillRuntime(d, directiveKeys)
	return cloudsync.Hooks{
		// Tax codes, receipt logo, tables, registers and test print from my.
		ShopSetup: shopSetupHooks(d),
		// ADR-0176: the notices pull asks for the till's default UI language.
		NoticeLang: httpx.DefaultLocale,
		// ADR-0234 section 5: follow the main till the cloud vouches for
		// (a no-op unless tills.main_handover_enabled is on).
		MainDesignation: func(ctx context.Context, des handover.Designation) { applyMainDesignation(ctx, d, des) },
		SetSetting: func(ctx context.Context, key, value string) (string, error) {
			// First, so a refused store.country never reaches the fiscal
			// posture reset below.
			if err := rejectRemoteLANAccessWrite(key); err != nil {
				return "", err
			}
			if err := refuseShopWideDirectiveOnAdditionalTill(ctx, d, key); err != nil {
				return "", err
			}
			if err := rejectRemoteFiscalPostureWrite(d, key); err != nil {
				return "", err
			}
			if err := rejectRealSalesOn(ctx, d, key, value); err != nil {
				return "", err
			}
			// ut-docs#4295: display.mode is per-till, so the check above
			// lets it through on a joined till; the till-role rules still
			// hold. A directive has no operator to confirm the
			// additional → satellite change, so it is refused, not run.
			// ADR-0251 switch: only "", "0" or "1", as at the upsert.
			if key == modeAnyRoleSetting && !validModeAnyRoleValue(value) {
				return "", fmt.Errorf("%s must be 0 or 1", modeAnyRoleSetting)
			}
			if key == "display.mode" {
				if !validDisplayMode(value) {
					return "", fmt.Errorf("display.mode must be one of register, backoffice, self_order")
				}
				if role := ownTillRole(ctx, d); displayModeRoleRefusal(ctx, d, role, value) != "" {
					logging.L().Infof("cloud set_setting display.mode=%q refused on a %s till", value, role)
					return "", fmt.Errorf("display.mode %q is not allowed on a %s till (change the device profile at the till)", value, role)
				}
			}
			// ut-docs#1750: the third writer of store.country, and the one
			// with no HTTP caller to authorize — so it takes the
			// fail-closed half of the invariant unconditionally: a shop
			// moved to another market loses a fiscal posture that was only
			// ever proven for the old one. Before the write, so a failure
			// cannot leave the country moved with the posture still set.
			countryChanged := key == common.KeyCountry && countryChanging(d, value)
			if key == common.KeyCountry {
				if err := clearFiscalStateForCountryChange(ctx, d, "", value); err != nil {
					return "", err
				}
			}
			// ut-docs#6747 (was #5894 F1): the cloud checks store.name with the
			// same rule before queueing; refuse here too (failed ack, nothing
			// written) so an older or hostile directive cannot store a name no
			// till writer accepts.
			if key == common.KeyStoreName {
				norm, err := config.CheckRemoteStoreName(value)
				if err != nil {
					return "", fmt.Errorf("store.name refused: %w", err)
				}
				value = norm
			}
			// settings-write:allow a cloud set_setting directive: a shop-wide key reaches this only on a main till (refuseShopWideDirectiveOnAdditionalTill, ut-docs#2998); a per-till key is local by definition
			if err := d.Settings.Set(ctx, key, value); err != nil {
				return "", err
			}
			if countryChanged {
				// ut-docs#1068: the new country's base plugins, as the wizard queues them.
				queueBasePluginsForCountryChange(ctx, d, value)
				startCustomerPhoneE164BackfillForCountryChange(d) // ut-docs#3992
			}
			if rederive != nil {
				rederive(ctx)
			}
			return key + " = " + value, nil
		},
		// set_till_setting (ut-docs#2289, design in ut-docs#2306): the
		// whitelisted, value-validated sibling of SetSetting above — see
		// cloudSetTillSetting for the list and the checks.
		SetTillSetting: func(ctx context.Context, key, value string, expect *string) (string, error) {
			return cloudSetTillSetting(ctx, d, rederive, key, value, expect)
		},
		SetTillSettingCond: func(ctx context.Context, key, value string, expect *string, cond cloudsync.TillSettingCond) (string, error) {
			return cloudSetTillSettingCond(ctx, d, rederive, key, value, expect, cond)
		},
		// rename_till (ut-docs#3272): the owner renamed this till in the
		// cloud; Tick already checked it names this device. See
		// cloudRenameTill.
		RenameTill: func(ctx context.Context, name string) (string, error) {
			return cloudRenameTill(ctx, d, name)
		},
		// save_shop_details (ut-docs#7725): a my. edit of the shop details.
		SaveShopDetails: func(ctx context.Context, baseRev int64, values map[string]string) (string, error) {
			return cloudSaveShopDetails(ctx, d, baseRev, values)
		},
		// print_report (ut-docs#2537): print a cloud-computed report on
		// this till; Tick already checked it names this device. See
		// cloudPrintReport.
		PrintReport: func(ctx context.Context, r cloudsync.PrintReport) (string, error) {
			return cloudPrintReport(ctx, d, r)
		},
		// kiosk_unlock (ut-docs#3466, ADR-0142 D3): release this till's
		// self-order kiosk pin, only in self-order mode. See
		// cloudKioskUnlock.
		KioskUnlock: func(ctx context.Context, directiveID, createdBy string) (string, error) {
			return cloudKioskUnlock(ctx, d, directiveID, createdBy)
		},
		// guest_order (ut-docs#4337, ADR-0159 §5): park a cloud guest
		// page's order as a pay-at-counter held order for its table, priced
		// by this till. Main-till only. See cloudGuestOrder.
		GuestOrder: func(ctx context.Context, o cloudsync.GuestOrder) (cloudsync.GuestOrderOutcome, error) {
			return cloudGuestOrder(ctx, d, o)
		},
		InstallPlugin: func(ctx context.Context, listingID string) (string, error) {
			return cloudInstallPluginDirective(ctx, d, listingID)
		},
		RemovePlugin: func(ctx context.Context, pluginID string) (string, error) {
			return cloudRemovePlugin(ctx, d, pluginID)
		},
		// ADR-0280 §3.3: the report plugins the report feed asks for.
		ReportPlugins: reportPluginHost{d: d},
		// Remote price edit (cloud Catalog table): the same single-column
		// update a local price change makes; the next snapshot push (hash
		// gate) reflects it back to the cloud automatically.
		SetPrice: func(ctx context.Context, itemID string, priceMinor int64) (string, error) {
			return cloudSetPrice(ctx, d, itemID, priceMinor)
		},
		RenameItem: func(ctx context.Context, itemID, name string) (string, error) {
			return cloudRenameItem(ctx, d, itemID, name)
		},
		// Create from the cloud. Idempotent on retry (same-name active item →
		// success without a duplicate); a taken barcode fails cleanly.
		CreateItem: func(ctx context.Context, name string, priceMinor int64, barcode string) (string, error) {
			return cloudCreateItem(ctx, d, name, priceMinor, barcode)
		},
		// Attach a (primary) barcode to an item or variant. AddBarcode owns
		// all the safety: availability, existence, active-only.
		AddBarcode: func(ctx context.Context, id, barcode string) (string, error) {
			return cloudAddBarcode(ctx, d, id, barcode)
		},
		// Retire from the cloud: same soft-deactivate a manager does locally
		// (variants of the item retire with it; a variant id retires just the
		// variant). It drops from the sale screen and the next snapshot.
		DeactivateItem: func(ctx context.Context, id string) (string, error) {
			return cloudDeactivateItem(ctx, d, id)
		},
		// Remote stock adjustment: the same movement record + connector event
		// a manual adjustment on the inventory page makes.
		AdjustStock: func(ctx context.Context, itemID, variantID, locationID string, delta float64, reason string) (string, error) {
			return cloudAdjustStock(ctx, d, itemID, variantID, locationID, delta, reason)
		},
		// type=receive (ut-docs#4795): the receipt the inventory page's goods-in
		// form records, with the unit cost.
		ReceiveStock: func(ctx context.Context, req cloudsync.ReceiveStockRequest) (string, error) {
			return cloudReceiveStock(ctx, d, req.ItemID, req.VariantID, req.LocationID, req.Quantity, req.CostPrice, req.Reason)
		},
		CountStock: func(ctx context.Context, req cloudsync.CountStockRequest) (string, error) {
			return cloudCountStock(ctx, d, req)
		},
		// fiscal_tse_ready (ADR-0053, ut-docs#802): the cloud finished
		// reseller-provisioning this shop's TSE — fetch the operational
		// credential once (single-use endpoint) and store it at rest;
		// fiscal.signing_device_configured flips true only on confirmed local receipt.
		FiscalTSEReady: func(ctx context.Context) (string, error) {
			return applyFiscalTSEReady(ctx, d)
		},
		// upsert_category (ut-docs#2323, ADR-0095 Decision 1): the cloud
		// panel's categories editor — same two repo calls categories_page.go
		// makes, same palette check. See cloudUpsertCategory.
		UpsertCategory: func(ctx context.Context, id, name, color string) (string, error) {
			return cloudUpsertCategory(ctx, d, id, name, color)
		},
		// Stock locations from my. (ut-docs#3383): the same POSRepo calls
		// and guards locations_page.go makes, main-till only, audited,
		// idempotent. See cloudCreateStockLocation.
		CreateStockLocation: func(ctx context.Context, name string) (string, error) {
			return cloudCreateStockLocation(ctx, d, name)
		},
		RenameStockLocation: func(ctx context.Context, id, name string) (string, error) {
			return cloudRenameStockLocation(ctx, d, id, name)
		},
		SetStockLocationActive: func(ctx context.Context, id string, active bool) (string, error) {
			return cloudSetStockLocationActive(ctx, d, id, active)
		},
		// Kitchen stations from my. (ADR-0255 Proposed, class 3b): the same
		// POSRepo calls the /kitchen-stations page makes, main-till only,
		// audited, idempotent; the printer address never travels. See
		// cloudSaveKitchenStation.
		SaveKitchenStation: func(ctx context.Context, id, name, destinationType string) (string, error) {
			return cloudSaveKitchenStation(ctx, d, id, name, destinationType)
		},
		SetKitchenStationEnabled: func(ctx context.Context, id string, enabled bool) (string, error) {
			return cloudSetKitchenStationEnabled(ctx, d, id, enabled)
		},
		// Register stock location from my. (ut-docs#3642): the same
		// POSRepo.SetRegisterLocation registers_page.go's edit makes,
		// main-till only, audited, idempotent. See cloudSetRegisterLocation.
		SetRegisterLocation: func(ctx context.Context, registerID, locationID string) (string, error) {
			return cloudSetRegisterLocation(ctx, d, registerID, locationID)
		},
		// update_category (ut-docs#2354): partial edit of an existing
		// category + its modifier-group and kitchen-station links, picked
		// from what the till last reported (#2472). See cloudUpdateCategory.
		UpdateCategory: func(ctx context.Context, id string, name, color *string, groupIDs, stationIDs *[]string) (string, error) {
			return cloudUpdateCategory(ctx, d, id, name, color, groupIDs, stationIDs)
		},
		// update_item_details (ut-docs#2324, ADR-0095 Decision 1): the cloud
		// panel's item "More…" disclosure form — a partial update of sku/
		// description/unit/colour/is_weighed/stock_untracked. See
		// cloudUpdateItemDetails for the nil-means-untouched contract and
		// why category/brand/tax-code are excluded.
		UpdateItemDetails: func(ctx context.Context, itemID string, sku, description, unit, color *string, isWeighed, stockUntracked *bool) (string, error) {
			return cloudUpdateItemDetails(ctx, d, itemID, sku, description, unit, color, isWeighed, stockUntracked)
		},
		// upsert_modifier_group (ut-docs#2322, ADR-0095 Decision 1): the
		// cloud panel's per-item modifier-group creator — CREATE-ONLY, same
		// scope cut as UpsertCategory above. See cloudUpsertModifierGroup.
		UpsertModifierGroup: func(ctx context.Context, itemID, name string, required bool, minSelect, maxSelect int, options []cloudsync.ModifierGroupOption) (string, error) {
			return cloudUpsertModifierGroup(ctx, d, itemID, name, required, minSelect, maxSelect, options)
		},
		// The manage-shop catalog directives (ut-docs
		// reference/manage-shop-catalog-api.md §3): main-till only,
		// one transaction each, audited, idempotent. See
		// cloudsync_catalog_wire.go.
		SaveItem: func(ctx context.Context, p data.ItemPatch) (string, error) {
			return cloudSaveItem(ctx, d, p)
		},
		SaveCategory: func(ctx context.Context, p data.CategorySave) (string, error) {
			return cloudSaveCategory(ctx, d, p)
		},
		DeleteCategory: func(ctx context.Context, id, moveItemsTo string) (string, error) {
			return cloudDeleteCategory(ctx, d, id, moveItemsTo)
		},
		DeleteItem: func(ctx context.Context, id string) (string, error) {
			return cloudDeleteItem(ctx, d, id)
		},
		// The cloud catalogue pull's till-side rules (ADR-0162 §4,
		// ut-docs#4463): the same live-basket check delete_item makes, the
		// tax-code screen's country rate rule, and the upload clean-up
		// cloudSaveItem does when an icon replaced a photo.
		CatalogItemInLiveBasket: func(ctx context.Context, id string) (bool, error) {
			return itemInLiveBasket(ctx, d, id)
		},
		CatalogTaxRateRefused: func(rateBP int, takeawayBP *int) bool {
			return taxCodeRatesRefusedForCountry(d.CurrentState().Country, rateBP, takeawayBP)
		},
		CatalogTakeawayRateMoved: func(ctx context.Context, tx *sql.Tx, id string, from, to data.TaxRates) (bool, error) {
			return followTakeawayTx(ctx, tx, d.Db, "system", id, from, to)
		},
		CatalogTakeawayChargeChanged: func() { takeawayChargeChanged(d.Db) },
		CatalogItemPhotoReplaced: func(itemID, clearedPath string) {
			removeReplacedItemUpload(itemID, clearedPath)
			// ut-docs#5124: the open basket's line follows the new icon.
			catalog.RefreshBasketPhoto(context.Background(), d, data.NewCatalogRepo(d.Db), itemID)
		},
		SaveModifierGroup: func(ctx context.Context, p data.ModifierGroupSave) (string, error) {
			return cloudSaveModifierGroup(ctx, d, p)
		},
		ModifierGroupUnused: func(ctx context.Context, id string) error {
			used, err := data.NewModifierRepo(d.Db).GroupInUse(ctx, id)
			if err == nil && used {
				err = &cloudsync.ReasonError{Key: modifierGroupInUse, Message: "an item or category still uses this modifier group"}
			}
			return err
		},
		DeleteModifierGroup: func(ctx context.Context, id string) (string, error) {
			return cloudDeleteModifierGroup(ctx, d, id)
		},
		SaveOptionSet: func(ctx context.Context, p data.OptionSetSave) (string, error) {
			return cloudSaveOptionSet(ctx, d, p)
		},
		DeleteOptionSet: func(ctx context.Context, id string) (string, error) {
			return cloudDeleteOptionSet(ctx, d, id)
		},
		// save_item_variant (ut-docs#3477): see cloudSaveItemVariant.
		SaveItemVariant: func(ctx context.Context, p data.VariantSave) (string, error) {
			return cloudSaveItemVariant(ctx, d, p)
		},
		// apply_item_option_sets (ut-docs#4163): see cloudApplyItemOptionSets.
		ApplyItemOptionSets: func(ctx context.Context, p cloudsync.ItemOptionSetsApply) (string, error) {
			return cloudApplyItemOptionSets(ctx, d, p)
		},
		// The till user directives (reference/till-user-directives.md §4):
		// main-till only, PIN opened with the directive key, one
		// transaction each, audited, idempotent. See
		// cloud_user_directives.go.
		// Sealed customer rows (ADR-0168 §5, ut-docs#4748): main till only.
		ImportCustomers: func(ctx context.Context, dir cloudsync.ImportCustomersDirective) (cloudsync.ImportCustomersResult, error) {
			return cloudImportCustomers(ctx, d, directiveKeys, dir)
		},
		// Change requests from my. for customers a paid shop holds in the
		// cloud (ADR-0276): main till only, sealed like the import.
		SaveCustomer: func(ctx context.Context, dir cloudsync.SaveCustomerDirective) (cloudsync.CustomerChangeResult, error) {
			return cloudSaveCustomer(ctx, d, directiveKeys, dir)
		},
		EraseCustomer: func(ctx context.Context, dir cloudsync.EraseCustomerDirective) (cloudsync.CustomerChangeResult, error) {
			return cloudEraseCustomer(ctx, d, dir)
		},
		// Promotion change requests from my. (ADR-0276): main till only.
		SavePromotion: func(ctx context.Context, p cloudsync.PromotionDirective) (string, error) {
			return cloudSavePromotion(ctx, d, p)
		},
		DeletePromotion: func(ctx context.Context, code string) (string, error) {
			return cloudDeletePromotion(ctx, d, code)
		},
		// Channel orders (ADR-0169 §9, ut-docs#4768): main till only.
		ApplyChannelOrder: func(ctx context.Context, o cloudsync.ChannelOrderDirective) (string, error) {
			return cloudApplyChannelOrder(ctx, d, o)
		},
		SaveUser: func(ctx context.Context, u cloudsync.UserDirective) (string, error) {
			return cloudSaveUser(ctx, d, directiveKeys, u)
		},
		SetUserPIN: func(ctx context.Context, u cloudsync.UserDirective) (string, error) {
			return cloudSetUserPIN(ctx, d, directiveKeys, u)
		},
		DeactivateUser: func(ctx context.Context, u cloudsync.UserDirective) (string, error) {
			return cloudDeactivateUser(ctx, d, directiveKeys, u)
		},
		// set_plugin_secret (ADR-0213): main till only; the apply lives in
		// internal/pluginsecretapply, never in cloudsync.
		SetPluginSecret: func(ctx context.Context, in cloudsync.PluginSecretDirective) (string, error) {
			return cloudSetPluginSecret(ctx, d, directiveKeys, in)
		},
		// plugin_event (ADR-0121 section 9, ut-docs#3162): main till only;
		// the delivery rules live in internal/plugineventdeliver.
		DeliverPluginEvent: func(ctx context.Context, e cloudsync.PluginEventDirective) (string, error) {
			return cloudDeliverPluginEvent(ctx, d, e)
		},
		// set_till_plugin_setting / run_plugin_action (shop-config-v1 4.4/4.5,
		// ut-docs#7436): any till role, this till's own rows. See
		// cloud_plugin_per_till.go.
		SetPerTillValue:     perTill.setValue,
		StartPluginAction:   perTill.startAction,
		PluginActionRunning: perTill.running,
		// The custom role directives (ADR-0128 §3): main-till only, one
		// transaction each, audited, idempotent. See
		// cloud_role_directives.go.
		SaveRole: func(ctx context.Context, r cloudsync.RoleDirective) (string, error) {
			return cloudSaveRole(ctx, d, r)
		},
		DeleteRole: func(ctx context.Context, r cloudsync.RoleDirective) (string, error) {
			return cloudDeleteRole(ctx, d, r)
		},
		// diagnostic_mode_revoke (ADR-0092 §1/§4, ut-docs#2169): Universal
		// Till ended this till's diagnostic session — clear the local flag
		// and drain that session's whole pending queue in one step. Same
		// settings store the local stop control writes, so the two paths
		// can never disagree about what "off" means.
		DiagnosticModeRevoke: func(ctx context.Context, sessionID string) (string, error) {
			msg, err := diagnostics.Revoke(ctx, d.Settings, sessionID)
			if err == nil {
				auditDiagnostics(ctx, d, "system", "diagnostics_revoked", map[string]any{"session_id": sessionID})
			}
			return msg, err
		},
		// set_quick_button_layout: the cloud's quick-sale button layout
		// panel — same UpdateOrder call the Designer's own reorder makes,
		// gated to the primary till. See cloudSetQuickButtonLayout.
		// set_category_order (contract §3.8, ut-docs#3075): the owner's
		// category order from my., main-till only. See
		// cloudSetCategoryOrder.
		SetCategoryOrder: func(ctx context.Context, ids []string) (string, error) {
			return cloudSetCategoryOrder(ctx, d, ids)
		},
		// set_category_item_order (contract §3.14, ut-docs#3105): the
		// owner's order of one category's items from my., main-till only.
		// See cloudSetCategoryItemOrder. ItemTilePositions fills the
		// snapshot's tile_pos (§3.7).
		SetCategoryItemOrder: func(ctx context.Context, categoryID string, itemIDs []string) (string, error) {
			return cloudSetCategoryItemOrder(ctx, d, categoryID, itemIDs)
		},
		ItemTilePositions: func(ctx context.Context) (map[string]int, error) {
			return cloudButtonStore(d).TilePositions(ctx)
		},
		// set_catalog_image (contract §3.9, ut-docs#3076): an item or
		// category image set or removed in my., main-till only. cloudsync
		// decodes it and fetches the bytes; see cloudSetCatalogImage.
		SetCatalogImage: func(ctx context.Context, img cloudsync.CatalogImage) (string, error) {
			return cloudSetCatalogImage(ctx, d, img)
		},
		SetQuickButtonLayout: func(ctx context.Context, barcodes []string) (string, error) {
			return cloudSetQuickButtonLayout(ctx, d, barcodes)
		},
		// The cloud's Design picker offers exactly what this till could pick
		// locally (built-in + plugin-contributed themes); applying one comes
		// back as a plain `set_setting theme` directive. cloudThemeOptions
		// resolves each label through the translator the same way the local
		// Settings <select> does (ut-docs#2015 review) — a plugin theme's
		// label is a translator key, so sending it raw would list
		// "theme.midnight.label" in the portal.
		DeviceExtra: func(ctx context.Context) map[string]any {
			themes := cloudThemeOptions(ctx, d)
			// One snapshot: the rate and the basis must come from the same
			// settings save (ut-docs#6327).
			st := d.CurrentState()
			extra := map[string]any{
				"theme":    d.CurrentState().Theme, // allow-listed check-in read (personal_display_render_3438_test.go)
				"themes":   themes,
				"problems": collectProblems(ctx, d),
				// ut-docs#2306 Decision 2 (proposed ADR-0095,
				// pending merge): the applied value of every
				// remote-configurable setting, for the portal's
				// forms.
				"till_settings": remoteTillSettingsReport(ctx, d),
				// Shop-config design 4.3: the version of each of those
				// keys (additive; an older cloud ignores it).
				"till_settings_meta": remoteTillSettingsMetaReport(ctx, d),
				// ut-docs#3390: the choices for the settings whose options
				// only the till knows (its installed languages).
				"till_setting_options": remoteTillSettingOptions(),
				// The shop's ISO 4217 currency and its minor-unit exponent,
				// so the cloud formats the config report's price deltas with
				// the right symbol and scale (ut-docs#2472). The till is the
				// authority on scale: the cloud's CLDR data disagrees for
				// PKR and has no IRT.
				"currency":          st.Currency,
				"currency_decimals": httpx.CurrencyByCode(st.Currency).Decimals,
				// ut-docs#6327: the shop's default tax rate (bp) and price
				// basis. The engine charges this rate on items with no tax
				// code (engine_config.go, ut-docs#3250). The cloud reads
				// them for channel sync, main till first. 0 is a real rate.
				"tax_rate_bp":   st.TaxRateBP,
				"tax_inclusive": st.TaxInclusive,
				// The till's UI language tag, for the cloud's status bar
				// ("EUR · de-DE", manage-shop catalog contract §3.6).
				"locale": httpx.DefaultLocale(),
				// ut-docs#3479: the devices this till knows it drives, for
				// my.'s Tills graph. Per till, main or additional. See
				// remotePeripheralsReport.
				"peripherals": remotePeripheralsReport(ctx, d),
				// ADR-0142 D5 (ut-docs#3466): whether this till is a
				// self-order kiosk (its own display.mode) and whether its
				// native shell intends to hold the OS pin (pushed by
				// MainActivity through mobile.SetKioskPinned on every
				// engage and release; always false off Android). It is the
				// shell's intent, not an OS-confirmed pin: startLockTask()
				// only requests one, and an unprovisioned device may
				// refuse the system dialog. my. offers Unlock kiosk only
				// when the latest check-in says self_order.
				"self_order":   inSelfOrderMode(ctx, d),
				"kiosk_pinned": kiosk.KioskPinned(),
			}
			// ADR-0214 (ut-docs#6969): the manifest-declared global plugin
			// settings, never a secret value, and (ut-docs#7436 review rounds
			// 4 and 5) every installed plugin with its install id and the
			// complete marker. One consistent pair or none: when the list
			// cannot be read the settings report is left out too, and the
			// cloud keeps its last report and removes nothing.
			if list, err := collectPluginList(ctx, d.Db); err != nil {
				logging.L().Warnf("cloudsync: plugin_list: %v", err)
			} else if rep, err := pluginsettingsreport.Collect(ctx, d.Db); err != nil {
				logging.L().Warnf("cloudsync: plugin_settings report: %v", err)
				extra["plugin_list"] = list
			} else {
				extra["plugin_settings"] = rep
				extra["plugin_list"] = list
			}
			// ut-docs#2472 (ADR-0095 Decision 2, read side): the applied
			// menu configuration — categories with their modifier-group and
			// kitchen-station links, every modifier group with options and
			// assignments, and station id+name only — for the cloud's
			// category/modifier editors to pre-fill from real state. Sent
			// only when it changed (see configReportGate).
			configGate.add(ctx, d, extra)
			addSigningState(ctx, d, extra)
			addTaxFiles(ctx, d, extra)
			// The visible sale-screen grid head + total, for the cloud's
			// layout panel (ut-docs#2562; every till reports, only the
			// main till applies the directive). See quickButtonsReportGate.
			qbGate.add(ctx, d, extra)
			// ut-docs#4020: the shop's country, for the shop profile in my.
			// See remoteCountryReport.
			if c, ok := remoteCountryReport(ctx, d); ok {
				extra["country"] = c
			}
			// ut-docs#5127 (design §2, fix H2): the key id of the till's
			// approval key on EVERY check-in, from a main and an additional
			// till alike (any till can move). The cloud cancels a freshly
			// pinned key whose device syncs without the same approval_kid,
			// so a thief's early pin dies at the genuine till's next sync.
			// Only the kid rides here: the cloud reads nothing else from
			// /sync, and the key itself is reported by the till's own POST
			// (enroll.kickApprovalKeyReport). Never blocks: no usable key
			// just reports nothing.
			if kid, ok := approvalkey.Shared().KeyID(); ok {
				extra["approval_kid"] = kid
			}
			// Every till's own directive key, on every check-in
			// (till-user-directives.md §1, shop-config-v1 §4.4 "Who
			// receives"): main, additional, satellite and self-order kiosk
			// alike, whatever credential it syncs with. Created here at
			// the first check-in; never rotated (demote/promote keeps the
			// file and kid). Holding it grants a replica nothing:
			// main-till types are skipped by Tick (mainTillOnlyTypes) and
			// refused by requirePrimaryDirective before any open.
			// ut-docs#7436 slice 2.
			//
			// A back-office replica reports role=backoffice, a main-till
			// role. It reports its key once it sends a valid till_role:
			// ut-cloud then excludes it from main-till seal targets
			// (claims.SealExcluded rule (b), till-user-directives.md §1a)
			// whatever credential it holds (ut-docs#7970). Until then (a
			// replica that joined an older main till, before its first
			// admin pull records sync.till_role) it reports and creates no
			// key, so the cloud can't seal main-till directives to it.
			if !unrecognisedBackofficeReplica(ctx, d) {
				if rep := directiveKeys.Report(); rep != nil {
					extra["directive_key"] = rep
				}
			}
			if d.SyncPrimaryURL(ctx) == "" {
				// ut-docs#3246: the shop name, so a rename saved under
				// Settings → My shop reaches my. See remoteStoreNameReport.
				if name, ok := remoteStoreNameReport(ctx, d); ok {
					extra["store_name"] = name
				}
				// ADR-0238 d1/d2 (ut-docs#7717, #7720): the shop's town or
				// city (tier 1) and the shared contact details (tier 2,
				// only while sharing is on, or a pending withdrawal).
				// cloudsync drops them before checkin-notice-v3 and strips
				// them while "Send usage facts" is off.
				if city, ok := remoteCityReport(ctx, d); ok {
					extra["city"] = city
				}
				if block, _ := shopdetails.Report(shopdetails.PaidDefaultSharing(func(k string) string { v, _, _ := d.Settings.Get(ctx, k); return v }, shopPaidNow(ctx, d))); block != nil {
					extra["shop_details"] = block
				}
				// ut-docs#2774: where replicas reach this main till on the
				// LAN, for their cloud-assisted re-discovery. See
				// mainTillLANAddress.
				if addr, ok := mainTillLANAddress(d); ok {
					extra[cloudsync.LANAddressKey] = addr
				}
				// ADR-0159 §1 (ut-docs#4337): the enabled tables a guest can
				// order from by phone, by guest token. See
				// remoteGuestTablesReport.
				if tables, ok := remoteGuestTablesReport(ctx, d); ok {
					extra[cloudsync.GuestTablesKey] = tables
				}
				if online, ok := remoteOnlineOrdersReport(ctx, d); ok {
					extra[cloudsync.OnlineOrdersField] = online
				}
				// ADR-0128 §5 (ut-docs#3323): roles and permission actions,
				// for my.'s role editor — only when the admin generation
				// moved since the last report that got through (see
				// rolesReportGate).
				rolesGate.add(ctx, d, extra)
			} else {
				rolesGate.reset()
			}
			return extra
		},
		// Records whether the check-in carrying a roles / quick-buttons
		// report got through (the gates' commit). wireCloudLinkHooks chains
		// onto it.
		ReportPostFailed: func() {
			rolesGate.markPostFailed()
			qbGate.markPostFailed()
			configGate.markPostFailed()
		},
		// ut-docs#7617: a POST of this tick's body got a 2xx; the config and
		// quick-button gates record "sent" only then (never on a 304 tick).
		CheckinStarted: func(ctx context.Context) func() { return settleSigningChange(ctx, d) },
		ReportPosted: func() {
			configGate.markPosted()
			qbGate.markPosted()
		},
		// The gated lists are skipped by the state hash; their content
		// fingerprints ride it here, so a change forces a POST promptly.
		StateSalt: func(context.Context) []byte {
			return append(configGate.salt(), qbGate.stateSalt()...)
		},
		AfterTick: func(ctx context.Context, contacted bool, err error) {
			rolesGate.commit(ctx, contacted, err)
			qbGate.commit(ctx, contacted, err)
			configGate.commit(ctx, contacted, err)
			// ADR-0289: cloudsync pulled the terms change notices before
			// this hook; raise or resolve their notification rows.
			if contacted && err == nil {
				publishTermsNotices(ctx, d)
			}
		},
		// ADR-0163 amendment 2026-10-16 (ut-docs#4539): adopt the shop's
		// currency from my. before the first sale, else report it.
		ShopCurrency: func(ctx context.Context) { reconcileShopCurrency(ctx, d) },
	}
}

// cloudInstallPlugin mirrors handleInstallFromMarketplace for a directive:
// same installer, same signature verification, same install-status records,
// same reload-and-rebuild-menu tail. Cloud directives carry no version, so
// this installs the marketplace's current release — historical behavior,
// unchanged.
func cloudInstallPlugin(ctx context.Context, d *common.Deps, listingID string) (string, error) {
	return cloudInstallPluginVersion(ctx, d, listingID, "")
}

// cloudInstallPluginVersion is cloudInstallPlugin with an optional version
// pin. The LAN plugin sync (syncPullPlugins, ut-docs#460) passes the
// PRIMARY's recorded version so a replica converges to the version the shop
// actually runs — not whatever the marketplace happens to serve as latest
// (a primary pinned behind latest would otherwise silently fork its
// replicas). version=="" keeps the unpinned latest-release behavior.
func cloudInstallPluginVersion(ctx context.Context, d *common.Deps, listingID, version string) (string, error) {
	return cloudInstallPluginVersionChecked(ctx, d, listingID, version, nil, false, nil)
}

// cloudInstallListingVersion is cloudInstallPluginVersion for a caller that
// has just read the listing from the catalogue (the setup base plugins, their
// retry queue, the shop-type suggestion): listingTier is that listing's own
// trust tier, so the install records the same label as a store install of the
// same listing even when the till has no cached catalogue snapshot yet
// (first setup). Same install path, same Ed25519 verification.
func cloudInstallListingVersion(ctx context.Context, d *common.Deps, listingID, version, listingTier string) (string, error) {
	return cloudInstallPluginVersionTiered(ctx, d, listingID, version, nil, false, nil, true, listingTier)
}

// cloudSyncInstallPluginVersion is the replica plugin sync's install
// (convergePluginSet): cloudInstallPluginVersion, landing the plugin switched
// off when the main till has it off (ut-docs#6930) — never active, not even
// for one reload, on a replica whose main has it off. adoptPaymentKeys is the
// main's list of tender ids it has owned by this plugin
// (PluginSyncRow.OwnedPaymentMethodIDs, ut-docs#6928).
//
// It is the only install that follows the main till: an update that adds
// permissions goes through without asking, switched on or off, because a
// manager approved it on the main till and an additional till cannot approve
// or update by hand (ut-docs#8631). Every other caller still asks.
func cloudSyncInstallPluginVersion(ctx context.Context, d *common.Deps, listingID, version string, inactive bool, adoptPaymentKeys []string) (string, error) {
	// ADR-0287: an urgent payment fix is switched in only while this till is
	// idle too; every other version follows as before (pre stays nil).
	return followUrgentInstall(ctx, d, listingID, version, func(ctx context.Context, pre plugins.PreInstallCheck) (string, error) {
		return cloudInstallPluginVersionFollowing(ctx, d, listingID, version, pre, inactive, adoptPaymentKeys, true, "", true)
	})
}

// cloudInstallPluginVersionChecked is cloudInstallPluginVersion with an
// optional extra gate on the verified bundle (plugins.PreInstallCheck,
// ADR-0172 §2.4/§3). It is the SAME install path: same download, same
// Ed25519 verification, same persist; the gate only adds a refusal before
// anything is persisted. inactive lands the plugin switched off in the persist
// transaction (ut-docs#6930).
func cloudInstallPluginVersionChecked(ctx context.Context, d *common.Deps, listingID, version string, pre plugins.PreInstallCheck, inactive bool, adoptPaymentKeys []string) (string, error) {
	return cloudInstallPluginVersionWith(ctx, d, listingID, version, pre, inactive, adoptPaymentKeys, true)
}

// cloudInstallPluginVersionWith is the body of cloudInstallPluginVersionChecked.
// reload=false skips only the success tail's d.ReloadPlugins: the caller (the
// setup tax auto-install, ut-docs#8087) loads the module itself, compiling it
// outside PluginMu before it reloads. Every failure and rollback path is the
// same either way.
func cloudInstallPluginVersionWith(ctx context.Context, d *common.Deps, listingID, version string, pre plugins.PreInstallCheck, inactive bool, adoptPaymentKeys []string, reload bool) (string, error) {
	return cloudInstallPluginVersionTiered(ctx, d, listingID, version, pre, inactive, adoptPaymentKeys, reload, "")
}

// cloudInstallPluginVersionTiered is cloudInstallPluginVersionWith with the
// catalogue trust tier of the listing the caller just fetched. The installer
// maps it to the stored label (marketplaceTrustTier: only official, verified,
// trusted or approved become "trusted"; anything else stays "untrusted"). An
// empty listingTier falls back to the cached catalogue snapshot
// (listingCatalogTier), which is empty on a till that has not cached one yet:
// the label then stays "untrusted", never upgraded.
func cloudInstallPluginVersionTiered(ctx context.Context, d *common.Deps, listingID, version string, pre plugins.PreInstallCheck, inactive bool, adoptPaymentKeys []string, reload bool, listingTier string) (string, error) {
	return cloudInstallPluginVersionFollowing(ctx, d, listingID, version, pre, inactive, adoptPaymentKeys, reload, listingTier, false)
}

// cloudInstallPluginVersionFollowing is the body of
// cloudInstallPluginVersionTiered. followsMainTill is true only for the
// additional-till plugin sync (cloudSyncInstallPluginVersion): the permissions
// an update adds count as approved on the main till (ut-docs#8631).
func cloudInstallPluginVersionFollowing(ctx context.Context, d *common.Deps, listingID, version string, pre plugins.PreInstallCheck, inactive bool, adoptPaymentKeys []string, reload bool, listingTier string, followsMainTill bool) (string, error) {
	statusStore := plugins.NewInstallStatusStore(d.Db)

	// One read of the listing's existing record feeds two protections below:
	// the ut-docs#495 prior-good snapshot for pinned upgrades, and the
	// failed-attempt handling (ut-docs#368 second review round) that must
	// know whether a successfully-installed plugin is already on record.
	prior, hadPrior, priorErr := statusStore.Get(ctx, listingID)
	priorInstalled := priorErr == nil && hadPrior &&
		prior.State == plugins.InstallStateActive && prior.PluginID != ""

	// saveFailed records a failed install attempt. When this listing already
	// has a successfully-installed plugin on record (a pinned upgrade or a
	// broken-plugin re-fetch, not a fresh install), the record stays ACTIVE,
	// carrying the prior install's identity and version: the failed attempt
	// uninstalled nothing — that plugin is still on this till — and a record
	// demoted to Failed (or one whose blank PluginID clobbered the stored
	// one) is invisible to convergePluginSet's prune loop, which only prunes
	// Active records with a non-blank PluginID. That made a plugin whose
	// re-fetch keeps failing permanently un-removable from a replica even
	// after the shop owner removed it on the primary (ut-docs#368 second
	// review round BLOCKER — the same failure mode markBroken's round-1 fix
	// closed, via a second route). The failure MessageKey still lands on the
	// record so the attempt's outcome stays visible, mirroring the
	// rolled-back version-mismatch branch below.
	saveFailed := func(messageKey string, retryable bool) {
		rec := plugins.InstallStatusRecord{
			ListingID: listingID, State: plugins.InstallStateFailed,
			MessageKey: messageKey, Retryable: retryable,
		}
		if priorInstalled {
			rec.State = plugins.InstallStateActive
			rec.PluginID = prior.PluginID
			rec.PluginName = prior.PluginName
			rec.CurrentVersion = prior.CurrentVersion
		}
		_ = statusStore.Save(ctx, rec)
	}

	// ADR-0194 (Apple 2.5.2): a cloud directive, a replica convergence or an
	// auto-install never fetches a code plugin on the App Store build. Before
	// any network use; the bundled set is the only code there. The refusal is
	// recorded (non-retryable) so a stale "can retry" record left by an
	// earlier build stops showing (ut-docs#7016).
	listingType, codeErr := refuseCodeInstall(d, listingID)
	if codeErr != nil {
		// Only an existing record is rewritten: a refusal on a listing that
		// never had one still leaves nothing behind.
		if hadPrior {
			failure := plugins.ClassifyInstallError(codeErr, false)
			saveFailed(failure.MessageKey, failure.Retryable)
		}
		return "", codeErr
	}

	// ut-docs#495: a pinned (upgrade) install can fail the version-mismatch
	// check below, by which point Install has already overwritten this
	// listing's plugins-table row. Capture "the version that was good before
	// this attempt" NOW, while it's still the one on record, and snapshot
	// its files — the only way a later Rollback (instead of a full
	// uninstall) has anything to restore. Only pinned installs can ever hit
	// the mismatch branch, so unpinned (version == "") installs skip this
	// entirely.
	var priorGood plugins.InstallStatusRecord
	var hasPriorGood bool
	if version != "" && priorInstalled && prior.CurrentVersion != "" {
		priorGood = prior
		hasPriorGood = true
		rollbackMgr := plugins.NewRollbackManager(d.Db, paths.Plugins())
		sourcePath := filepath.Join(paths.Plugins(), prior.PluginID, prior.CurrentVersion)
		if err := rollbackMgr.StoreVersion(prior.PluginID, prior.CurrentVersion, sourcePath); err != nil {
			switch {
			case errors.Is(err, plugins.ErrVersionSourceMissing) && rollbackMgr.HasVersion(prior.PluginID, prior.CurrentVersion):
				// The live per-version dir is gone (ut-docs#2799), but a
				// snapshot from an earlier StoreVersion is still sitting in
				// versions/ untouched — there's still a real rollback
				// target, just not a freshly refreshed one. Not warning
				// material: nothing here needs an owner's attention.
				logging.L().Infof("plugin sync: %s@%s has no live files on disk to refresh its rollback snapshot, but an existing snapshot from an earlier version is still available",
					prior.PluginID, prior.CurrentVersion)
			case errors.Is(err, plugins.ErrVersionSourceMissing):
				// No live dir AND no existing snapshot: there really is
				// nothing to roll back to. Expected and unremarkable enough
				// (e.g. a version that was never anything but a DB row) to
				// log in plain words at Info, not surface as a WARN on the
				// owner's problems list.
				hasPriorGood = false
				logging.L().Infof("plugin sync: %s@%s has no files on disk, so no rollback snapshot was taken; a failed upgrade will uninstall instead of rolling back",
					prior.PluginID, prior.CurrentVersion)
			default:
				logging.L().Warnf("plugin sync: failed to snapshot %s@%s before pinned install (rollback to it won't be possible if this mismatches): %v",
					prior.PluginID, prior.CurrentVersion, err)
				// Don't rely on Rollback's own os.Stat failure as the safety
				// net for a snapshot that was never actually taken — that
				// safety is accidental, living in the callee, not a decision
				// made here.
				hasPriorGood = false
			}
		}
	}

	_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
		ListingID: listingID,
		State:     plugins.InstallStateRequested,
	})
	_ = enroll.EnsureRegistered(ctx, d.Cfg, d.Settings)
	// The signing key is fetched lazily (ADR-0148 audit item 3).
	effCfg := enroll.EnsureSigningKey(ctx, d.Cfg, d.Settings)
	client := marketplace.NewClient(&effCfg.Marketplace)
	installer, err := plugins.NewMarketplaceInstaller(&effCfg, client, d.Db)
	if err != nil {
		saveFailed("plugins.install.error.configuration", false)
		return "", err
	}
	result, err := installer.Install(ctx, plugins.MarketplaceInstallRequest{
		ListingID:       listingID,
		CanonicalType:   listingType,
		TrustTier:       installTrustTier(d, listingID, listingTier),
		Version:         version,
		MerchantID:      effCfg.Marketplace.ClientID,
		StoreID:         effCfg.Marketplace.StoreID,
		DeviceID:        marketplace.DeviceIDFromConfig(&effCfg.Marketplace),
		DeviceArch:      fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		PreInstall:      pre,
		InstallInactive: inactive,
		// Replica plugin sync mirrors the main till's state; the active-owner
		// checks run at enable time instead (ADR-0011 amendment, #6930).
		SkipActiveOwnerChecks: inactive,
		AdoptPaymentKeys:      adoptPaymentKeys,
		// ut-docs#8631: an additional till follows what the main till already
		// installed and cannot ask, whether the plugin is switched on or off
		// there. On the main till an update that adds permissions stops here
		// and waits for a manager (Plugins > Update).
		PermissionsPreApproved: followsMainTill,
		OnStateChange: func(state plugins.InstallLifecycleState) {
			_ = statusStore.Save(ctx, plugins.InstallStatusRecord{ListingID: listingID, State: state})
		},
	})
	if err != nil {
		failure := plugins.ClassifyInstallError(err, storeHasOwner(ctx, d.Settings))
		saveFailed(failure.MessageKey, failure.Retryable)
		return "", err
	}
	// ut-docs#479: a pinned request (version != "") must come back AS that
	// version. installer.Install succeeding proves the bundle verified
	// (signature, checksum, compatibility) — it says nothing about whether
	// the marketplace actually honored the pin. Today's marketplace
	// hard-errors on an unknown version instead of substituting one, so this
	// is defense in depth, not a live bug — but a future/different backend
	// answering the pin with the wrong release must not be accepted as a
	// silent success (a replica converging to the wrong plugin version on a
	// money-affecting path, e.g. tax, would be invisible).
	//
	// By this point Install has ALREADY persisted the wrong version: files
	// in place, plugins/plugin_catalog rows written, permissions granted
	// (installBundleFile / PersistManifest). A status-table flag alone
	// (round 1 of this fix) doesn't undo any of that — Manager.Reload reads
	// the plugins table with no version filtering, so the very next reload
	// (fired by ANY other install/uninstall later in this same tick, or a
	// later admin action) would wire the wrong, mismatched version into the
	// live menu/WASM runtime regardless. So roll it back completely, the
	// same way a real uninstall does, before reporting the failure — never
	// leave an unrequested version "installed and active" behind the scenes.
	//
	// Fixed (ut-docs#495): `plugins` is one row per plugin ID, and Install
	// already overwrote it before this check runs — so if this listing had a
	// DIFFERENT, previously-good version installed (an in-place upgrade
	// attempt that mismatched, not a fresh install), a plain cloudRemovePlugin
	// here would remove the WHOLE plugin directory tree — every version's
	// files, not just the bad one (os.RemoveAll targets pluginBaseDir/
	// pluginID, the parent of every per-version subdirectory) — on top of
	// dropping its plugins/plugin_catalog rows and permissions. If the
	// snapshot above captured a prior good version for this exact plugin,
	// restore it via RollbackManager.Rollback instead: the old version stays
	// installed and active, and only this failed upgrade attempt is reported
	// as failed. Only a fresh install (nothing to restore) still gets the
	// full cloudRemovePlugin — unchanged from before this fix — and so does
	// an upgrade whose Rollback itself fails (never leave a half-migrated
	// plugin behind silently).
	if version != "" && result.Version != version {
		rolledBack := false
		switch {
		case hasPriorGood && priorGood.PluginID == result.PluginID && result.Version == priorGood.CurrentVersion:
			// The marketplace answered the pin with a version that mismatches
			// the PIN but happens to already BE the prior good version (e.g.
			// re-served instead of a genuinely new release) — Install has
			// already re-persisted it correctly. Nothing to restore:
			// RollbackManager.Rollback would just error "already at version"
			// (rollback.go) and fall through to a needless full uninstall of
			// an already-correct install.
			rolledBack = true
		case hasPriorGood && priorGood.PluginID == result.PluginID:
			// Discarding: the mismatched version is deleted just below, so it
			// must not take a rollback snapshot slot (ut-docs#3035 gap 3).
			if rbErr := plugins.NewRollbackManager(d.Db, paths.Plugins()).RollbackDiscardingCurrent(ctx, result.PluginID, priorGood.CurrentVersion, "system"); rbErr != nil {
				logging.L().Errorf("plugin sync: failed to roll back %s to prior version %s after mismatch, falling back to full uninstall: %v",
					result.Name, priorGood.CurrentVersion, rbErr)
			} else {
				rolledBack = true
				if err := d.ReloadPlugins(ctx); err != nil {
					logging.L().Warnf("plugin sync: failed to reload plugin manager after rolling back %s: %v", result.Name, err)
				}
				// The mismatched version's own directory is now orphaned —
				// Rollback only touches DB rows, and nothing else ever cleans
				// up a per-version install dir that no row points at anymore.
				// Left alone, this and every future retry against the same
				// still-mismatching pin would leak disk space forever.
				// Under the per-plugin lock (ut-docs#3082).
				if rmErr := plugins.RemoveVersionDir(paths.Plugins(), result.PluginID, result.Version); rmErr != nil {
					logging.L().Warnf("plugin sync: failed to remove orphaned mismatched-version files for %s@%s: %v", result.PluginID, result.Version, rmErr)
				}
			}
		}
		if !rolledBack {
			if _, rmErr := cloudRemovePlugin(ctx, d, result.PluginID); rmErr != nil {
				logging.L().Errorf("plugin sync: failed to roll back mismatched install of %s (%s): %v", result.Name, result.PluginID, rmErr)
			}
		}
		rec := plugins.InstallStatusRecord{
			ListingID: listingID, PluginID: result.PluginID, PluginName: result.Name,
			MessageKey: "plugins.install.error.version_mismatch", Retryable: true,
		}
		if rolledBack {
			// The plugin is genuinely still installed and ACTIVE at the prior
			// good version — this record must say so, not Failed, or two
			// things break: (1) the NEXT tick's "is there a prior good
			// version to protect" check above reads this same record and
			// requires State==Active, so a persistently-mismatching pin
			// would lose the protection on the very next retry and fully
			// uninstall anyway; (2) convergePluginSet's prune loop only ever
			// prunes an Active record, so a Failed record here would make
			// this plugin permanently unprunable even after the primary
			// legitimately removes the listing later.
			rec.State = plugins.InstallStateActive
			rec.CurrentVersion = priorGood.CurrentVersion
		} else {
			rec.State = plugins.InstallStateFailed
		}
		_ = statusStore.Save(ctx, rec)
		return "", fmt.Errorf("installed version %s does not match requested version %s", result.Version, version)
	}
	// InstallStateActive tracks the install lifecycle (installed and
	// converged), not the plugin's is_active flag: an inactive replica install
	// is still recorded Active here (ut-docs#6930).
	_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
		ListingID: listingID, PluginID: result.PluginID, PluginName: result.Name,
		CurrentVersion: result.Version, State: plugins.InstallStateActive,
	})
	// An inactive install (the main has it off, ut-docs#6930) charges nothing.
	if !inactive && !result.AlreadyInstalled {
		takeSavedRatesOnFirstInstall(ctx, d, result.PluginID)
	}
	// ReloadPlugins nil-checks d.Pm (this path used to dereference it bare
	// while cloudRemovePlugin checked — now both are safe) and serializes
	// the reload + menu rebuild against every other lifecycle call site.
	if reload {
		if err := d.ReloadPlugins(ctx); err != nil {
			log.Printf("Warning: failed to reload plugin manager: %v", err)
		}
	}
	return "installed " + result.Name + " " + result.Version, nil
}

// cloudRemovePlugin mirrors handleUninstallPlugin for a directive: DB rows,
// installed files, install-status records, then the shared
// reload-and-rebuild-menu tail. Also the uninstall step of the LAN plugin
// sync (syncPullPlugins, ut-docs#460).
func cloudRemovePlugin(ctx context.Context, d *common.Deps, pluginID string) (string, error) {
	// The id is RemoveAll'd under paths.Plugins() below — "." or "" would
	// be the whole plugins dir (ut-docs#2891 M2), so the shared validator,
	// not a "/, \ or .." check.
	if err := plugins.ValidatePluginID(pluginID); err != nil {
		return "", fmt.Errorf("invalid plugin id: %w", err)
	}
	// ADR-0194: a plugin that ships inside the app is switched off, never
	// uninstalled, by a cloud directive or a satellite's prune loop as by the
	// uninstall API: an uninstall would delete the shop's keys and settings,
	// and the next boot would only reinstall it, disabled (a UK shop would
	// then have no VAT plugin switched on).
	if isBundledInstalled(ctx, d, pluginID) {
		if err := data.NewPluginRepo(d.Db).SetPluginActive(ctx, nil, pluginID, false); err != nil {
			return "", fmt.Errorf("switch off built-in plugin %s: %w", pluginID, err)
		}
		if err := plugins.NewInstallStatusStore(d.Db).ClearForPlugin(ctx, pluginID); err != nil {
			log.Printf("warning: failed to clear install status for %s: %v", pluginID, err)
		}
		if err := d.ReloadPlugins(ctx); err != nil {
			log.Printf("warning: failed to reload plugin manager after switching off %s: %v", pluginID, err)
		}
		return "switched off built-in " + pluginID, nil
	}
	// DB rows and files under the per-plugin lock (ut-docs#3082).
	if err := plugins.UninstallPluginTree(ctx, d.Db, paths.Plugins(), pluginID); err != nil {
		return "", err
	}
	if err := plugins.NewInstallStatusStore(d.Db).ClearForPlugin(ctx, pluginID); err != nil {
		log.Printf("warning: failed to clear install status for %s: %v", pluginID, err)
	}
	if err := d.ReloadPlugins(ctx); err != nil {
		log.Printf("warning: failed to reload plugin manager after uninstall %s: %v", pluginID, err)
	}
	return "uninstalled " + pluginID, nil
}

// problemReportMaxAge is how long an unkeyed warn/error line with no repeat
// stays in the heartbeat's problems digest (ut-docs#2798): long enough that
// the owner sees yesterday evening's trouble the next morning, short enough
// that a till which got over it stops showing "Attention needed". Keyed
// problems (logging.WarnProblemf) stay until resolved, whatever their age.
const problemReportMaxAge = 24 * time.Hour

// collectProblems builds the heartbeat's problems digest: recent warn/error
// log lines from this process plus any failed plugin installs. Newest first,
// capped — it is a digest for the cloud's Problems feed, not a log shipper.
func collectProblems(ctx context.Context, d *common.Deps) []map[string]any {
	const maxProblems = 20
	out := []map[string]any{}
	// Open problems only (ut-docs#2798): a resolved one (its condition
	// recovered — logging.ResolveProblems) or one that hasn't repeated for
	// problemReportMaxAge is history, not something the owner must act on.
	for _, p := range logging.MayLeaveDevice(logging.OpenProblems(clock.Now().UTC(), problemReportMaxAge)) {
		if len(out) >= maxProblems {
			break
		}
		msg := p.Msg
		if len(msg) > 200 {
			// Walk back to a rune boundary so we never split a multi-byte
			// character mid-sequence. Assumes msg is already valid UTF-8 (as
			// logged strings are); it doesn't sanitize already-malformed input.
			cut := 200
			for cut > 0 && !utf8.RuneStart(msg[cut]) {
				cut--
			}
			msg = msg[:cut] + "…"
		}
		out = append(out, map[string]any{
			// Nanosecond precision, not RFC3339's whole-second: the cloud
			// dedupes persisted problem history on (device, at, msg), and a
			// fast repeat of the same message within one second would
			// otherwise collide and get dropped as a false duplicate.
			"at": p.At.Format(time.RFC3339Nano), "level": p.Level, "msg": msg,
		})
	}
	if records, err := plugins.NewInstallStatusStore(d.Db).List(ctx); err == nil {
		for _, rec := range records {
			if rec.State != plugins.InstallStateFailed || len(out) >= maxProblems {
				continue
			}
			name := rec.PluginName
			if name == "" {
				name = rec.ListingID
			}
			out = append(out, map[string]any{
				"at": rec.UpdatedAt, "level": "ERROR",
				"msg": "plugin install failed: " + name + " (" + rec.MessageKey + ")",
			})
		}
	}
	return out
}

// requirePrimaryDirective refuses a directive that would write to a table
// synced shop-wide via the primary-wins admin pull, matching the local
// admin path's requirePrimary gate (ut-docs#2353): items/item_variants/
// item_barcodes/variant_barcodes (catalog) and shortcut_buttons (quick-sale
// button layout, ut-docs#2321) are all admin-synced tables (primary-wins
// pull, sync_admin_repo.go's adminTables), so a write accepted here would
// silently vanish on the next admin pull. Directive hooks have no
// http.ResponseWriter to answer with an HTTP status, so this returns a
// plain error surfaced in the directive's result column instead — same
// shape as this file's other refusals (e.g. cloudCreateItem's barcode
// conflict).
func requirePrimaryDirective(ctx context.Context, d *common.Deps) error {
	if primary := d.SyncPrimaryURL(ctx); primary != "" {
		return fmt.Errorf("this data is primary-wins synced; make this change on the shop's primary till (%s)", primary)
	}
	return nil
}

// auditCloudDirective records a cloud-originated catalog mutation under the
// "system" actor (same FK-safety reasoning as cloudAdjustStock's own
// ActorID: "system", ut-docs#1676) so the audit trail can distinguish "an
// operator changed this at the till" from "the merchant changed this from
// the cloud portal" (ut-docs#2353). The insert's own error is logged, not
// discarded: for a mutation with no other audit trail on either the local
// or cloud path (e.g. item creation), a silently-dropped row would
// misattribute a cloud-originated change as an operator's own action —
// the opposite of this helper's purpose.
func auditCloudDirective(ctx context.Context, d *common.Deps, entityType, entityID, action string, payload any) {
	now := time.Now().UTC().Format(time.RFC3339)
	if err := data.NewPOSRepo(d.Db).InsertAudit(ctx, nil, "system", entityType, entityID, action, payload, now, ""); err != nil {
		log.Printf("[cloudsync] audit %s %s %s: %v", action, entityType, entityID, err)
	}
}

// cloudSetPrice is the set_price hook: same single-column update a local
// price change makes, primary-gated and audited like every other
// catalog-mutating directive (ut-docs#2353).
func cloudSetPrice(ctx context.Context, d *common.Deps, itemID string, priceMinor int64) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	if err := data.NewCatalogRepo(d.Db).SetItemPrice(ctx, itemID, priceMinor); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "item", itemID, "cloud_price_set", map[string]any{"price_minor": priceMinor})
	return "price set to " + httpx.FormatMoneyCode(priceMinor, ""), nil
}

// cloudRenameItem is the rename_item hook, primary-gated and audited like
// every other catalog-mutating directive (ut-docs#2353).
func cloudRenameItem(ctx context.Context, d *common.Deps, itemID, name string) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	name = strings.TrimSpace(name) // the stored value, for the audit row and the message
	if err := data.NewCatalogRepo(d.Db).SetItemName(ctx, itemID, name); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "item", itemID, "cloud_item_renamed", map[string]any{"name": name})
	return "renamed to " + name, nil
}

// cloudAddBarcode is the add_barcode hook: attaches a (primary) barcode to
// an item or variant. AddBarcode owns all the safety (availability,
// existence, active-only); this wrapper adds the primary gate and audit row
// every other catalog-mutating directive now has (ut-docs#2353).
func cloudAddBarcode(ctx context.Context, d *common.Deps, id, barcode string) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	repo := data.NewCatalogRepo(d.Db)
	in := catalogtypes.BarcodeInput{Barcode: barcode, IsPrimary: true}
	entityType := "item"
	if exists, err := repo.ItemExists(ctx, id); err == nil && exists {
		in.ItemID = id
	} else {
		in.VariantID = id
		entityType = "item_variant"
	}
	if err := repo.AddBarcode(ctx, in); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, entityType, id, "cloud_barcode_added", map[string]any{"barcode": barcode})
	return "barcode " + barcode + " attached", nil
}

// cloudDeactivateItem is the deactivate_item hook: same soft-deactivate a
// manager does locally (variants of the item retire with it; a variant id
// retires just the variant), primary-gated and audited like every other
// catalog-mutating directive (ut-docs#2353).
func cloudDeactivateItem(ctx context.Context, d *common.Deps, id string) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	repo := data.NewCatalogRepo(d.Db)
	if exists, err := repo.ItemExists(ctx, id); err == nil && exists {
		if err := repo.DeactivateItem(ctx, id); err != nil {
			return "", err
		}
		auditCloudDirective(ctx, d, "item", id, "cloud_item_deactivated", nil)
		return "item deactivated", nil
	}
	if _, ok, _ := repo.GetVariantLabel(ctx, id); !ok {
		return "", fmt.Errorf("item not found")
	}
	if err := repo.DeactivateVariant(ctx, id); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "item_variant", id, "cloud_variant_deactivated", nil)
	return "variant deactivated", nil
}

// resolveStockSlot is the validation both stock directives share (delta and
// count mode): the item exists and tracks stock; a named variant belongs to
// the item and, with none named, the item has no active variant (ADR-0043);
// a named location exists and is active; with no location the one the item
// (or variant) already tracks stock at, else the shop's first. The refusal
// strings are the ones listed on cloudAdjustStock.
func resolveStockSlot(ctx context.Context, d *common.Deps, itemID, variantID, locationID string) (catalogtypes.ItemInput, string, error) {
	item, ok, err := data.NewCatalogRepo(d.Db).GetItem(ctx, itemID)
	if err != nil {
		return item, "", err
	}
	if !ok {
		return item, "", errors.New("item not found")
	}
	if item.StockUntracked {
		return item, "", errors.New("item does not track stock")
	}
	if variantID != "" {
		parent, ok, err := data.NewCatalogRepo(d.Db).ItemIDForVariant(ctx, variantID)
		if err != nil {
			return item, "", err
		}
		if !ok || parent != itemID {
			return item, "", errors.New("variant not found")
		}
	} else {
		// ADR-0043: an item with an active variant is stocked per variant,
		// so an item-level adjustment has no row to land on — refuse it
		// whichever producer sent the directive.
		hasVariants, err := data.NewCatalogRepo(d.Db).HasActiveVariants(ctx, itemID)
		if err != nil {
			return item, "", err
		}
		if hasVariants {
			return item, "", errors.New("item has variants; choose a variant")
		}
	}
	if locationID != "" {
		locs, err := data.NewPOSRepo(d.Db).ListStockLocationsForAdmin(ctx)
		if err != nil {
			return item, "", err
		}
		found := false
		for _, l := range locs {
			if l.ID == locationID {
				if !l.IsActive {
					return item, "", errors.New("stock location is inactive")
				}
				found = true
				break
			}
		}
		if !found {
			return item, "", errors.New("stock location not found")
		}
	}
	if locationID == "" {
		if levels, err := data.NewPOSRepo(d.Db).ListStockLevels(ctx); err == nil {
			for _, l := range levels {
				// A variant row carries its parent's ItemID, so a variant
				// adjustment matches on the variant itself.
				if (variantID == "" && l.ItemID == itemID) || (variantID != "" && l.VariantID == variantID) {
					locationID = l.LocationID
					break
				}
			}
		}
	}
	if locationID == "" {
		if locs, err := data.NewCatalogRepo(d.Db).ReadLookup(ctx, "stock_locations"); err == nil && len(locs) > 0 {
			locationID = locs[0].ID
		}
	}
	if locationID == "" {
		return item, "", fmt.Errorf("no stock location configured")
	}
	return item, locationID, nil
}

// cloudAdjustStock mirrors the inventory page's manual adjustment for a
// directive: same stock-movement record, same connector event, same
// linked-till stock nudge. my.'s inventory node (ut-docs#3643) names the
// location and, for a variant-stocked item, the variant; both are optional
// so an older cloud keeps working — with no location the movement lands
// where the item (or variant) already tracks stock, else the shop's first
// stock location, exactly as before.
//
// Checked before anything is written: the item exists and tracks stock; a
// named variant belongs to the item, and with no variant named the item has
// no active variant (ADR-0043); a named location exists and is active.
// Refusals are English, like every other directive result: "item not
// found", "item does not track stock", "variant not found", "item has
// variants; choose a variant", "stock location not found", "stock location
// is inactive", "no stock location configured".
func cloudAdjustStock(ctx context.Context, d *common.Deps, itemID, variantID, locationID string, delta float64, reason string) (string, error) {
	if _, err := cloudRecordStock(ctx, d, "adjust", itemID, variantID, locationID, delta, 0, reason); err != nil {
		return "", err
	}
	return fmt.Sprintf("stock adjusted by %+g", delta), nil
}

// cloudReceiveStock is adjust_stock's type=receive (ut-docs#4795): the same
// movement record as the till's own goods-in form (POST /api/inventory/
// receipt: type "receive", the unit cost, the audit row, the connector
// event, the link nudge), through cloudRecordStock like cloudAdjustStock,
// with the same slot checks and refusals. quantity is above zero; costMinor
// is the unit cost in minor units, 0 meaning none.
func cloudReceiveStock(ctx context.Context, d *common.Deps, itemID, variantID, locationID string, quantity float64, costMinor int64, reason string) (string, error) {
	if quantity <= 0 || costMinor < 0 {
		return "", errors.New("a stock receipt needs a quantity above zero and a cost of zero or more")
	}
	if _, err := cloudRecordStock(ctx, d, "receive", itemID, variantID, locationID, quantity, costMinor, reason); err != nil {
		return "", err
	}
	return fmt.Sprintf("stock received: %+g", quantity), nil
}

// cloudRecordStock books one directive-driven movement of typ ("adjust" or
// "receive") after resolveStockSlot's checks, and returns the location it
// landed in.
func cloudRecordStock(ctx context.Context, d *common.Deps, typ, itemID, variantID, locationID string, delta float64, costMinor int64, reason string) (string, error) {
	_, locationID, err := resolveStockSlot(ctx, d, itemID, variantID, locationID)
	if err != nil {
		return "", err
	}
	if reason == "" {
		reason = "cloud adjustment"
	}
	// A variant's stock is its own inventory row (ADR-0043): the movement
	// is variant-scoped, item_id NULL, as RecordStockMovement requires.
	movementItemID := itemID
	if variantID != "" {
		movementItemID = ""
	}
	if _, err := pos.RecordStockMovement(ctx, d.Db, pos.StockMovementInput{
		ItemID: movementItemID, VariantID: variantID, LocationID: locationID, Type: typ,
		// audit_log.actor_id has a real FK to users(id) -- "cloud" was
		// never a seeded user, so every real call here violated it (the
		// old hand-rolled test schema had no such FK, which is why this
		// went uncaught -- ut-docs#1676). "system" is the established id
		// for this exact situation (see sync_orders.go's auditActorID).
		// The "cloud: " prefix keeps the adjustment's real origin visible
		// in the audit payload's reason field now that the actor itself
		// can no longer say so.
		Quantity: delta, CostPrice: costMinor, Reason: "cloud: " + reason, ActorID: "system",
	}); err != nil {
		return "", err
	}
	publishStockAdjusted(ctx, d, plugins.StockAdjustedEvent{
		ItemID: itemID, VariantID: variantID, DeltaQty: delta,
		Reason: stockMovementReason(typ), Location: locationID,
	})
	// The levels linked tills pull moved (ADR-0114 §2), as for the local
	// adjust; nil-safe, a no-op with no link.
	d.NudgeLink(fleetlink.ScopeStock)
	return locationID, nil
}

// countSkewReportThreshold is the clock difference between the cloud and
// the till above which a count's result says so (ADR-0168 §4).
const countSkewReportThreshold = 5 * time.Minute

// cloudCountStock is adjust_stock's count mode (ADR-0168 §4, ut-docs#4749):
// the cloud's stock-file import says "this many were on the shelf at
// counted_at". The till sets the item to that quantity but keeps every
// movement recorded since (sales, refunds, receipts, waste, transfers), so
// nothing sold after the count is overwritten; the same count applied twice
// moves nothing. counted_at is the cloud's clock: when the cloud's own
// "now" came with the directive the offset to the till's clock is applied,
// and an offset above five minutes is named in the result. Same slot
// validation as the delta mode; a whole-number-only item refuses a
// fractional target, a weighed item takes up to three decimals.
func cloudCountStock(ctx context.Context, d *common.Deps, req cloudsync.CountStockRequest) (string, error) {
	item, locationID, err := resolveStockSlot(ctx, d, req.ItemID, req.VariantID, req.LocationID)
	if err != nil {
		return "", err
	}
	if req.Target < 0 || math.IsNaN(req.Target) || math.IsInf(req.Target, 0) {
		return "", errors.New("target must be zero or more")
	}
	if math.Abs(req.Target*1000-math.Round(req.Target*1000)) > 1e-6 {
		return "", errors.New("target has more than 3 decimals")
	}
	if !item.IsWeighed && req.Target != math.Trunc(req.Target) {
		return "", errors.New("target must be a whole number for this item")
	}
	if req.CountedAt.IsZero() {
		return "", errors.New("counted_at required")
	}
	now := time.Now()
	countedAt := req.CountedAt
	var skew time.Duration
	if !req.CloudNow.IsZero() {
		// The offset is the one measured when the response arrived, not
		// now: the directive may have waited behind others in the same
		// tick (and a retry must compute the same boundary).
		received := req.ReceivedAt
		if received.IsZero() {
			received = now
		}
		skew = received.Sub(req.CloudNow)
		countedAt = countedAt.Add(skew)
	}
	if countedAt.After(now.Add(countSkewReportThreshold)) {
		return "", errors.New("counted_at is in the future")
	}
	reason := "import"
	if req.Reason != "" {
		reason = req.Reason
	}
	in := data.StockCountInput{
		ItemID: req.ItemID, VariantID: req.VariantID, LocationID: locationID,
		Target: req.Target, CountedAt: countedAt, ActorID: "system", Reason: reason,
	}
	if req.VariantID != "" {
		in.ItemID = ""
	}
	res, err := data.NewPOSRepo(d.Db).ApplyStockCount(ctx, in)
	if err != nil {
		return "", err
	}
	msg := "stock already at the counted quantity"
	if res.Delta != 0 {
		publishStockAdjusted(ctx, d, plugins.StockAdjustedEvent{
			ItemID: req.ItemID, VariantID: req.VariantID, DeltaQty: res.Delta,
			Reason: stockMovementReason(data.StockCountMovementType), Location: locationID,
		})
		d.NudgeLink(fleetlink.ScopeStock)
		msg = fmt.Sprintf("stock counted: adjusted by %+g", res.Delta)
	}
	if skew > countSkewReportThreshold || skew < -countSkewReportThreshold {
		msg += fmt.Sprintf("; clock skew %s between cloud and till", skew.Round(time.Second))
	}
	return msg, nil
}

// cloudUpsertCategory is the upsert_category hook (ut-docs#2323, ADR-0095
// Decision 1): an empty id creates a category, a present one updates its
// name and colour — the same CreateCategoryWithColor / UpdateCategory calls
// categories_page.go's two POST handlers make, behind the same validation
// its parseCategoryForm applies (name required; colour must be one of
// catalogtypes.ItemColors()' fixed swatches or blank — a real allowlist, the
// value lands in a CSS custom property on the sale screen, see ItemColors'
// own doc comment). A refused colour writes nothing.
//
// Directives are at-least-once, so a retried CREATE must not duplicate: an
// existing category with the same name (case-insensitive, like the import
// path's EnsureCategory) counts as success and is left untouched — the
// retry is a no-op, not a silent recolour of a row the merchant may have
// edited locally since. A retried UPDATE is naturally idempotent.
//
// Modifier-group and kitchen-station links are deliberately NOT written
// here (the local dialog's saveCategoryLinks half): the portal can't offer
// a safe picker for them until the read-side snapshot carries the shop's
// groups/stations (ADR-0095 Decision 2, not yet shipped), so an id it sent
// today could only be a guess. Sort order, active flag and parent are
// untouched, exactly as UpdateCategory promises.
//
// categories is an admin-synced table, same as items — gated and audited
// the same way every other catalog-mutating directive now is
// (requirePrimaryDirective/auditCloudDirective, ut-docs#2353), matching
// the local admin category dialog's own requirePrimary gate + audit()
// call (categories_page.go). The gate runs after the idempotency
// short-circuit on create, same reasoning as cloudCreateItem: a replica
// replay against a category that already exists (the normal case, pulled
// down from the primary) should report success, not a spurious refusal.
func cloudUpsertCategory(ctx context.Context, d *common.Deps, id, name, color string) (string, error) {
	name = strings.TrimSpace(name)
	color = strings.TrimSpace(color)
	if !catalogtypes.ValidItemColor(color) {
		return "", fmt.Errorf("colour %q is not one of the category palette colours", color)
	}
	repo := data.NewCatalogRepo(d.Db)
	if id == "" {
		if name == "" {
			// UpdateCategory/CreateCategoryWithColor refuse this too; checked
			// here so the dedupe scan below never runs for a blank name.
			return "", data.ErrCategoryNameRequired
		}
		existing, err := repo.ListCategoriesForAdmin(ctx)
		if err != nil {
			return "", err
		}
		for _, c := range existing {
			if c.IsActive && strings.EqualFold(c.Name, name) {
				return "category " + c.Name + " already exists", nil
			}
		}
		if err := requirePrimaryDirective(ctx, d); err != nil {
			return "", err
		}
		newID, err := repo.CreateCategoryWithColor(ctx, name, color)
		if err != nil {
			return "", err
		}
		auditCloudDirective(ctx, d, "category", newID, "cloud_category_created", map[string]any{"name": name, "color": color})
		return "created category " + name, nil
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	if err := repo.UpdateCategory(ctx, id, name, color); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "category", id, "cloud_category_updated", map[string]any{"name": name, "color": color})
	return "updated category " + name, nil
}

// --- stock locations from my. (ut-docs#3383) ---
//
// cloudCreateStockLocation, cloudRenameStockLocation and
// cloudSetStockLocationActive are the create_stock_location /
// rename_stock_location / set_stock_location_active hooks: the my. stock
// locations node's writes, through the same POSRepo calls
// locations_page.go's three POST handlers make, behind the same checks
// (name required; deactivate refused while the location holds stock or has
// an active register, or when it is the last active one). Audited like that
// page's own audit() closure — entity "stock_location", the same action
// names — under the "system" actor (auditCloudDirective), so a cloud change
// is told apart from an operator's.
//
// Directives are at-least-once, so each hook is idempotent: a create whose
// name an active location already has (case-insensitive) is a no-op
// success, as is a rename to the current name or a location already in the
// asked-for state — no write, no audit row. stock_locations is
// primary-wins synced (sync_admin_repo.go's adminTables), so every real
// write is gated by requirePrimaryDirective like the catalog hooks; Tick
// also only applies these types on the main till.
//
// stock_locations.name is UNIQUE (001_init.sql) and a retired location
// keeps its name, so a create or rename to a name ANY other location has —
// retired ones included, compared case-insensitively so no near-duplicate
// row lands either — is refused the way the /locations page refuses the
// same duplicate (locations.error.create / rename); the merchant
// reactivates the retired one instead. A RETIRED clash gets its own key
// naming the retired location (locations.error.create_retired /
// rename_retired, ut-docs#3652) so the merchant knows to reactivate it; an
// ACTIVE clash keeps the generic key. The cloud checks the same rule
// against the last snapshot; this is the authoritative re-check.
//
// Refusals reuse the /locations page's own keys (locations.error.*),
// rendered in English like every other directive result message, so my.
// shows the till's own wording rather than a generic error.

// stockLocationRefusal is a refusal in the locations page's own words.
func stockLocationRefusal(key string) error {
	return errors.New(httpx.T("en", key))
}

// stockLocationRefusalf is a refusal in the locations page's own words, with
// a format argument (the retired location's name) — ut-docs#3652.
func stockLocationRefusalf(key string, args ...any) error {
	return errors.New(fmt.Sprintf(httpx.T("en", key), args...))
}

// findStockLocation returns the admin row for id, or an error naming it.
func findStockLocation(locs []data.StockLocationAdmin, id string) (data.StockLocationAdmin, error) {
	for _, l := range locs {
		if l.ID == id {
			return l, nil
		}
	}
	return data.StockLocationAdmin{}, fmt.Errorf("stock location %s not found", id)
}

// stockLocationNamed returns the location — any state — whose name is name
// (case-insensitive), other than selfID ("" for a create), and whether
// there is one.
func stockLocationNamed(locs []data.StockLocationAdmin, selfID, name string) (data.StockLocationAdmin, bool) {
	for _, l := range locs {
		if l.ID != selfID && strings.EqualFold(strings.TrimSpace(l.Name), name) {
			return l, true
		}
	}
	return data.StockLocationAdmin{}, false
}

func cloudCreateStockLocation(ctx context.Context, d *common.Deps, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", stockLocationRefusal("locations.error.required")
	}
	repo := data.NewPOSRepo(d.Db)
	locs, err := repo.ListStockLocationsForAdmin(ctx)
	if err != nil {
		return "", err
	}
	if l, ok := stockLocationNamed(locs, "", name); ok {
		if l.IsActive {
			return "stock location " + l.Name + " already exists", nil
		}
		return "", stockLocationRefusalf("locations.error.create_retired", l.Name)
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	id, err := repo.CreateStockLocation(ctx, name)
	if err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "stock_location", id, "stock_location_create", nil)
	return "created stock location " + name, nil
}

func cloudRenameStockLocation(ctx context.Context, d *common.Deps, id, name string) (string, error) {
	id, name = strings.TrimSpace(id), strings.TrimSpace(name)
	if name == "" {
		return "", stockLocationRefusal("locations.error.required")
	}
	repo := data.NewPOSRepo(d.Db)
	locs, err := repo.ListStockLocationsForAdmin(ctx)
	if err != nil {
		return "", err
	}
	loc, err := findStockLocation(locs, id)
	if err != nil {
		return "", err
	}
	if loc.Name == name {
		return "stock location " + name + " unchanged", nil
	}
	if l, taken := stockLocationNamed(locs, id, name); taken {
		if l.IsActive {
			return "", stockLocationRefusal("locations.error.rename")
		}
		return "", stockLocationRefusalf("locations.error.rename_retired", l.Name)
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	if err := repo.RenameStockLocation(ctx, id, name); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "stock_location", id, "stock_location_rename", nil)
	return "renamed stock location to " + name, nil
}

func cloudSetStockLocationActive(ctx context.Context, d *common.Deps, id string, active bool) (string, error) {
	id = strings.TrimSpace(id)
	repo := data.NewPOSRepo(d.Db)
	locs, err := repo.ListStockLocationsForAdmin(ctx)
	if err != nil {
		return "", err
	}
	loc, err := findStockLocation(locs, id)
	if err != nil {
		return "", err
	}
	if loc.IsActive == active {
		if active {
			return "stock location " + loc.Name + " already active", nil
		}
		return "stock location " + loc.Name + " already inactive", nil
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	if !active {
		inUse, err := repo.StockLocationInUse(ctx, id)
		if err != nil {
			return "", err
		}
		if inUse {
			return "", stockLocationRefusal("locations.error.in_use")
		}
		n, err := repo.CountActiveStockLocations(ctx)
		if err != nil {
			return "", err
		}
		if n <= 1 {
			return "", stockLocationRefusal("locations.error.last_location")
		}
	}
	if err := repo.SetStockLocationActive(ctx, id, active); err != nil {
		return "", err
	}
	if active {
		auditCloudDirective(ctx, d, "stock_location", id, "stock_location_activate", nil)
		return "activated stock location " + loc.Name, nil
	}
	auditCloudDirective(ctx, d, "stock_location", id, "stock_location_deactivate", nil)
	return "deactivated stock location " + loc.Name, nil
}

// cloudSetRegisterLocation is the set_register_location hook (ut-docs#3642):
// my.'s registers node assigns the stock location a register takes stock
// from, through the same POSRepo.SetRegisterLocation registers_page.go's
// edit handler makes, audited the same way (entity "register", action
// "register_update") under the "system" actor. locationID "" unassigns.
//
// The /registers picker offers every active location plus the register's
// current one (ut-docs#895), so: a register already at the asked-for
// location (unassigned counts as "") is a no-op success with no write or
// audit row — checked first, so re-asking a since-retired current location
// succeeds — and otherwise a non-empty location must exist and be active.
// registers are primary-wins synced, so the write is gated by
// requirePrimaryDirective; Tick also only applies this type on the main
// till. Messages are English like every other directive result; no locale
// keys.
func cloudSetRegisterLocation(ctx context.Context, d *common.Deps, registerID, locationID string) (string, error) {
	registerID, locationID = strings.TrimSpace(registerID), strings.TrimSpace(locationID)
	repo := data.NewPOSRepo(d.Db)
	regs, err := repo.ListRegistersForAdmin(ctx)
	if err != nil {
		return "", err
	}
	var reg *data.RegisterAdmin
	for i := range regs {
		if regs[i].ID == registerID {
			reg = &regs[i]
			break
		}
	}
	if reg == nil {
		return "", fmt.Errorf("register %s not found", registerID)
	}
	current := ""
	if reg.LocationID != nil {
		current = *reg.LocationID
	}
	locName := ""
	if locationID != "" {
		locs, err := repo.ListStockLocationsForAdmin(ctx)
		if err != nil {
			return "", err
		}
		loc, err := findStockLocation(locs, locationID)
		if err != nil {
			return "", err
		}
		locName = loc.Name
		if current != locationID && !loc.IsActive {
			return "", fmt.Errorf("stock location %s is inactive", loc.Name)
		}
	}
	if current == locationID {
		if locationID == "" {
			return "register " + reg.Name + " already unassigned", nil
		}
		return "register " + reg.Name + " already takes stock from " + locName, nil
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	var ptr *string
	if locationID != "" {
		ptr = &locationID
	}
	if err := repo.SetRegisterLocation(ctx, registerID, ptr); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "register", registerID, "register_update", nil)
	if locationID == "" {
		return "register " + reg.Name + " unassigned", nil
	}
	return "register " + reg.Name + " now takes stock from " + locName, nil
}

// cloudUpdateCategory is the update_category hook (ut-docs#2354): a partial
// edit of an existing category — nil keeps a field, non-nil sets it — via
// CatalogRepo.UpdateCategoryPartial, which writes the row and both link sets
// in one transaction and refuses the whole edit on an unknown category,
// group or station. Same palette allowlist as cloudUpsertCategory (checked
// before anything is written), same primary-only gate and audit trail
// (requirePrimaryDirective/auditCloudDirective, ut-docs#2353). Retries are
// idempotent: the same patch applied twice leaves the same state.
func cloudUpdateCategory(ctx context.Context, d *common.Deps, id string, name, color *string, groupIDs, stationIDs *[]string) (string, error) {
	if color != nil && !catalogtypes.ValidItemColor(strings.TrimSpace(*color)) {
		return "", fmt.Errorf("colour %q is not one of the category palette colours", *color)
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	res, err := data.NewCatalogRepo(d.Db).UpdateCategoryPartial(ctx, id, data.CategoryPatch{
		Name: name, Color: color, GroupIDs: groupIDs, StationIDs: stationIDs,
	})
	if err != nil {
		return "", err
	}
	// The audit records the effective outcome (deduped ids, plus inactive
	// group links the repo kept), not the raw submitted lists.
	detail := map[string]any{"name": res.Name}
	if color != nil {
		detail["color"] = strings.TrimSpace(*color)
	}
	if res.GroupIDs != nil {
		detail["modifier_group_ids"] = res.GroupIDs
	}
	if res.StationIDs != nil {
		detail["station_ids"] = res.StationIDs
	}
	auditCloudDirective(ctx, d, "category", id, "cloud_category_updated", detail)
	return "updated category " + res.Name, nil
}

// cloudUpdateItemDetails is the update_item_details hook (ut-docs#2324,
// ADR-0095 Decision 1): a PARTIAL update of sku/description/unit/colour/
// is_weighed/stock_untracked — read-modify-write via
// CatalogRepo.UpdateItemPartial (a single BEGIN IMMEDIATE transaction,
// ut-docs#2324 review finding S1) rather than two separate GetItem/
// UpdateItem calls, so a genuinely concurrent local edit to any OTHER
// column (price, name, active state, category/brand/tax) can't be silently
// reverted by a stale read here — same race UpdateItemReturningWasActive's
// own doc comment describes for the local admin editor's own update path.
// sku/description/unit/color are nil when absent from the directive's
// payload; is_weighed/stock_untracked are nil the same way — nil means
// "leave untouched", never "unset" or "false".
//
// A blank sku or unit is normalized to "absent" here (ut-docs#2324 review
// finding S3): updateItemExec's own SQL makes a blank sku a true no-op
// (COALESCE(NULLIF(?,”), sku)) but silently DEFAULTS a blank unit to
// "each" — neither is a meaningful "clear this field" the way blank IS for
// colour (see below), so reporting/auditing either as a real change would
// be false attribution. This normalization runs before the "any fields
// left?" check, so a request carrying only a blank sku/unit correctly
// reports "no changes" rather than a change that didn't actually happen.
//
// Colour is different: "" is a real, valid "no colour" state (same as
// cloudUpsertCategory), so a present-but-empty colour DOES proceed as a
// real, audited change — validated against the SAME fixed palette
// cloudUpsertCategory checks (catalogtypes.ValidItemColor) before anything
// else runs, so a refused colour never reaches the primary gate or the
// write.
//
// CategoryID/BrandID/TaxCodeID are deliberately never touched here, even
// though they're part of catalogtypes.ItemInput: the merchant portal has no
// safe way to offer that picker yet (needs the read-side lookup sync ADR-
// 0095 Decision 2 hasn't shipped, ut-docs#2354) — UpdateItemPartial only
// ever applies the six optional overrides above onto whatever it reads
// inside its own transaction.
//
// items is an admin-synced table (primary-wins pull, sync_admin_repo.go's
// adminTables), so this is gated and audited the same way every other
// catalog-mutating directive is (requirePrimaryDirective/
// auditCloudDirective, ut-docs#2353) — a write accepted here on a replica
// would silently vanish on the next admin pull. The gate runs after colour
// validation (a malformed request should report that specific problem) but
// before the existence check, which now happens inside UpdateItemPartial's
// own transaction — a replica correctly refuses regardless of whether the
// item exists.
func cloudUpdateItemDetails(ctx context.Context, d *common.Deps, itemID string, sku, description, unit, color *string, isWeighed, stockUntracked *bool) (string, error) {
	if sku != nil && strings.TrimSpace(*sku) == "" {
		sku = nil
	}
	if unit != nil && strings.TrimSpace(*unit) == "" {
		unit = nil
	}
	if color != nil {
		c := strings.TrimSpace(*color)
		if !catalogtypes.ValidItemColor(c) {
			return "", fmt.Errorf("colour %q is not one of the item palette colours", c)
		}
		color = &c
	}

	var changed []string
	auditPayload := map[string]any{}
	if sku != nil {
		changed = append(changed, "sku")
		auditPayload["sku"] = *sku
	}
	if description != nil {
		changed = append(changed, "description")
		auditPayload["description"] = *description
	}
	if unit != nil {
		changed = append(changed, "unit")
		auditPayload["unit"] = *unit
	}
	if color != nil {
		changed = append(changed, "color")
		auditPayload["color"] = *color
	}
	if isWeighed != nil {
		changed = append(changed, "is_weighed")
		auditPayload["is_weighed"] = *isWeighed
	}
	if stockUntracked != nil {
		changed = append(changed, "stock_untracked")
		auditPayload["stock_untracked"] = *stockUntracked
	}

	if len(changed) == 0 {
		return "no changes", nil
	}

	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	ok, err := data.NewCatalogRepo(d.Db).UpdateItemPartial(ctx, itemID, sku, description, unit, color, isWeighed, stockUntracked)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("item not found")
	}
	auditCloudDirective(ctx, d, "item", itemID, "cloud_item_details_updated", auditPayload)
	return "details updated: " + strings.Join(changed, ", "), nil
}

// maxModifierSelect bounds min_select/max_select (ut-docs#2376): the
// item_modifier_groups CHECK constraint only requires
// min_select >= 0 AND max_select >= min_select, no upper bound, so an
// absurd value (e.g. 999999999) would otherwise be accepted and render a
// nonsensical "choose between 0 and 999999999" picker on the sale screen
// (pos_modifiers_api.go's selection-count check). Not money/tax-relevant —
// mirrored in catalog/handlers.go's local admin creator (same value,
// separate package) and ut-cloud's internal/claims.maxModifierGroupSelect
// (separate repo).
const maxModifierSelect = 50

// cloudUpsertModifierGroup is the upsert_modifier_group hook (ut-docs#2322
// "modifier groups editor" slice of ut-docs#2289, ADR-0095 Decision 1): the
// cloud panel's per-item modifier-group creator — CREATE-ONLY, the same
// scope cut cloudUpsertCategory shipped with (no id in the payload at all;
// the read-side StoreSnapshot extension, ADR-0095 Decision 2, hasn't
// shipped, so the portal has no way to discover an existing group's id to
// edit by, or to offer an "attach an existing group" picker — see
// cloudUpsertCategory's own doc comment for the full reasoning, which
// applies identically here). item_id is OPTIONAL since ADR-0101
// (ut-docs#2399): blank creates a SHOP-WIDE group with no assignment (the
// merchant assigns it to categories/items from /modifiers, or a later
// directive links it); present, it must name an item that exists on THIS
// till — unlike a category id, item ids ARE already known/surfaced to the
// cloud (every catalog snapshot row carries its own id) — and the new
// group is created and then linked to it, two repo calls in that order (a
// link failure after a successful create leaves a valid unassigned group,
// never a half-written row).
//
// item_modifier_groups (and its link/option tables) is an admin-synced
// table (sync_admin_repo.go's adminTables), same as items/categories, so
// this is gated and audited the same way every other catalog-mutating
// directive is (requirePrimaryDirective/auditCloudDirective, ut-docs#2353).
//
// Directives are at-least-once, so a retried CREATE must not duplicate: an
// existing ACTIVE group with the same name (case-insensitive, matching
// cloudUpsertCategory's own active-only dedupe) — already linked to this
// item when one is given, anywhere in the shop when none is — counts as
// success and is left untouched — the retry is a no-op, not a silent edit
// of a group the merchant may have changed locally since. The idempotency
// scan and the item-existence check both run BEFORE the primary gate, same
// reasoning as cloudCreateItem/cloudUpsertCategory: a replica replaying an
// already-applied create should report success, not a spurious refusal,
// and a read-only existence check is safe on a replica too.
//
// min_select/max_select and each option's price_delta_minor are validated
// independently of the cloud's own check (the cloud already enforces this
// too, but this till does not trust that — "validate all external input"),
// mirroring the till's own CHECK constraints
// (min_select >= 0 AND max_select >= min_select; price_delta_minor >= 0,
// additive-only per data.ModifierRepo.CreateOption's own rule), plus the
// local admin creator's own two normalisations (max_select is clamped to at
// least 1; a "required" group's min_select is raised to at least 1) so a
// cloud-created group is always within the same envelope a locally created
// one is. Options are created in the given order, their sort_order
// following that order — zero options is valid, a group may exist with none
// yet, same as CreateGroup's own rule; if an option insert fails partway,
// the whole group is rolled back rather than left half-created.
func cloudUpsertModifierGroup(ctx context.Context, d *common.Deps, itemID, name string, required bool, minSelect, maxSelect int, options []cloudsync.ModifierGroupOption) (string, error) {
	itemID = strings.TrimSpace(itemID)
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("name required")
	}
	if minSelect < 0 || maxSelect < 0 {
		return "", fmt.Errorf("min_select and max_select must be >= 0")
	}
	if minSelect > maxModifierSelect || maxSelect > maxModifierSelect {
		return "", fmt.Errorf("min_select and max_select must be <= %d", maxModifierSelect)
	}
	// The same two normalisations the LOCAL admin creator applies
	// (catalog/handlers.go's POST /api/catalog/modifier-group): a group that
	// can never be picked from is meaningless, and a "required" group that
	// asks for zero picks is a contradiction the sale-time validator cannot
	// enforce — pos_modifiers_api.go checks only MinSelect/MaxSelect, never
	// Required, so required+min_select=0 would render the picker's "*" and
	// still let a pick be skipped server-side. Mirrored here so a
	// cloud-created group can never land in a state the till's own admin UI
	// would refuse to produce (2026-09-17 review, ut-docs#2322).
	if maxSelect < 1 {
		maxSelect = 1
	}
	if required && minSelect < 1 {
		minSelect = 1
	}
	if minSelect > maxSelect {
		return "", fmt.Errorf("min_select must be <= max_select")
	}
	for _, opt := range options {
		if strings.TrimSpace(opt.Name) == "" {
			return "", fmt.Errorf("option name required")
		}
		if opt.PriceDeltaMinor < 0 {
			return "", fmt.Errorf("option %q: price_delta_minor must be >= 0 (additive-only)", opt.Name)
		}
	}

	modRepo := data.NewModifierRepo(d.Db)
	if itemID != "" {
		repo := data.NewCatalogRepo(d.Db)
		if exists, err := repo.ItemExists(ctx, itemID); err != nil {
			return "", err
		} else if !exists {
			return "", fmt.Errorf("item not found")
		}
		existing, err := modRepo.ListAllGroupsForItem(ctx, itemID)
		if err != nil {
			return "", err
		}
		for _, g := range existing {
			// ACTIVE groups only, exactly like cloudUpsertCategory's own
			// dedupe (`c.IsActive && strings.EqualFold(...)`):
			// ListAllGroupsForItem deliberately includes deactivated
			// groups, and treating one of those as "already exists" would
			// refuse a genuinely new create forever while reporting success
			// to the portal — the merchant's request silently dropped
			// (2026-09-17 review, ut-docs#2322).
			if g.IsActive && strings.EqualFold(g.Name, name) {
				return "modifier group " + g.Name + " already exists on this item", nil
			}
		}
	} else {
		// No item: a shop-wide group (ADR-0101). Dedupe against every
		// ACTIVE group in the shop — ListActiveModifierGroups is exactly
		// that set, so a retried standalone create is a no-op too.
		existing, err := modRepo.ListActiveModifierGroups(ctx)
		if err != nil {
			return "", err
		}
		for _, g := range existing {
			if strings.EqualFold(g.Name, name) {
				return "modifier group " + g.Name + " already exists", nil
			}
		}
	}

	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}

	sortOrder := 0
	if itemID != "" {
		next, err := modRepo.NextGroupSortOrderForItem(ctx, itemID)
		if err != nil {
			return "", err
		}
		sortOrder = next
	}
	groupID := uuid.NewString()
	modOptions := make([]data.ModifierOption, len(options))
	for i, opt := range options {
		modOptions[i] = data.ModifierOption{Name: strings.TrimSpace(opt.Name), PriceDeltaMinor: opt.PriceDeltaMinor, SortOrder: i}
	}
	// Group insert, item link and every option insert happen inside ONE
	// transaction (ModifierRepo.CreateGroupWithOptions, ut-docs#2375): a
	// mid-way failure leaves nothing behind, so directives' at-least-once
	// retry hits the name dedupe above cleanly instead of finding (and
	// needing to compensate for) a half-created group.
	if _, err := modRepo.CreateGroupWithOptions(ctx, groupID, itemID, name, required, minSelect, maxSelect, sortOrder, modOptions); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "modifier_group", groupID, "cloud_modifier_group_created", map[string]any{
		"item_id": itemID, "name": name, "required": required,
		"min_select": minSelect, "max_select": maxSelect, "option_count": len(options),
	})
	return fmt.Sprintf("created modifier group %s (%d option(s))", name, len(options)), nil
}

// cloudCreateItem creates a catalog item from a directive. Directives are
// at-least-once, so a retry must not duplicate: an existing active item with
// the same name counts as success. A barcode already attached elsewhere
// fails the directive (visible in the result column) rather than stealing it.
//
// items is an admin-synced table (primary-wins pull, sync_admin_repo.go's
// adminTables), same as the local admin item-create handler's own
// requirePrimary gate (catalog/handlers.go) — a directive applied on a
// replica till would silently vanish on the next admin pull, so it's
// refused up front instead, same reasoning (ut-docs#2353). The write is
// also audited under the "system" actor, the same pattern cloudAdjustStock
// and sync_admin.go's admin_pulled already use to distinguish a
// cloud-originated mutation from an operator's own action at the till.
func cloudCreateItem(ctx context.Context, d *common.Deps, name string, priceMinor int64, barcode string) (string, error) {
	name = strings.TrimSpace(name) // the stored value, for the dedupe, audit row and message
	repo := data.NewCatalogRepo(d.Db)
	// Idempotency check first, gate second: on a replica, the item most
	// directives replay against has usually already arrived via the normal
	// admin pull, so an at-least-once retry that finds the desired state
	// already true should report success, not a spurious replica refusal
	// (ut-docs#2353 review). Only a *real* write attempt needs the gate.
	if _, exists, err := repo.FindActiveItemByName(ctx, name); err == nil && exists {
		return "item already exists", nil
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	if barcode != "" {
		if taken, err := repo.BarcodeExists(ctx, barcode); err == nil && taken {
			return "", fmt.Errorf("barcode %s is already in use", barcode)
		}
	}
	id, err := repo.CreateItem(ctx, catalogtypes.ItemInput{
		Name: name, BasePrice: priceMinor, IsActive: true,
	})
	if err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "item", id, "cloud_item_created", map[string]any{
		"name": name, "price_minor": priceMinor, "barcode": barcode,
	})
	if barcode != "" {
		if err := repo.AddBarcode(ctx, catalogtypes.BarcodeInput{
			ItemID: id, Barcode: barcode, IsPrimary: true,
		}); err != nil {
			var conflict *data.BarcodeConflictError
			if errors.As(err, &conflict) {
				// Same fix as the catalog/import UUID leak (ut-docs#303):
				// name the conflicting item/variant instead of its raw
				// internal ID in this directive-result text (reported
				// back to the cloud dashboard). "en" — this whole hooks
				// struct's result strings are operational/audit text, not
				// shop-floor UI, so unlike import_page.go they're
				// deliberately not routed through the shop's own locale.
				return "created " + name + " (barcode not attached: " + common.FriendlyBarcodeConflict(ctx, repo, "en", err) + ")", nil
			}
			// Not a conflict — unlike import_page.go's operator-facing
			// text, this string's only reader is a developer/admin on the
			// cloud dashboard, so the real error stays (ut-docs#303
			// review: genericizing this too made non-conflict failures
			// undiagnosable from the cloud side, a real regression).
			return "created " + name + " (barcode not attached: " + err.Error() + ")", nil
		}
	}
	return "created " + name, nil
}

// collectPluginList reads the check-in's plugin_list (a variable for tests).
var collectPluginList = pluginsettingsreport.List
