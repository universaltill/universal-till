package pages

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	"golang.org/x/net/idna"

	"github.com/universaltill/universal-till/internal/bgremove"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diagnostics"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/kiosk"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/taxrate"
)

// secretSettingCheck returns the "is this key a credential?" predicates for
// one plugin's settings page (ADR-0082, ut-docs#1739): isSecret is masked
// (password field, value never sent to the page) when either the key-name
// heuristic (plugins.IsSecretSettingKey — the same rule internal/data seals
// on) matches OR the plugin's manifest declares the key `type: "secret"`;
// declaredSecret reads the manifest half directly (not derived from isSecret
// by subtraction — a prior version of this function computed it as
// `isSecret(key) && !plugins.IsSecretSettingKey(key)`, which only stayed
// correct because isSecret was exactly heuristic-or-declared; a derived copy
// of a rule this codebase's own conventions warn against, review finding).
//
// resolved is false only when the plugin's manifest could NOT be
// authoritatively determined (a DB error, a path-traversal guard trip, or an
// active plugin version whose manifest.json is missing/corrupt —
// InstalledManifest's own doc comment draws this line) — as opposed to a
// plugin that simply has no active version, which is a legitimate "declares
// nothing" state (resolved=true, manifest=nil). GET (display/masking) may
// safely degrade to the heuristic alone when resolved is false — that is
// display-only, never an at-rest exposure. The POST handler MUST refuse to
// write when resolved is false instead of degrading: an unresolved manifest
// could be hiding a `type: "secret"` declaration on a key the heuristic
// doesn't catch, and writing that key's value while unable to prove it
// isn't declared secret would risk sealing nothing when it should have
// sealed — this was ut-docs#1739's review blocker (a manifest read failure
// silently stored a live credential in cleartext with a 200 OK).
//
// declaredEndpoint reads the manifest's `type: "endpoint"` declarations
// (ADR-0121 §2, ut-docs#3328) off the same manifest read, so the POST
// handler can validate those values before it writes anything.
func secretSettingCheck(ctx context.Context, d *common.Deps, pluginID string) (isSecret, declaredSecret, declaredEndpoint func(key string) bool, resolved bool) {
	manifest, _, err := plugins.InstalledManifest(ctx, d.Db, pluginID)
	resolved = err == nil
	if err != nil {
		logging.L().Warnf("plugin settings: could not read manifest for %s (%v) — display falls back to the key-name heuristic; writes are refused until this resolves (ADR-0082)", pluginID, err)
		manifest = nil
	}
	isSecret = func(key string) bool {
		return plugins.IsSecretSettingKey(key) || manifest.SettingDeclaredSecret(key)
	}
	declaredSecret = func(key string) bool {
		return manifest.SettingDeclaredSecret(key)
	}
	declaredEndpoint = func(key string) bool {
		return manifest.SettingDeclaredEndpoint(key)
	}
	return isSecret, declaredSecret, declaredEndpoint, resolved
}

// choiceOptionView is one entry of a `type: "choice"` setting's dropdown.
type choiceOptionView struct {
	Value, Label string
	Selected     bool
	Unknown      bool // a stored value outside the options (show_when then hides nothing)
	Asked        bool // supplied by the plugin (options_ask): its label is plain text, direction auto
}

// settingsFormManifest returns the plugin's installed manifest for its
// settings-form metadata (ut-docs#2832), or nil when it can't be read. Nil
// is safe on both sides: the page degrades to plain text boxes in storage
// order, and the POST handler has already refused to save when the manifest
// is unresolvable (secretSettingCheck), so a nil here only means the plugin
// declares nothing.
func settingsFormManifest(ctx context.Context, d *common.Deps, pluginID string) *plugins.Manifest {
	m, _, err := plugins.InstalledManifest(ctx, d.Db, pluginID)
	if err != nil {
		return nil
	}
	return m
}

// notifyKeysOf returns the changed keys the manifest declares notify_on_change.
func notifyKeysOf(m *plugins.Manifest, changed []string) []string {
	if m == nil {
		return nil
	}
	var out []string
	for _, k := range changed {
		if decl := m.SettingDecl(k); decl != nil && decl.NotifyOnChange {
			out = append(out, k)
		}
	}
	return out
}

// settingForm is one setting's settings-form metadata (ut-docs#2832).
type settingForm struct {
	Label   string             // translated label; the raw key when none is declared
	Help    string             // translated help line; "" = none
	Choice  bool               // `type: "choice"`: rendered as a dropdown of Options
	Options []choiceOptionView // dropdown entries, Selected = the stored value
	ShowKey string             // show_when.key; "" = always shown
	ShowIn  string             // show_when.in, comma-joined (values carry no comma, validated)
	Hidden  bool               // show_when not met (chain-aware: visibility)
	// ShowStored is the controlling setting's stored value, set only when
	// that controller can itself be hidden: a hidden controller counts as
	// holding it (chained show_when, ut-docs#4666). "" and unset = none.
	ShowStored    string
	HasShowStored bool
	Ask           bool   // options_ask: the plugin supplies the entries (ADR-0121 S5)
	AskOn         string // settings whose change re-asks (depends_on + show_when.key), comma-joined
	order         int    // manifest declaration index; undeclared keys sort last
	// Guidance (ADR-0121 S6, ut-docs#4667).
	Guide     string       // translated guide text for the ? popover; "" = none
	GuideURL  string       // the declared https URL (a new-tab link only when GuideLink)
	GuideHost string       // ASCII (punycode) host name core computed from GuideURL
	GuideLink bool         // GuideURL may be a new-tab link (guideLinksAllowed); false = QR + host only
	GuideQR   template.URL // PNG data URI of GuideURL
	HasGuide  bool         // a ? button is drawn (guide and/or guide_url)
	Paste     bool         // a Paste button is drawn (text/secret only)
}

// undeclaredSettingOrder sorts settings the manifest doesn't declare after
// every declared one (the stable sort keeps their storage order).
const undeclaredSettingOrder = 1 << 30

