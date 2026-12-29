package pages

import (
	"slices"
	"strings"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/plugins"
)

// permissionBadge is how a manifest permission is shown to an operator
// (plugin store card, plugin settings page). A setting-bound grant
// (net:@setting:<urlKey>, tcp:@setting:<hostKey>:<portKey>, ut-docs#2899)
// is rendered in words — "connects only to the address saved in: <keys>" —
// because it is the one permission whose reach an operator decides later,
// by editing those settings. Name stays the raw string: grant/revoke act on
// it, and it is shown as a hint.
type permissionBadge struct {
	Name        string
	SettingKeys string // "okc.host, okc.port"; "" = not setting-bound
	// Target is the address a setting-bound grant currently unlocks
	// ("127.0.0.1:4711", "erp.lan"); "" = not set. Filled only where the
	// till's own settings are at hand (the plugin settings page), never on
	// a store card for a plugin that is not installed.
	Target string
	// DescKey is the i18n key of a plain-language description of what the
	// permission lets the plugin do, rendered as visible text (never only a
	// tooltip — touchscreen till). Set for every permission core recognises
	// (owner 2026-12-22); "" only for a setting-bound grant (SettingKeys says
	// it) and for a string core does not recognise.
	DescKey string
	// Locked: the on-reader app needs this grant to take cards, so the
	// page offers no Revoke (and POST permissions/revoke refuses it).
	Locked bool
}

// permissionDescKeys maps the ADR-0121 §2 exact names — and view:users
// (ADR-0149 §6) and view:shop (ut-docs#4045), whose consent lines name
// what they never read — to their description.
var permissionDescKeys = map[string]string{
	"http:lan":        "plugins.permissions.desc.http_lan",
	"http:stream":     "plugins.permissions.desc.http_stream",
	"db:own":          "plugins.permissions.desc.db_own",
	"blob:own":        "plugins.permissions.desc.blob_own",
	"ui:page":         "plugins.permissions.desc.ui_page",
	"schedule":        "plugins.permissions.desc.schedule",
	"cloud:directive": "plugins.permissions.desc.cloud_directive",
	// Legal review F3 (ut-docs#8637): what cloud:records sends, and when.
	"secret:write":   "plugins.permissions.desc.secret_write",
	"records:sync":   "plugins.permissions.desc.records_sync",   // ut-docs#3697
	"payout:suggest": "plugins.permissions.desc.payout_suggest", // ut-docs#7108
	"device-info":    "plugins.permissions.desc.device_info",    // ADR-0140
	// Owner 2026-12-16: the customer field and customers_names.
	"customers:pick": "plugins.permissions.desc.customers_pick",
	// ADR-0149 §6 (ut-docs#3976): the staff list says what it never reads.
	"view:users": "plugins.permissions.desc.view_users",
	// ut-docs#4045: the non-★ shop facts class (shop.context.v2) says it
	// never reads sales, staff or customers.
	"view:shop": "plugins.permissions.desc.view_shop",
	// ut-docs#7467: the shop's tills and where they stand.
	"view:registers": "plugins.permissions.desc.view_registers",
	// ADR-0153 (ut-docs#2837): the AI agent permissions. Each ai.send.<class>
	// says which data the AI model is given; the six classes are
	// data.AIDataClasses (TestDescribePermission_AIAgentDescKeys pins them).
	"ai.agent":              "plugins.permissions.desc.ai_agent",
	"ai.send.sales":         "plugins.permissions.desc.ai_send_sales",
	"ai.send.catalog":       "plugins.permissions.desc.ai_send_catalog",
	"ai.send.stock":         "plugins.permissions.desc.ai_send_stock",
	"ai.send.customers":     "plugins.permissions.desc.ai_send_customers",
	"ai.send.staff":         "plugins.permissions.desc.ai_send_staff",
	"ai.send.till_health":   "plugins.permissions.desc.ai_send_till_health",
	"ai.tool.provide":       "plugins.permissions.desc.ai_tool_provide",
	"ai.tool.provide.write": "plugins.permissions.desc.ai_tool_provide_write",
	// Owner 2026-12-22: no permission is shown as a raw name only. The rest
	// of the exact allow-list (TestDescribePermission_EveryKnownPermissionHasPlainWords).
	"storage":                          "plugins.permissions.desc.storage",
	"events:receive":                   "plugins.permissions.desc.events_receive",
	"payments:reconciliation":          "plugins.permissions.desc.payments_reconciliation",
	"devices:printer":                  "plugins.permissions.desc.devices_printer",
	"tcp:*":                            "plugins.permissions.desc.tcp_any",
	"net:*":                            "plugins.permissions.desc.net_any",
	plugins.BrokerNetPermission:        "plugins.permissions.desc.net_payment_broker",
	plugins.TapDevicePermission:        "plugins.permissions.desc.device_tap_to_pay",
	plugins.SigningDevicePermission:    "plugins.permissions.desc.device_signing",
	plugins.FiscalCredentialPermission: "plugins.permissions.desc.fiscal_credential",
	plugins.CloudRecordsPermission:     "plugins.permissions.desc.cloud_records",
	plugins.ChannelAccountPermission:   "plugins.permissions.desc.net_account",
	// Grandfathered dotted names (permission_allowlist.go).
	"pos.tender":   "plugins.permissions.desc.pos_tender",
	"ui.locale":    "plugins.permissions.desc.ui_locale",
	"ui.theme":     "plugins.permissions.desc.ui_theme",
	"ui.page":      "plugins.permissions.desc.ui_page",
	"ai.configure": "plugins.permissions.desc.ai_configure",
}

