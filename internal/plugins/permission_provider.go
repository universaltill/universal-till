package plugins

// Provider-scoped network grants (ut-docs#7838, ADR-0226 amendment
// 2026-12-03). A manifest may carry
//
//	"provider_permissions": {"<provider key>": ["net:<host>", ...]}
//
// naming hosts the plugin may reach ONLY while the shop's selected signing
// provider (fiscal.ActiveProvider for the shop country) equals that key AND
// that provider's connection environment is sandbox
// (fiscal.signing_provider_env.<cc> == "sandbox"). Everything else admits
// nothing: an unknown key, another provider's key, provider none /
// hardware_tse / unset, environment production / unset.
//
// Storage reuses plugin_permissions: each entry is one row named
// provider:<key>:net:<host>, so the grant / revoke / prune flow and the
// grants page keep working unchanged. Such a row is NOT a net: permission:
// every reader goes through grantedPermissions, which drops the raw row and
// adds the plain net:<host> equivalent only while the condition holds — so
// egress (netGrantMatch), PluginNetworkNeeds (known-offline, status hosts,
// the Test button) and the event-deadline widening cannot disagree.
//
// Compat (ut-docs#3288): the field is omitempty and unknown to older cores.
// Go's decoder ignores it there, but an older core re-marshals its own
// struct to verify `signature`, so a SIGNED manifest carrying the field is
// only verifiable by a core that knows it: the marketplace must serve it
// only to such cores (min core version).

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
)

const providerPermPrefix = "provider:"

// providerSandboxHosts is the core-side allow-list of hosts a provider's
// provider_permissions may name: SANDBOX hosts only. A production host is
// never admitted here. Adding one needs an ADR-0226 amendment AND a
// production PosSystemId for the provider (owner decision 2026-12-03);
// until then Germany stays shadow/test only.
var providerSandboxHosts = map[string][]string{
	fiscal.ProviderFiskaltrust: {"possystem-api-sandbox.fiskaltrust.eu"}, // core-neutral:allow ADR-0226 sandbox host, provider-scoped (#7838)
}

// providerEnvSandbox is the only connection environment in which provider
// grants count.
const providerEnvSandbox = "sandbox"

func providerHostAllowed(key, host string) bool {
	for _, h := range providerSandboxHosts[key] {
		if normGrantHost(h) == normGrantHost(host) {
			return true
		}
	}
	return false
}

// providerPlainHost extracts the host of a plain net:<exact public hostname>
// entry. Wildcards, {account}, @setting, validation:, ports, paths and IP
// literals are all refused.
func providerPlainHost(entry string) (string, bool) {
	if !strings.HasPrefix(entry, "net:") {
		return "", false
	}
	h := strings.TrimSuffix(strings.TrimPrefix(entry, "net:"), ".")
	if h == "" || strings.ContainsAny(h, "*:@{}/[] \t") {
		return "", false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return "", false
	}
	n := normGrantHost(h)
	if !strings.Contains(n, ".") || !grantHostnameRe.MatchString(n) {
		return "", false
	}
	return n, true
}

// validateProviderPermissions refuses a manifest whose provider_permissions
// is malformed or names anything but an allow-listed sandbox host of a known
// provider. Called by validatePermissions, so ParseManifest and
// ManifestVerifier.VerifyManifest both run it.
func validateProviderPermissions(m *Manifest) error {
	for key, entries := range m.ProviderPermissions {
		if _, known := providerSandboxHosts[key]; !known {
			return fmt.Errorf("manifest provider_permissions: unknown provider %q", key)
		}
		for _, e := range entries {
			h, ok := providerPlainHost(e)
			if !ok {
				return fmt.Errorf("manifest provider_permissions[%q]: %q is not a plain net:<public hostname> entry", key, e)
			}
			if !providerHostAllowed(key, h) {
				return fmt.Errorf("manifest provider_permissions[%q]: host %q is not an allowed sandbox host for this provider (production hosts need an ADR amendment)", key, h)
			}
			// The same host as a plain net: permission would be an
			// unconditional grant and defeat the provider scoping.
			for _, p := range m.Permissions {
				if ph, isPlain := providerPlainHost(p); isPlain && ph == h {
					return fmt.Errorf("manifest provider_permissions[%q]: host %q is also a plain permission %q; name it in one place only", key, h, p)
				}
			}
		}
	}
	return nil
}