// buildSettingForm derives one setting's form metadata from its manifest
// declaration: translated label/help, dropdown options for a choice (a
// stored value that is not an option stays selectable as itself), the
// show_when condition evaluated against the controlling values in stored
// (showWhenHidden), and the
// declaration index the form is ordered by. A nil manifest or undeclared
// key gives the plain text box, labelled with its key.
func buildSettingForm(m *plugins.Manifest, key, value string, stored map[string]string, locale string) settingForm {
	f := settingForm{Label: key, order: undeclaredSettingOrder}
	decl := m.SettingDecl(key)
	if decl == nil {
		return f
	}
	for i := range m.Settings {
		if m.Settings[i].Key == key {
			f.order = i
			break
		}
	}
	if decl.Label != "" {
		f.Label = httpx.T(locale, decl.Label)
	}
	if decl.Help != "" {
		f.Help = httpx.T(locale, decl.Help)
	}
	applyGuidance(&f, decl, locale)
	if decl.Type == plugins.SettingTypeChoice {
		f.Choice = true
		f.Ask = decl.OptionsAsk
		if f.Ask {
			f.AskOn = askOnKeys(decl)
		}
		f.Options = mergeChoiceOptions(decl, value, nil, locale)
	}
	if w := decl.ShowWhen; w != nil {
		f.ShowKey = w.Key
		f.ShowIn = strings.Join(w.In, ",")
		// stored holds the controlling values: the stored ones, or on a
		// re-rendered refused save the submitted ones (controlValue).
		f.Hidden = showWhenHidden(m, w, stored[w.Key])
	}
	return f
}

// guideQRPixels is the guide_url QR's edge in pixels: big enough for a phone
// camera at arm's length on a 1024x600 till.
const guideQRPixels = 192

// applyGuidance fills the S6 fields from a declaration (ut-docs#4667). The
// guide text comes from the plugin's own locales (offline); the QR and the
// visible host name are computed here from the validated https guide_url, so
// the plugin never sets link text.
func applyGuidance(f *settingForm, decl *plugins.ManifestSetting, locale string) {
	if decl.Guide != "" {
		f.Guide = httpx.T(locale, decl.Guide)
	}
	if decl.GuideURL != "" {
		if u, err := url.Parse(decl.GuideURL); err == nil && u.Scheme == "https" && u.Hostname() != "" {
			host, herr := idna.Lookup.ToASCII(u.Hostname())
			if png, err := qrcode.Encode(decl.GuideURL, qrcode.Medium, guideQRPixels); err == nil && herr == nil && host != "" {
				f.GuideURL = decl.GuideURL
				// The ASCII form, so a look-alike Unicode domain cannot
				// pass for a familiar one.
				f.GuideHost = host
				f.GuideQR = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
			}
		}
	}
	f.HasGuide = f.Guide != "" || f.GuideURL != ""
	f.Paste = decl.Paste && (decl.Type == "" || decl.Type == plugins.SettingTypeText || decl.Type == plugins.SettingTypeSecret)
}

// guideLinksAllowed reports whether a guide_url may be a new-tab link: only
// where there is a tab bar to come back from. Not on a dedicated till
// (UT_KIOSK=1), a pinned Android kiosk (Android never sets UT_KIOSK) or a
// till in self-order mode; those show the QR and the host only.
func guideLinksAllowed(ctx context.Context, d *common.Deps) bool {
	return !httpx.KioskMode() && !kiosk.KioskPinned() && !inSelfOrderMode(ctx, d)
}

// allowGuideLinks sets GuideLink on every view with a guide_url when
// allowed is true. The zero value (no link) is the safe default.
func allowGuideLinks(views []pluginSettingView, allowed bool) {
	for i := range views {
		views[i].GuideLink = allowed && views[i].GuideURL != ""
	}
}

// resolveSettingNotice is the notice key drawn above a field: the manifest's
// declared `notice` wins; the core-neutral settingNoticeKey hard-code stays
// only until the AI plugin declares its own (ut-docs#4109, #4667).
func resolveSettingNotice(decl *plugins.ManifestSetting, pluginID, key, value string) string {
	if decl != nil && decl.Notice != "" {
		return decl.Notice
	}
	return settingNoticeKey(pluginID, key, value)
}

// isTaxRateOverridesKey reports whether a plugin setting is a per-tax-code
// takeaway rate override map (ut-docs#190) — a settings-surface convention
// any tax plugin can adopt (same family as plugins.IsSecretSettingKey): the
// generic text editor is replaced with a typed, one-row-per-tax-code
// editor instead of raw JSON. ut-plugin-tax-de's takeaway_rate_overrides
// setting is the first (and so far only) adopter.
func isTaxRateOverridesKey(key string) bool {
	return key == "takeaway_rate_overrides"
}

// settingNoticeKey returns the i18n key of a disclosure rendered ABOVE one
// specific plugin setting's input, or "" for every other field. Today the
// only adopter is the AI plugin's hosted-provider api_key (ADR-0085,
// ut-docs#1708): an operator must read what a hosted vendor receives before
// they can type a key, so the notice is scoped to that plugin's that key —
// not to every plugin's every secret field (same per-plugin-key
// special-case family as isTaxRateOverridesKey). The template renders it
// above the input in both the `.Secret` branch and the plain-text branch.
//
// Second adopter (ut-docs#3126): the AI plugin's plain-text image_model,
// when its stored value is set but off the licence-checked allow-list
// (bgremove.ImageModelAllowed — rembg's bria-rmbg default among them). Resolution
// leaves the shop's own service unused for such a value and the till on its
// built-in background removal (ut-docs#4137, #4448); the generic editor has no
// per-plugin save-time validation, so this hint says why (never a modal).
// value is the stored plain value; the resolver trims it the same way.
//
// Third adopter (ut-docs#4095): the AI plugin's plain-text image_endpoint,
// when its stored value is set but not a plain http(s) URL
// (plugins.ValidEndpointURL, the rule bgremove applies at resolve time). The
// setting is deliberately not `type: "endpoint"` (that would grant the WASM
// plugin http:lan egress to the rembg host), so save never checks it; such a
// value leaves the shop's own service unused and the till on its built-in
// background removal, and this hint says why.
func settingNoticeKey(pluginID, key, value string) string {
	if !isAIProvider(pluginID) {
		return ""
	}
	switch key {
	case "api_key":
		return "plugins.settings.ai.hosted_provider_notice"
	case "image_model":
		if v := strings.TrimSpace(value); v != "" && !bgremove.ImageModelAllowed(v) {
			return "plugins.settings.ai.image_model_unsupported"
		}
	case "image_endpoint":
		if v := strings.TrimSpace(value); v != "" && !plugins.ValidEndpointURL(v) {
			return "plugins.settings.ai.image_endpoint_invalid"
		}
	}
	return ""
}