// permissionDescKey is the DescKey for name: an exact ADR-0121 §2 or
// ADR-0153 name, or the parameterised view:<name> / ui:slot:<slot> /
// ai.tools.write:<area> / net:validation:<host>
// (the raw name, shown next to the description, carries the parameter).
func permissionDescKey(name string) string {
	if k, ok := permissionDescKeys[name]; ok {
		return k
	}
	switch {
	case strings.HasPrefix(name, "view:") && len(name) > len("view:"):
		return "plugins.permissions.desc.view"
	case strings.HasPrefix(name, "ui:slot:") && len(name) > len("ui:slot:"):
		return "plugins.permissions.desc.ui_slot"
	case strings.HasPrefix(name, plugins.AIToolsWritePermissionPrefix) &&
		slices.Contains(plugins.AIToolsWriteAreas, strings.TrimPrefix(name, plugins.AIToolsWritePermissionPrefix)):
		// ADR-0153 Decision 3: one line for every area; the raw name shows it.
		return "plugins.permissions.desc.ai_tools_write"
	}
	// net:validation:<host> (ut-docs#3226) allows plain, unencrypted HTTP to
	// that host — a different risk from the https-only net:<host> it looks
	// like, so it says so in words (ut-docs#3515). Only a well-formed grant:
	// a malformed one is refused at install and never shown as granted.
	if _, isValidation, err := plugins.ParseValidationPermission(name); isValidation && err == nil {
		return "plugins.permissions.desc.net_validation"
	}
	// provider:<key>:net:<host> (ut-docs#7838): counts only while that signing
	// provider is selected and in the environment of that host; it says so in
	// words. A live host has a text of its own (ut-docs#8920).
	switch env, ok := plugins.ProviderPermissionEnv(name); {
	case ok && env == fiscal.CloudEnvSandbox:
		return "plugins.permissions.desc.provider_sandbox"
	case ok:
		return "plugins.permissions.desc.provider_live"
	}
	// The remaining shapes carry their parameter in the raw name shown next
	// to the line. Only a well-formed grant earns one; a setting-bound grant
	// (net:@setting:...) has its own wording (permissionBadge.SettingKeys).
	if _, bound, _ := plugins.ParseSettingBoundPermission(name); bound || !plugins.KnownPermission(name) {
		return ""
	}
	switch {
	case strings.HasPrefix(name, "net:"):
		return "plugins.permissions.desc.net_host"
	case strings.HasPrefix(name, "tcp:"):
		return "plugins.permissions.desc.tcp_host"
	case strings.HasPrefix(name, "storage.local."):
		return "plugins.permissions.desc.storage_quota"
	case strings.HasSuffix(name, ":read"):
		return "plugins.permissions.desc.entity_read"
	case strings.HasSuffix(name, ":write"):
		return "plugins.permissions.desc.entity_write"
	}
	return ""
}

func describePermission(name string) permissionBadge {
	b := permissionBadge{Name: name, DescKey: permissionDescKey(name)}
	b.Locked = buildinfo.OnReaderApp() && (name == plugins.TapDevicePermission || name == plugins.BrokerNetPermission)
	if keys, bound, err := plugins.ParseSettingBoundPermission(name); bound && err == nil {
		b.SettingKeys = strings.Join(keys, ", ")
	}
	return b
}

// PermissionBadges is the store card's view of Permissions.
func (s storeItem) PermissionBadges() []permissionBadge {
	out := make([]permissionBadge, 0, len(s.Permissions))
	for _, p := range s.Permissions {
		out = append(out, describePermission(p))
	}
	return out
}

// PermissionDescriptions is the subset of PermissionBadges that carry a
// plain-language description, listed as visible text under the badges.
func (s storeItem) PermissionDescriptions() []permissionBadge {
	var out []permissionBadge
	for _, b := range s.PermissionBadges() {
		if b.DescKey != "" {
			out = append(out, b)
		}
	}
	return out
}