// providerPermissionRow is the stored permission name for one entry.
func providerPermissionRow(key, host string) string {
	return providerPermPrefix + key + ":net:" + normGrantHost(host)
}

// ProviderPermissionRows are the plugin_permissions names of the manifest's
// provider_permissions, sorted, de-duplicated.
func (m *Manifest) ProviderPermissionRows() []string {
	seen := map[string]bool{}
	var out []string
	for key, entries := range m.ProviderPermissions {
		for _, e := range entries {
			h, ok := providerPlainHost(e)
			if !ok {
				continue
			}
			r := providerPermissionRow(key, h)
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	sort.Strings(out)
	return out
}

// declaredPermissionRows is every plugin_permissions row the manifest
// declares: permissions plus the provider rows.
func (m *Manifest) declaredPermissionRows() []string {
	rows := m.ProviderPermissionRows()
	if len(rows) == 0 {
		return m.Permissions
	}
	return append(append([]string{}, m.Permissions...), rows...)
}

// splitProviderRow parses a stored provider:<key>:net:<host> row.
func splitProviderRow(perm string) (key, host string, ok bool) {
	rest, found := strings.CutPrefix(perm, providerPermPrefix)
	if !found {
		return "", "", false
	}
	key, entry, found := strings.Cut(rest, ":net:")
	if !found || key == "" {
		return "", "", false
	}
	h, ok := providerPlainHost("net:" + entry)
	if !ok {
		return "", "", false
	}
	return key, h, true
}

// isProviderPermissionRow reports whether perm is a well-formed stored row
// for a known provider and one of its allow-listed sandbox hosts.
func isProviderPermissionRow(perm string) bool {
	key, host, ok := splitProviderRow(perm)
	return ok && providerHostAllowed(key, host)
}

// IsProviderPermission is the exported form for the grants UI.
func IsProviderPermission(perm string) bool { return isProviderPermissionRow(perm) }

// activeSandboxProvider returns the selected provider key when (and only
// when) the shop's connection environment for it is sandbox; "" otherwise,
// including on any read error (fail closed). The country is the shop's
// store country, as for fiscal_credential_get.
func activeSandboxProvider(ctx context.Context, db *sql.DB) string {
	settings := data.NewSettingsRepo(db)
	country, _, err := settings.Get(ctx, data.StoreCountrySettingsKey)
	if err != nil {
		return ""
	}
	country = strings.TrimSpace(country)
	if country == "" {
		return ""
	}
	active, err := fiscal.ActiveProvider(ctx, settings, country)
	if err != nil || active == fiscal.ProviderNone || active == fiscal.ProviderHardware {
		return ""
	}
	env, ok, err := settings.Get(ctx, fiscal.SigningProviderEnvKey(country))
	if err != nil || !ok || strings.TrimSpace(env) != providerEnvSandbox {
		return ""
	}
	return active
}

// expandGrantedPermissions turns the granted rows into the permission list
// readers match against: provider rows are removed, and each one that holds
// RIGHT NOW (key == active provider in sandbox, host still on the allow-list)
// contributes its plain net:<host>.
func expandGrantedPermissions(ctx context.Context, db *sql.DB, granted []string) []string {
	out := make([]string, 0, len(granted))
	var provRows []string
	for _, p := range granted {
		if strings.HasPrefix(p, providerPermPrefix) {
			provRows = append(provRows, p)
			continue
		}
		out = append(out, p)
	}
	if len(provRows) == 0 {
		return out
	}
	active := activeSandboxProvider(ctx, db)
	if active == "" {
		return out
	}
	for _, p := range provRows {
		key, host, ok := splitProviderRow(p)
		if ok && key == active && providerHostAllowed(key, host) {
			out = append(out, "net:"+host)
		}
	}
	return out
}