// taxOverrideRow is one row of the typed takeaway-overrides editor: either
// an active tax code (Orphan=false) or an existing override entry whose
// tax_code_id no longer matches an active tax code (Orphan=true, kept only
// so it can be cleared).
type taxOverrideRow struct {
	TaxCodeID          string
	Name               string
	DineInPercent      string // display only
	OverridePercent    string // current value as a percent string, "" if unset
	PlaceholderPercent string // suggested value (pinned takeaway rate), "" if none
	Orphan             bool
	// InvalidStoredPercent is the stored entry's percent text when it is out
	// of the accepted range (bp <= 0 or > taxrate.MaxBP), "" otherwise. Such a
	// row renders a blank input (a bad prefill would block the whole form) and
	// a visible notice naming the stored value (ut-docs#4086).
	InvalidStoredPercent string
	// Error marks a submitted value the save refused (ut-docs#4157): the
	// row keeps what was typed and says why under it.
	Error bool
}

// unwrapSettingValue unwraps a plugin_settings.value_json's JSON-string
// encoding to its plain text, so callers work with what the plugin itself
// would see. Delegates to data.DecodeMapSettingValue (ut-docs#1269), the
// shared decode seam also used by MergeAdditiveJSONMapSetting's read side.
// NOT the same unwrap hostSettingsGet performs (internal/plugins/
// wasm_hostfns.go) — that one unwraps unconditionally, so a stored bare
// `null` yields "" there vs. "null" here; deliberately left as its own
// independent seam by this card (ut-docs#1269 non-goal), harmless today
// because the one caller here (line ~360) only ranges over the result.
func unwrapSettingValue(valueJSON string) string {
	return data.DecodeMapSettingValue(valueJSON)
}

// buildTaxOverrideRows assembles the typed editor's rows from the current
// stored overrides map and the shop's active tax codes. Returns ok=false
// when there's nothing to show typed (no active tax codes and no existing
// overrides) — the caller falls back to the plain text input.
//
// Every percent string is localized with httpx.LocalizeMajor so a comma-locale
// till prefills "7,5" (ParsePercentBP accepts either separator on save).
func buildTaxOverrideRows(currentValue string, taxCodes []data.TaxCodeView, locale string) ([]taxOverrideRow, bool) {
	overrides := map[string]int{}
	if trimmed := strings.TrimSpace(currentValue); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &overrides); err != nil {
			// A stored value that doesn't parse (hand-edited raw JSON?) must
			// never be silently masked as an empty editor and overwritten on
			// the next save — fall back to the raw text input so the actual
			// value stays visible and fixable (same stance as
			// MergeAdditiveJSONMapSetting's refuse-to-clobber rule).
			return nil, false
		}
	}
	if len(taxCodes) == 0 && len(overrides) == 0 {
		return nil, false
	}
	pct := func(bp int) string { return httpx.LocalizeMajor(taxrate.FormatPercent(bp), locale) }
	// The read-only rate and the invalid-entry message are on-screen text
	// with the sign and digits of the locale (ut-docs#4281); input values
	// keep pct (the field reads them back).
	shown := func(bp int) string { return httpx.FormatPercentDisplay(taxrate.FormatPercent(bp), locale) }
	valid := func(bp int) bool { return bp > 0 && bp <= taxrate.MaxBP }
	var rows []taxOverrideRow
	seen := map[string]bool{}
	for _, tc := range taxCodes {
		seen[tc.ID] = true
		row := taxOverrideRow{
			TaxCodeID:     tc.ID,
			Name:          tc.Name,
			DineInPercent: shown(int(tc.RateBP)),
		}
		if bp, ok := overrides[tc.ID]; ok {
			if valid(bp) {
				row.OverridePercent = pct(bp)
			} else {
				row.InvalidStoredPercent = shown(bp)
			}
		}
		if tc.TakeawayRateBP != nil {
			row.PlaceholderPercent = pct(int(*tc.TakeawayRateBP))
		}
		rows = append(rows, row)
	}
	var orphanIDs []string
	for id := range overrides {
		if !seen[id] {
			orphanIDs = append(orphanIDs, id)
		}
	}
	sort.Strings(orphanIDs)
	for _, id := range orphanIDs {
		row := taxOverrideRow{TaxCodeID: id, Name: id, Orphan: true}
		if bp := overrides[id]; valid(bp) {
			row.OverridePercent = pct(bp)
		} else {
			row.InvalidStoredPercent = shown(bp)
		}
		rows = append(rows, row)
	}
	return rows, true
}

// httpStatusError carries a specific HTTP status + already-localized message
// out of parseTaxOverrides, so the caller can respond exactly rather than
// falling back to a generic 500.
type httpStatusError struct {
	status int
	msg    string
}

func (e httpStatusError) Error() string { return e.msg }

// parseTaxOverrides validates the typed takeaway-overrides submission and
// assembles the resulting tax_code_id -> basis-points map, starting FROM the
// currently stored map: an entry whose field is ABSENT from the form is
// preserved (the rendered form may predate that tax code or entry — replacing
// the whole map from the form alone silently deleted entries a concurrent
// writer, e.g. a catalog import's MergeAdditiveJSONMapSetting, had added), a
// present-but-blank field explicitly removes the entry, and a valid value
// sets it. Pure validation — no writes — so a caller can run it BEFORE any
// setting is persisted.
//
// The value is read by httpx.ParsePercentBP (ut-docs#2974): '.' or ',' as
// the separator, at most 2 decimals, digits only, so exponents, NaN, Inf and
// signs are refused by construction. A non-blank value of 0 bp is rejected
// too: the plugin ignores bp<=0, so "saving" it would silently store nothing
// while reporting success. Above 100% (10000 bp) is refused as well.
//
// bad names every tax_code_id whose submitted rate was refused (ut-docs#4157:
// each becomes a field error on its row); the map is only usable when bad
// is empty.
func parseTaxOverrides(form map[string][]string, current map[string]int, taxCodes []data.TaxCodeView) (overrides map[string]int, bad map[string]bool) {
	// Only tax_code_ids that are either an active tax code or an existing
	// orphan entry are accepted — the form cannot invent entries.
	allowed := map[string]bool{}
	for _, tc := range taxCodes {
		allowed[tc.ID] = true
	}
	overrides = map[string]int{}
	for id, bp := range current {
		allowed[id] = true
		overrides[id] = bp
	}
	for id := range allowed {
		vals, ok := form["takeaway_pct_"+id]
		if !ok || len(vals) == 0 {
			continue // field absent from the form: preserve the stored entry
		}
		val := strings.TrimSpace(vals[0])
		if val == "" {
			delete(overrides, id) // present but blank: explicit removal
			continue
		}
		bp, err := httpx.ParsePercentBP(val)
		if err != nil || bp <= 0 || bp > 10000 {
			if bad == nil {
				bad = map[string]bool{}
			}
			bad[id] = true
			continue
		}
		overrides[id] = int(bp)
	}
	return overrides, bad
}

