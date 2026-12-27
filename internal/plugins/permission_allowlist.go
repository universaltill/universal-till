package plugins

import (
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// Manifest permission allow-list (ut-docs#3328, ADR-0121 §2). Until this,
// any string in Manifest.Permissions was persisted and shown to an operator
// for granting, even one no code ever checks. isKnownPermission accepts
// every shape core grants today plus the ADR-0121 §2 names, and nothing
// else. Adding a permission to core means adding it here.

// exactPermissions are the permissions matched as whole strings.
var exactPermissions = map[string]bool{
	// Checked by core today.
	"storage":                 true, // wasm_hostfns.go storage_get/storage_set
	"events:receive":          true, // ipc.go event delivery
	"payments:reconciliation": true, // ipc.go reconciliation payloads
	"tcp:*":                   true, // wasm_tcp.go public-only wildcard
	"devices:printer":         true, // data.PluginRepo.HasActivePrinterCapability

	// ADR-0121 §2. Runtime enforcement lands with the §3 build cards;
	// http:lan and http:stream are enforced (ut-docs#3156, wasm_egress.go
	// admitHTTPHop, wasm_httpstream.go).
	"http:lan":        true,
	"http:stream":     true,
	"db:own":          true,
	"blob:own":        true,
	"schedule":        true,
	"cloud:directive": true,
	"secret:write":    true,
	"ui:page":         true,

	// ADR-0270 §2 (ut-docs#8637): ★ review-gated, bare name: core uploads the
	// snapshots the signed cloud_records block declares. First-party
	// releases only (installGrantsPermission).
	CloudRecordsPermission: true,

	// ut-docs#3697 (ADR-0149 §3): share this plugin's records between the
	// shop's tills (records_forward, snapshot_set/get, the main till's
	// plugin.records.received.ask). Bare name, no wildcard form.
	"records:sync": true,

	// ut-docs#7108 (ADR-0149 §6): answer tips.suggest.ask, the payout form's
	// pre-fill. Bare name; the answer only suggests, core writes the ledger.
	"payout:suggest": true,

	// Owner 2026-12-16 (design temp/booking-customers-design-1217.md S1/S2,
	// wasm_customers.go): staff pick a customer in the plugin's forms
	// (core's customer field) and the plugin reads those customers' first
	// names (customers_names). Plain, not review-gated: no search, no
	// contact data, no list. Bare name.
	CustomersPickPermission: true,

	// ut-docs#6455 (ADR-0198 §3.1): a payment plugin's two broker
	// permissions, granted only by a manager. Exact names so the net: host
	// rule never sees "payment_broker" as a host, and no net: host or
	// wildcard grant implies either.
	BrokerNetPermission: true,
	TapDevicePermission: true,

	// ADR-0225 D2 / ADR-0229 D1: the hardware signing device behind the
	// device_call host function (wasm_signingdevice.go). Bare name: it names
	// no host and grants no egress. Only the active fiscal.sign.ask owner can
	// use it, and only while the shop's provider is hardware_tse.
	SigningDevicePermission: true,

	// ADR-0226 amendment 2026-12-03 (ut-docs#7296): the active signer reads
	// the cloud-account credential through fiscal_credential_get
	// (wasm_fiscalcred.go). Bare name: it names no host and grants no egress.
	FiscalCredentialPermission: true,

	// ADR-0140 (ut-docs#3862): ★ review-gated, read-only device identity —
	// wasm_device_info.go device_id_get / device_local_ips_get /
	// device_timezone_get. Bare: no wildcard or parameter form.
	"device-info": true,

	// ADR-0153 (ut-docs#2837): ★ ai.agent — the plugin sends till data to
	// an AI model, so every view_query also needs ai.send.<data class>
	// (wasm_views.go). ai.tool.provide / ai.tool.provide.write: the plugin
	// offers the assistant read / write tools (Decision 4). All three are
	// bare names.
	"ai.agent":              true,
	"ai.tool.provide":       true,
	"ai.tool.provide.write": true,

	// Grandfathered: dotted names published plugin repos declare
	// (ui.locale: Weblate language bundles com.universaltill.language-*,
	// tools/build_bundle.py; ut-plugin-theme*/themes ui.theme,
	// ut-plugin-faq ui.page, ut-plugin-integration-ai ai.configure,
	// ut-plugin-payment-* pos.tender). Core checks none of them, but refusing
	// them would stop those plugins installing and make an installed one's
	// settings page refuse writes (InstalledManifest parses the manifest).
	// New plugins use the names above instead.
	"ui.locale":    true,
	"ui.theme":     true,
	"ui.page":      true,
	"ai.configure": true,
	"pos.tender":   true,
}

var (
	// <entity>:read / <entity>:write (ut-docs#228, #2899): entity names are
	// plugin-defined (sales, inventory, items, tax_codes, fiscal_register_de,
	// the dynamic e+":write" in internal/pages/import_dispatch.go), so this
	// is a shape, not an enum.
	entityPermissionRe = regexp.MustCompile(`^[a-z][a-z0-9_]*:(read|write)$`)
	// Grandfathered legacy quota form, predates bare "storage" and is checked
	// nowhere — still declared by plugins/tax-tr and the signed marketplace
	// fixture; new plugins use storage / db:own / blob:own instead.
	legacyStorageQuotaRe = regexp.MustCompile(`^storage\.local\.\d+[KMG]B$`)
	// view:<class> (ADR-0121 §5): the permission names a class of core read
	// views — view:sales, view:inventory, view:audit, view:users (ADR-0149
	// §6), view:shop (ut-docs#4045), view:registers (ut-docs#7467) — not one view (sales.by_day.v1 goes in
	// views_used).
	viewPermissionRe = regexp.MustCompile(`^view:[a-z][a-z0-9_]*$`)
	// grantHostnameRe: a DNS name after normGrantHost (IDNA-mapped,
	// lower-cased) — LDH labels, '_' tolerated for LAN hosts, no wildcard,
	// scheme, path or port. An IP literal is accepted by netip instead.
	grantHostnameRe = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?)*$`)
)

// AI agent permission shapes (ADR-0153, ut-docs#2837).
const (
	// AIAgentPermission marks a plugin that sends till data to an AI model.
	AIAgentPermission = "ai.agent"
	// AISendPermissionPrefix + a data.AIDataClasses entry: "may be given to
	// the AI model". data.DataClassShop has no grant, so ai.send.shop is not
	// a permission.
	AISendPermissionPrefix = "ai.send."
	// AIToolsWritePermissionPrefix + an AIToolsWriteAreas entry: the agent
	// may propose changes in that area, each confirmed by the operator.
	AIToolsWritePermissionPrefix = "ai.tools.write:"
	AIToolProvidePermission      = "ai.tool.provide"
	AIToolProvideWritePermission = "ai.tool.provide.write"
)

// AIToolsWriteAreas is the closed set of ai.tools.write:<area> areas
// (ADR-0153 Decision 3). Fiscal records are never an AI write area.
var AIToolsWriteAreas = []string{"catalog", "stock", "settings", "plugins"}

// validGrantHost reports whether h can be the host of an exact net:/tcp:
// grant: an IP literal (bracketed IPv6 included) or a DNS name. net:* and
// tcp:* are handled by their callers. A host netGrantMatch/tcpGrantMatch
// could never match (a wildcard pattern, a URL, host:port, a path) is
// refused at parse so the badge an operator consents to is never one that
// grants nothing (independent review, ut-docs#3328).
func validGrantHost(h string) bool {
	n := normGrantHost(h)
	if n == "" {
		return false
	}
	if _, err := netip.ParseAddr(n); err == nil {
		return true
	}
	return grantHostnameRe.MatchString(n)
}

// isKnownPermission reports whether perm is a permission shape core
// recognises.
func isKnownPermission(perm string) bool {
	// net:@… / tcp:@… are setting-bound: valid iff well-formed.
	if _, bound, err := ParseSettingBoundPermission(perm); bound {
		return err == nil
	}
	// net:validation:<host> (ut-docs#3226, ADR-0121 amendment): a narrower
	// grant shape than plain net:<host>, checked before the generic net:
	// case below since both share the "net:" prefix.
	if _, isValidation, err := ParseValidationPermission(perm); isValidation {
		return err == nil
	}
	if exactPermissions[perm] {
		return true
	}
	switch {
	case strings.HasPrefix(perm, "net:"):
		// net:<host> exact grant, or net:* (public-only wildcard).
		host := strings.TrimPrefix(perm, "net:")
		return host == "*" || validGrantHost(host)
	case strings.HasPrefix(perm, "tcp:"):
		// tcp:<host>:<port>, read exactly as tcpGrantMatch reads it.
		host, port, ok := splitTCPGrantAddr(strings.TrimPrefix(perm, "tcp:"))
		return ok && validGrantHost(host) && port > 0 && port <= 65535
	case strings.HasPrefix(perm, "view:"):
		return viewPermissionRe.MatchString(perm)
	case strings.HasPrefix(perm, AISendPermissionPrefix):
		return slices.Contains(data.AIDataClasses, strings.TrimPrefix(perm, AISendPermissionPrefix))
	case strings.HasPrefix(perm, AIToolsWritePermissionPrefix):
		return slices.Contains(AIToolsWriteAreas, strings.TrimPrefix(perm, AIToolsWritePermissionPrefix))
	case strings.HasPrefix(perm, "ui:slot:"):
		// ui:slot:<slot> (ADR-0121 §7): the slot is one of the core content
		// slots, the same closed set an entry's `slot` field is checked
		// against (validateABI3Fields).
		return isContentSlot(strings.TrimPrefix(perm, "ui:slot:"))
	}
	return entityPermissionRe.MatchString(perm) || legacyStorageQuotaRe.MatchString(perm)
}

// validatePermissions refuses a manifest declaring a permission core does
// not recognise. Called by ParseManifest and, for the marketplace install
// path that never goes through ParseManifest, ManifestVerifier.VerifyManifest.
func validatePermissions(m *Manifest) error {
	if err := validateTapFields(m); err != nil {
		return err
	}
	if err := validateButtonFields(m); err != nil {
		return err
	}
	if err := validateProviderPermissions(m); err != nil {
		return err
	}
	for _, p := range m.Permissions {
		// net:{account} (ADR-0169): a channel plugin's one permission, bound
		// by the cloud channel host to the connection's verified account.
		// validateChannelFields pins it as the ONLY permission of a channel
		// plugin; on any other type it is not a permission at all.
		if p == ChannelAccountPermission && m.CanonicalType == ChannelType {
			continue
		}
		if !isKnownPermission(p) {
			return fmt.Errorf("manifest permission %q is not a recognized permission shape", p)
		}
	}
	return nil
}

// Payment broker permissions (ut-docs#6455, ADR-0198 §3.1).
const (
	// BrokerNetPermission lets a payment plugin call the till's payment
	// broker (payment_provider_call). It names no host and grants no egress.
	BrokerNetPermission = "net:payment_broker"
	// TapDevicePermission lets a payment plugin start the phone's tap sheet
	// (tap_to_pay_request).
	TapDevicePermission = "device:tap_to_pay"
)

// IsTapEntryConfig reports whether an entry's persisted config JSON declares
// `"tap": true` (the boolean; a string or number is not a declaration).
func IsTapEntryConfig(configJSON string) bool {
	if configJSON == "" {
		return false
	}
	var c map[string]any // exact key: encoding/json would match "TAP" to a tag
	if json.Unmarshal([]byte(configJSON), &c) != nil {
		return false
	}
	return c["tap"] == true
}

// A payment entry may declare how long its authorize call may wait for the
// customer on the card machine: config `"authorize_wait_seconds": <whole
// number>` (ut-docs#8740). A tip screen, a PIN and a customer looking for the
// card outlast the 30 s of the ordinary payment gate. The value is the
// plugin's own; core only bounds it: never below the ordinary gate, never above
// AuthorizeWaitMax, so a wedged plugin still ends.
const (
	AuthorizeWaitField = "authorize_wait_seconds"
	AuthorizeWaitMin   = paymentGateTimeout
	AuthorizeWaitMax   = 5 * time.Minute
)

// AuthorizeWaitFromConfig reads an entry's declared authorize wait, bounded.
// ok is false when the entry declares none (or not a positive whole number).
func AuthorizeWaitFromConfig(configJSON string) (time.Duration, bool) {
	if configJSON == "" {
		return 0, false
	}
	var c map[string]any // exact key, as IsTapEntryConfig
	if json.Unmarshal([]byte(configJSON), &c) != nil {
		return 0, false
	}
	f, isNum := c[AuthorizeWaitField].(float64)
	if !isNum || f < 1 || f != math.Trunc(f) {
		return 0, false
	}
	if f > AuthorizeWaitMax.Seconds() {
		return AuthorizeWaitMax, true
	}
	d := time.Duration(f) * time.Second
	if d < AuthorizeWaitMin {
		d = AuthorizeWaitMin
	}
	return d, true
}

// SameDayVoidField: config `"same_day_void": true` of a payment entry says that
// its plugin can cancel a whole card payment on the day it was taken. Core then
// sends a full refund on that day with `"void": true` (ut-docs#8965).
const SameDayVoidField = "same_day_void"

// SameDayVoidFromConfig reads that flag; anything but true is false.
func SameDayVoidFromConfig(configJSON string) bool {
	var c map[string]any // exact key, as IsTapEntryConfig
	if configJSON == "" || json.Unmarshal([]byte(configJSON), &c) != nil {
		return false
	}
	on, _ := c[SameDayVoidField].(bool)
	return on
}

// validateTapFields enforces the tap declaration rules: the broker
// permissions belong to payment plugins only, and an entry declaring
// tap: true must be a payment entry of a plugin declaring device:tap_to_pay.
func validateTapFields(m *Manifest) error {
	has := func(p string) bool { return slices.Contains(m.Permissions, p) }
	for _, p := range []string{BrokerNetPermission, TapDevicePermission} {
		if has(p) && m.CanonicalType != "payment" {
			return fmt.Errorf("manifest permission %q is only allowed on a plugin of canonical_type %q", p, "payment")
		}
	}
	for _, e := range m.Entries {
		v, declared := e.Config["tap"]
		if !declared {
			continue
		}
		if b, ok := v.(bool); !ok {
			return fmt.Errorf("manifest entry %q: config tap must be the boolean true or false", e.Key)
		} else if !b {
			continue
		}
		if e.Type != "payment" {
			return fmt.Errorf("manifest entry %q: tap is only allowed on a payment entry", e.Key)
		}
		if !has(TapDevicePermission) {
			return fmt.Errorf("manifest entry %q declares tap but the plugin lacks the %s permission", e.Key, TapDevicePermission)
		}
	}
	return nil
}

// KnownPermission reports whether perm is a permission shape core recognises
// (isKnownPermission), for the pages that describe a permission in words.
func KnownPermission(perm string) bool { return isKnownPermission(perm) }