// taxOverridesWrite turns an already-validated overrides map into the
// setting write for the batch save (ut-docs#4157), using the exact same
// JSON-string encoding the generic settings path uses (so
// settings_get/hostSettingsGet's unwrap keeps working unchanged) — via
// data.EncodeMapSettingValue (ut-docs#1269), the shared encode seam also
// used by MergeAdditiveJSONMapSetting's write side. changed is false when
// the encoded map equals what is stored (nothing to write).
func taxOverridesWrite(row data.PluginSettingRow, overrides map[string]int) (w data.PluginSettingWrite, changed bool, err error) {
	raw, err := data.EncodeMapSettingValue(overrides)
	if err != nil || raw == row.ValueJSON {
		return w, false, err
	}
	// A rate-override map is never a manifest-declared secret (declaredSecret
	// false); the repository's key-name heuristic still applies regardless.
	return data.PluginSettingWrite{Key: row.Key, Scope: row.Scope, ValueJSON: raw}, true, nil
}

// emitTaxOverrideProvenance records, after a committed save, which tax
// codes gained or lost an active takeaway override — diagnostic-mode
// provenance (ADR-0092 §2, ut-docs#2169). Tax code ids only — the rate
// value and the code's name never travel.
func emitTaxOverrideProvenance(beforeValueJSON string, overrides map[string]int) {
	if !diagnostics.Active() {
		return
	}
	before := map[string]int{}
	_ = json.Unmarshal([]byte(data.DecodeMapSettingValue(beforeValueJSON)), &before)
	for id := range overrides {
		if _, had := before[id]; !had {
			diagnostics.Emit(diagnostics.TaxProvenance{TaxCodeID: id, From: diagnostics.ProvenanceAbsent, To: diagnostics.ProvenanceActiveOverride})
		}
	}
	for id := range before {
		if _, still := overrides[id]; !still {
			diagnostics.Emit(diagnostics.TaxProvenance{TaxCodeID: id, From: diagnostics.ProvenanceActiveOverride, To: diagnostics.ProvenanceAbsent})
		}
	}
}

// pluginSettingView is one setting on the settings form.
type pluginSettingView struct {
	Key, Value  string
	Secret      bool   // rendered masked; its value is never sent to the page
	IsSet       bool   // a value already exists (for the "leave blank to keep" hint)
	KeyPullChip string // status chip of the provider key pull (ADR-0258); "" = none
	Unreadable  bool   // a sealed value exists but this till cannot open it: enter it again (ut-docs#5157)
	PerTill     bool   // register-scoped: this till's own value, never synced
	Typed       bool   // rendered as the typed takeaway-overrides editor instead
	TaxRows     []taxOverrideRow
	Notice      string // i18n key of a disclosure shown above the input (settingNoticeKey); "" = none
	settingForm        // settings-form metadata from the installed manifest (ut-docs#2832)
	// Settings form v2, S2 (ut-docs#4157).
	Kind        string // bool|number|percent|money (settingFieldKind); "" = text box / own branch
	Checked     bool   // bool: the switch's state
	Required    bool
	MaxLen      int
	Placeholder string // translated
	Currency    string // money: the shop currency's code
	Error       string // translated field error; "" = none
	// Asked options (ADR-0121 S5, ut-docs#4160).
	PluginID  string
	AskFailed bool   // the plugin could not be asked / answered badly (fragment only)
	AskMsg    string // failed|saved_missing|empty|"" — the line under the dropdown (fragment only)
	Invalid   bool   // the save refused this field: the fragment keeps aria-invalid
}

// settingsFormState carries a refused save back into the form it re-renders
// (ut-docs#4157): the submitted values (kept, except secrets) and each bad
// field's error. The zero value shows the stored values.
type settingsFormState struct {
	form        map[string][]string
	errs        map[string]*fieldError
	takeawayBad map[string]bool
}

// storedControlValues maps each key to its stored plain value, for show_when.
// A key can have a global and a per-till row; show_when reads the shop-wide
// one when both exist.
func storedControlValues(rows []data.PluginSettingRow) map[string]string {
	stored := make(map[string]string, len(rows))
	for _, row := range rows {
		if _, seen := stored[row.Key]; !seen || row.Scope == "global" {
			stored[row.Key] = unwrapSettingValue(row.ValueJSON)
		}
	}
	return stored
}

// controlValues is storedControlValues with each value the form submitted
// in its place (controlValue), so show_when follows what was entered.
func controlValues(m *plugins.Manifest, form map[string][]string, stored map[string]string) map[string]string {
	if form == nil {
		return stored
	}
	cur := make(map[string]string, len(stored))
	for k := range stored {
		cur[k] = controlValue(m, form, stored, k)
	}
	return cur
}

// buildPluginSettingViews assembles the settings form from the stored rows
// and the installed manifest, in manifest order; st re-renders a refused
// save. A manifest without v2 fields renders exactly as before S2.
func buildPluginSettingViews(ctx context.Context, catalogRepo *data.CatalogRepo, pluginID string, rows []data.PluginSettingRow, manifest *plugins.Manifest, isSecret func(string) bool, locale string, st settingsFormState) ([]pluginSettingView, error) {
	stored := storedControlValues(rows)
	cur := controlValues(manifest, st.form, stored)
	vis := newSettingVisibility(manifest, st.form, stored)
	currency := httpx.ActiveCurrency()
	submitted := func(key string) (string, bool) {
		vals, ok := st.form["setting_"+key]
		if !ok || len(vals) == 0 {
			return "", false
		}
		return vals[0], true
	}
	var views []pluginSettingView
	for _, row := range rows {
		v := unwrapSettingValue(row.ValueJSON)
		decl := manifest.SettingDecl(row.Key)
		sv := pluginSettingView{PluginID: pluginID, Key: row.Key, Value: v, Secret: isSecret(row.Key), PerTill: row.Scope == "register", Notice: resolveSettingNotice(decl, pluginID, row.Key, v)}
		formValue := v
		if decl != nil && decl.Type == plugins.SettingTypeChoice {
			// A re-rendered choice keeps the submitted option; a value
			// outside the options (a tampered form) shows the stored one.
			if sub, ok := submitted(row.Key); ok && (decl.ChoiceAllows(strings.TrimSpace(sub)) || strings.TrimSpace(sub) == strings.TrimSpace(v) || (decl.OptionsAsk && plugins.AskedChoiceValueOK(strings.TrimSpace(sub)))) {
				formValue = strings.TrimSpace(sub)
			}
		}
		sv.settingForm = buildSettingForm(manifest, row.Key, formValue, cur, locale)
		if decl != nil && decl.ShowWhen != nil {
			sv.Hidden = vis.fieldHidden(row.Key)
			if vis.hideable(decl.ShowWhen.Key) {
				sv.ShowStored, sv.HasShowStored = stored[decl.ShowWhen.Key], true
			}
		}
		if decl != nil {
			sv.Required = decl.Required
			sv.MaxLen = decl.MaxLen
			if decl.Placeholder != "" {
				sv.Placeholder = httpx.T(locale, decl.Placeholder)
			}
		}
		if e := st.errs[row.Key]; e != nil {
			sv.Error = e.message(locale)
		}
		if sv.Secret {
			sv.IsSet = v != ""
			sv.Unreadable = row.Unreadable
			sv.KeyPullChip = keyPullChip(pluginID, row.Key, locale)
			sv.Value = "" // never render a secret's value into the page — not even a refused, just-typed one
			views = append(views, sv)
			continue
		}
		if isTaxRateOverridesKey(row.Key) {
			taxCodes, err := catalogRepo.ListTaxCodes(ctx)
			if err != nil {
				return nil, err
			}
			if taxRows, ok := buildTaxOverrideRows(v, taxCodes, locale); ok {
				sv.Typed = true
				sv.Error = "" // shown per row instead
				for i := range taxRows {
					if vals, ok := st.form["takeaway_pct_"+taxRows[i].TaxCodeID]; ok && len(vals) > 0 {
						taxRows[i].OverridePercent = vals[0]
					}
					taxRows[i].Error = st.takeawayBad[taxRows[i].TaxCodeID]
				}
				sv.TaxRows = taxRows
				views = append(views, sv)
				continue
			}
		}
		sub, isSubmitted := submitted(row.Key)
		switch kind := settingFieldKind(decl); kind {
		case plugins.SettingTypeBool:
			sv.Kind = kind
			sf := readStoredField(kind, row.ValueJSON, currency.Decimals, locale)
			sv.Checked = sf.Checked
			if on, ok := submittedBool(st.form, row.Key); ok {
				sv.Checked = on
			}
			if sf.Invalid && sv.Error == "" && !sv.Checked {
				sv.Error = fmt.Sprintf("%s (%s)", httpx.T(locale, "plugins.settings.error.stored_invalid"), sf.Display)
			}
		case plugins.SettingTypeNumber, plugins.SettingTypePercent, plugins.SettingTypeMoney:
			sv.Kind = kind
			if kind == plugins.SettingTypeMoney {
				sv.Currency = currency.Code
			}
			sf := readStoredField(kind, row.ValueJSON, currency.Decimals, locale)
			sv.Value = sf.Display
			if isSubmitted {
				sv.Value = sub
			}
			if sf.Invalid && sv.Error == "" && strings.TrimSpace(sv.Value) == strings.TrimSpace(sf.Display) {
				sv.Error = httpx.T(locale, "plugins.settings.error.stored_invalid")
			}
		default:
			if isSubmitted && (decl == nil || decl.Type != plugins.SettingTypeChoice) {
				sv.Value = sub
			}
		}
		views = append(views, sv)
	}
	// The manifest's declaration order is the form's order (a provider
	// choice before the fields it controls); storage order is by key.
	sort.SliceStable(views, func(i, j int) bool { return views[i].order < views[j].order })
	return views, nil
}

// settingsTabView is one tab of a manifest that declares settings_tabs
// (S1, ut-docs#4666).
type settingsTabView struct {
	ID         string // DOM id part; generalTabID for the core General tab
	Label      string
	Help       string
	Hidden     bool // the tab's show_when is unmet
	ShowKey    string
	ShowIn     string
	ShowStored string
	HasStored  bool
	Active     bool // opened: the first tab holding errors, else the first visible one
	ErrorCount int
	ErrorLabel string // accessible name of the error badge
	Settings   []pluginSettingView
}

// generalTabID is the DOM id of the core "General" tab. Plugin tab ids must
// start with [a-z], so it cannot collide with one.
const generalTabID = "_general"

// groupSettingTabs splits the flat, manifest-ordered views into tabs: the
// settings without a tab (and any stored key the manifest doesn't declare)
// in a core General tab first, then the declared tabs in manifest order. A
// tab with no settings is not drawn. A manifest without settings_tabs gives
// nil, which the template draws as the plain list.
func groupSettingTabs(m *plugins.Manifest, views []pluginSettingView, st settingsFormState, stored map[string]string, locale string) []settingsTabView {
	if m == nil || len(m.SettingsTabs) == 0 {
		return nil
	}
	vis := newSettingVisibility(m, st.form, stored)
	byTab := map[string][]pluginSettingView{}
	for _, sv := range views {
		id := generalTabID
		if decl := m.SettingDecl(sv.Key); decl != nil && decl.Tab != "" {
			id = decl.Tab
		}
		byTab[id] = append(byTab[id], sv)
	}
	var tabs []settingsTabView
	add := func(t settingsTabView) {
		for _, sv := range t.Settings {
			if sv.Error != "" || st.errs[sv.Key] != nil {
				t.ErrorCount++
			}
		}
		if t.Hidden {
			t.ErrorCount = 0
		}
		if t.ErrorCount > 0 {
			t.ErrorLabel = fmt.Sprintf(httpx.T(locale, "plugins.settings.tab.errors"), t.ErrorCount)
		}
		tabs = append(tabs, t)
	}
	if g := byTab[generalTabID]; len(g) > 0 {
		add(settingsTabView{ID: generalTabID, Label: httpx.T(locale, "plugins.settings.tab.general"), Settings: g})
	}
	for _, d := range m.SettingsTabs {
		if len(byTab[d.ID]) == 0 {
			continue
		}
		t := settingsTabView{ID: d.ID, Label: httpx.T(locale, d.Label), Settings: byTab[d.ID], Hidden: vis.tabHidden(d.ID)}
		if d.Help != "" {
			t.Help = httpx.T(locale, d.Help)
		}
		if w := d.ShowWhen; w != nil {
			t.ShowKey, t.ShowIn = w.Key, strings.Join(w.In, ",")
			if vis.hideable(w.Key) {
				t.ShowStored, t.HasStored = stored[w.Key], true
			}
		}
		add(t)
	}
	open := -1
	for i, t := range tabs {
		if t.ErrorCount > 0 {
			open = i
			break
		}
		if open < 0 && !t.Hidden {
			open = i
		}
	}
	if open >= 0 { // the first tab with errors, else the first visible one
		tabs[open].Active = true
	}
	return tabs
}

// validatePluginSettings checks a submitted settings form against the
// manifest (ADR-0121 S2, ut-docs#4157) and returns the writes a save makes
// — only values that differ from what is stored — or the errors that
// refuse it. Every visible field is validated; a field hidden by show_when
// (on the submitted controlling value, else the stored one) is neither
// validated nor written. A stored value that doesn't read as its declared
// kind is left untouched while the operator leaves it as it is. Pure: no
// writes. takeaway lists the typed takeaway-overrides maps being written,
// for provenance after the commit.
func validatePluginSettings(ctx context.Context, catalogRepo *data.CatalogRepo, form map[string][]string, rows []data.PluginSettingRow, manifest *plugins.Manifest, isSecret, declaredSecret, declaredEndpoint func(string) bool, locale string) (writes []data.PluginSettingWrite, takeaway map[string]map[string]int, st settingsFormState, err error) {
	st = settingsFormState{form: form, errs: map[string]*fieldError{}}
	vis := newSettingVisibility(manifest, form, storedControlValues(rows))
	decimals := httpx.ActiveCurrency().Decimals
	add := func(row data.PluginSettingRow, valueJSON string) {
		if valueJSON == row.ValueJSON {
			return
		}
		writes = append(writes, data.PluginSettingWrite{Key: row.Key, Scope: row.Scope, ValueJSON: valueJSON, DeclaredSecret: declaredSecret(row.Key)})
	}
	jsonString := func(v string) string {
		b, _ := json.Marshal(v) // a string always marshals
		return string(b)
	}
	typedTakeaway := len(form["setting_takeaway_typed"]) > 0 && form["setting_takeaway_typed"][0] == "1"
	var taxCodes []data.TaxCodeView
	for _, row := range rows {
		key := row.Key
		decl := manifest.SettingDecl(key)
		if vis.skipped(key) {
			continue // hidden by its show_when or its tab: not validated, keeps its stored value
		}
		if typedTakeaway && isTaxRateOverridesKey(key) {
			if taxCodes == nil {
				if taxCodes, err = catalogRepo.ListTaxCodes(ctx); err != nil {
					return nil, nil, st, err
				}
			}
			current := map[string]int{}
			_ = json.Unmarshal([]byte(unwrapSettingValue(row.ValueJSON)), &current)
			parsed, bad := parseTaxOverrides(form, current, taxCodes)
			if len(bad) > 0 {
				st.takeawayBad = bad
				st.errs[key] = &fieldError{key: "plugins.settings.takeaway.invalid_rate"}
				continue
			}
			w, changed, encErr := taxOverridesWrite(row, parsed)
			if encErr != nil {
				return nil, nil, st, encErr
			}
			if changed {
				writes = append(writes, w)
				if takeaway == nil {
					takeaway = map[string]map[string]int{}
				}
				takeaway[key] = parsed
			}
			continue
		}
		kind := settingFieldKind(decl)
		if kind == plugins.SettingTypeBool {
			on, present := submittedBool(form, key)
			if !present {
				continue
			}
			if !on && readStoredField(kind, row.ValueJSON, decimals, locale).Invalid {
				continue // shown off with the stored-invalid note: left as it is
			}
			add(row, strconv.FormatBool(on))
			continue
		}
		// Only keys the plugin declared are writable — the form cannot
		// invent settings.
		vals, ok := form["setting_"+key]
		if !ok || len(vals) == 0 {
			continue
		}
		val := strings.TrimSpace(vals[0])
		isEndpoint := declaredEndpoint(key)
		required := decl != nil && decl.Required
		switch {
		case isSecret(key):
			// Secret fields aren't pre-filled, so a blank submission means
			// "keep the current value" rather than "clear it" — unless the
			// operator ticked "Remove saved key" (clear_setting_<key>,
			// ut-docs#2832), which clears it.
			clear := len(form["clear_setting_"+key]) > 0 && form["clear_setting_"+key][0] == "1"
			if val == "" {
				if required && (clear || strings.TrimSpace(unwrapSettingValue(row.ValueJSON)) == "") {
					st.errs[key] = requiredError()
				} else if clear {
					add(row, `""`)
				}
				continue
			}
			if isEndpoint && !plugins.ValidEndpointURL(val) {
				st.errs[key] = &fieldError{key: "plugins.settings.error.url"}
				continue
			}
			add(row, jsonString(val))
		case kind != "":
			sf := readStoredField(kind, row.ValueJSON, decimals, locale)
			if sf.Invalid && val == strings.TrimSpace(sf.Display) {
				continue // an invalid stored value left as it is is never rewritten
			}
			vj, fe := validateNumberField(decl, val, decimals, locale)
			if fe != nil {
				st.errs[key] = fe
				continue
			}
			add(row, vj)
		case decl != nil && decl.Type == plugins.SettingTypeChoice:
			// A submitted value must be one of the manifest's options, or
			// the value already stored (an older install's free-text value
			// is kept, never rewritten) (ut-docs#2832).
			if required && val == "" {
				st.errs[key] = requiredError()
				continue
			}
			// options_ask (ADR-0121 S5): the plugin supplies the entries, so
			// any value a plugin may answer with is storable.
			if !decl.ChoiceAllows(val) && val != strings.TrimSpace(unwrapSettingValue(row.ValueJSON)) && !(decl.OptionsAsk && plugins.AskedChoiceValueOK(val)) {
				st.errs[key] = &fieldError{key: "plugins.settings.error.choice"}
				continue
			}
			add(row, jsonString(val))
		case isEndpoint:
			// ADR-0121 §2 (ut-docs#3328): a non-blank value must be
			// http(s)://host[:port][/path]. Blank clears it.
			if required && val == "" {
				st.errs[key] = requiredError()
				continue
			}
			if val != "" && !plugins.ValidEndpointURL(val) {
				st.errs[key] = &fieldError{key: "plugins.settings.error.url"}
				continue
			}
			add(row, jsonString(val))
		default:
			textDecl := decl
			if !isTextKind(decl) {
				textDecl = nil // list/map keep today's raw text box, unchecked
			}
			vj, fe := validateTextField(textDecl, val, locale)
			if fe != nil {
				st.errs[key] = fe
				continue
			}
			add(row, vj)
		}
	}
	return writes, takeaway, st, nil
}

// statusWriter answers with code instead of the 200 a template render
// would send (a refused save's 422). Any other status the renderer sets
// (a 500 from a failed template) goes through unchanged.
type statusWriter struct {
	http.ResponseWriter
	code  int
	wrote bool
}

func (s *statusWriter) WriteHeader(code int) {
	if !s.wrote {
		s.wrote = true
		if code == http.StatusOK {
			code = s.code
		}
		s.ResponseWriter.WriteHeader(code)
	}
}

func (s *statusWriter) Write(b []byte) (int, error) {
	s.WriteHeader(s.code)
	return s.ResponseWriter.Write(b)
}

// pluginSettingsFormBlock is the {{ define }} name of the settings <form>
// inside plugin_settings.html: the page includes it, and an htmx save
// answers it alone (RenderBlock — one copy of the markup, no drift).
const pluginSettingsFormBlock = "plugin_settings_form"

// Generic plugin settings editor (docs: architecture/ai-plugin.md): any
// installed plugin whose manifest declares settings gets an edit form.
// This is the surface the AI plugin's endpoint/model settings use, and
// what payment-terminal plugins will use for sandbox toggles etc.
func registerPluginSettings(mux *http.ServeMux, d *common.Deps) {
	// A setting can feed a plugin's ".ask" answers (settings_get host fn) —
	// cached answers must be dropped or the till keeps charging the old rate
	// until an unrelated reload (ut-docs#222). The bump is wired into the
	// repo itself (ut-docs#1941) so every write through it — the form's one
	// batch save (SavePluginSettingsBatch, ut-docs#4157) included — fires it
	// structurally, instead of each call site remembering to.
	repo := data.NewPluginRepo(d.Db).OnSettingsChanged(func() { plugins.SharedBus(d.Db).BumpGeneration() })
	posRepo := data.NewPOSRepo(d.Db)
	catalogRepo := data.NewCatalogRepo(d.Db)

	// permissionView is the read half of the permission-management surface
	// (ut-docs#2240): the write half (POST /api/plugins/permissions/grant
	// and /revoke, internal/pages/plugin_api.go) already existed and is
	// already gated + audited; this page just gives an operator somewhere
	// to see and act on it, alongside a plugin's other settings.
	type permissionView struct {
		permissionBadge
		Granted bool
	}

	// pageData assembles the whole page's data; formOnly skips the
	// permissions section (an htmx save answers the form alone).
	pageData := func(r *http.Request, pluginID string, views []pluginSettingView, formOnly bool, extra map[string]any) map[string]any {
		out := map[string]any{
			"title":     httpx.T(httpx.RequestLocale(r), "page.title.plugin_settings"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"PluginID":  pluginID,
			"Settings":  views,
		}
		for k, v := range extra {
			out[k] = v
		}
		if formOnly {
			return out
		}
		// Display only, same standing as the settings list — a manifest
		// read failure here degrades to an empty permissions section rather
		// than failing the whole page; the write side (plugin_api.go's
		// grant/revoke handlers) does its own gating independently.
		perms, err := plugins.ListPluginPermissions(r.Context(), d.Db, pluginID)
		if err != nil {
			logging.L().Warnf("plugin settings: could not list permissions for %s (%v) — rendering with none", pluginID, err)
			perms = nil
		}
		permViews := make([]permissionView, 0, len(perms))
		for _, p := range perms {
			b := describePermission(p.Name)
			if b.SettingKeys != "" {
				// Show what granting unlocks — a manifest default included.
				b.Target, _ = plugins.SettingBoundTarget(r.Context(), d.Db, pluginID, p.Name)
			}
			permViews = append(permViews, permissionView{permissionBadge: b, Granted: p.Granted})
		}
		out["Permissions"] = permViews
		return out
	}

	mux.HandleFunc("GET /plugins/{id}/settings", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			http.Redirect(w, r, "/plugins", http.StatusSeeOther)
			return
		}
		pluginID := r.PathValue("id")
		// A plugin that isn't installed (a mistyped or shortened id) has no
		// settings page — rendering one said "no settings, no permissions",
		// which reads as a broken install (ut-docs#4135). A disabled plugin
		// is still installed and keeps its page.
		if _, installed, err := repo.GetInstalledPluginVersion(r.Context(), pluginID); err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "plugins.error.server", err)
			return
		} else if !installed {
			http.Redirect(w, r, "/plugins", http.StatusSeeOther)
			return
		}
		rows, err := repo.ListPluginSettings(r.Context(), pluginID)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "plugins.error.server", err)
			return
		}
		// Display only — safe to degrade to the heuristic if the manifest
		// can't be resolved right now, per secretSettingCheck's doc comment.
		isSecret, _, _, _ := secretSettingCheck(r.Context(), d, pluginID)
		manifest := settingsFormManifest(r.Context(), d, pluginID)
		// A setting core writes is never a field here (owner 2026-12-22).
		rows = withoutCoreOwnedSettings(r.Context(), d, pluginID, manifest, rows)
		views, err := buildPluginSettingViews(r.Context(), catalogRepo, pluginID, rows, manifest, isSecret, httpx.RequestLocale(r), settingsFormState{})
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "plugins.error.server", err)
			return
		}
		allowGuideLinks(views, guideLinksAllowed(r.Context(), d))
		tabs := groupSettingTabs(manifest, views, settingsFormState{}, storedControlValues(rows), httpx.RequestLocale(r))
		httpx.Render("ui/pages/plugin_settings.html", pageData(r, pluginID, views, false, map[string]any{"Tabs": tabs, "SecretCode": secretCodeRow(r, d, repo, pluginID), "Tests": settingsTestViews(manifest, pluginID, httpx.RequestLocale(r), ""), "changeNotice": changeNoticeBanner(d, r, pluginID)}))(w, r)
	})

	registerSettingsOptions(mux, d, repo)
	registerPluginSecretCode(mux, d, repo)
	registerSettingsTest(mux, d, repo)

	mux.HandleFunc("POST /api/plugins/{id}/settings", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		pluginID := r.PathValue("id")
		// Same guard as the page (ut-docs#4135): no saving, and no
		// plugin_settings_saved audit row, for a plugin that isn't installed.
		if _, installed, err := repo.GetInstalledPluginVersion(r.Context(), pluginID); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.server", "plugin_settings", err)
			return
		} else if !installed {
			common.LocalizedError(w, r, http.StatusNotFound, "plugins.install.error.not_found")
			return
		}
		_ = r.ParseForm()
		rows, err := repo.ListPluginSettings(r.Context(), pluginID)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.server", "plugin_settings", err)
			return
		}
		isSecret, declaredSecret, declaredEndpoint, resolved := secretSettingCheck(r.Context(), d, pluginID)
		if !resolved {
			// Fail closed (ADR-0082, ut-docs#1739 review blocker): an
			// unresolved manifest could be hiding a `type: "secret"`
			// declaration on a key the heuristic doesn't catch. Refuse the
			// whole save rather than risk writing a credential in plaintext
			// — secretSettingCheck already logged the underlying cause.
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.server", "plugin_settings",
				fmt.Errorf("plugin %s: manifest could not be resolved, refusing to save settings (ADR-0082)", pluginID))
			return
		}
		locale := httpx.ResolveLocale(w, r)
		manifest := settingsFormManifest(r.Context(), d, pluginID)
		htmx := httpx.IsFragmentSwap(w, r)
		// A setting core writes is neither validated nor saved from this form:
		// a hand-made post of its key is ignored like any key the form lacks.
		rows = withoutCoreOwnedSettings(r.Context(), d, pluginID, manifest, rows)
		// Validate the whole form BEFORE anything is written (ADR-0121 S2
		// "one save, one commit"): a refused field refuses the save, so a
		// sibling is never half-saved (ut-docs#190, #3328 review findings).
		writes, takeaway, st, err := validatePluginSettings(r.Context(), catalogRepo, r.Form, rows, manifest, isSecret, declaredSecret, declaredEndpoint, locale)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.server", "plugin_settings", err)
			return
		}
		if len(st.errs) > 0 {
			views, err := buildPluginSettingViews(r.Context(), catalogRepo, pluginID, rows, manifest, isSecret, locale, st)
			if err != nil {
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.server", "plugin_settings", err)
				return
			}
			allowGuideLinks(views, guideLinksAllowed(r.Context(), d))
			extra := map[string]any{"Refused": true, "Tabs": groupSettingTabs(manifest, views, st, storedControlValues(rows), locale),
				"Tests": markTestRefused(settingsTestViews(manifest, pluginID, locale, ""), r.Form.Get("ps_test"))}
			sw := &statusWriter{ResponseWriter: w, code: http.StatusUnprocessableEntity}
			if htmx {
				// The form is its own swap target (hx-target="this"); the
				// page's htmx:beforeSwap hook lets this 422 swap.
				httpx.RenderBlock("ui/pages/plugin_settings.html", pluginSettingsFormBlock, pageData(r, pluginID, views, true, extra))(sw, r)
				return
			}
			httpx.Render("ui/pages/plugin_settings.html", pageData(r, pluginID, views, false, extra))(sw, r)
			return
		}
		changedKeys, err := repo.SavePluginSettingsBatch(r.Context(), pluginID, writes)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.server", "plugin_settings", err)
			return
		}
		for _, row := range rows {
			if parsed, ok := takeaway[row.Key]; ok {
				emitTaxOverrideProvenance(row.ValueJSON, parsed)
			}
		}
		if changedKeys == nil {
			changedKeys = []string{}
		}
		if len(changedKeys) > 0 {
			// A new API key or provider changes what the plugin lists.
			sharedSettingsOptionsCache.dropPlugin(pluginID)
		}
		// ADR-0258: a provider key typed here is kept in the cloud too
		// (paid shop, or a free shop that opted in). Background; never logged.
		uploadTypedKeys(pluginID, writes, changedKeys)
		// Keys (never values) whose stored value changed, for the audit row:
		// a setting-bound grant moves with its setting (ut-docs#2899), so
		// which setting moved must be traceable.
		_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "plugin", pluginID, "plugin_settings_saved",
			map[string]any{"changed": len(changedKeys), "keys": changedKeys}, time.Now().UTC().Format(time.RFC3339), "")
		// ADR-0214 D3: a changed key the manifest marks notify_on_change
		// leaves a notice and an audit row (keys only, never a value).
		if nk := notifyKeysOf(manifest, changedKeys); len(nk) > 0 {
			pluginChangeNotifier{d: d}.SettingsChanged(r.Context(), pluginID, nk, "till", 0)
		}
		if !htmx {
			http.Redirect(w, r, "/plugins/"+url.PathEscape(pluginID)+"/settings", http.StatusSeeOther)
			return
		}
		// htmx: the form comes back drawn from what is now stored, with the
		// saved message inside it.
		rows, err = repo.ListPluginSettings(r.Context(), pluginID)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.server", "plugin_settings", err)
			return
		}
		rows = withoutCoreOwnedSettings(r.Context(), d, pluginID, manifest, rows)
		views, err := buildPluginSettingViews(r.Context(), catalogRepo, pluginID, rows, manifest, isSecret, locale, settingsFormState{})
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.server", "plugin_settings", err)
			return
		}
		allowGuideLinks(views, guideLinksAllowed(r.Context(), d))
		// A Test button was pressed and the save succeeded: the line asks on
		// load (a separate request). An unknown or record id is a plain save.
		run := ""
		if t := drawnSettingsTest(manifest, r.Form.Get("ps_test")); t != nil {
			run = t.ID
		}
		httpx.RenderBlock("ui/pages/plugin_settings.html", pluginSettingsFormBlock, pageData(r, pluginID, views, true, map[string]any{"Saved": true, "Changed": len(changedKeys), "Tabs": groupSettingTabs(manifest, views, settingsFormState{}, storedControlValues(rows), locale), "Tests": settingsTestViews(manifest, pluginID, locale, run)}))(w, r)
	})
}
