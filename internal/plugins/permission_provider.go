package plugins

// Provider-scoped network grants (ut-docs#7838, ADR-0226 amendment
// 2026-12-03). A manifest may carry
//
//	"provider_permissions": {"<provider key>": ["net:<host>", ...]}
//
// naming hosts the plugin may reach ONLY while the shop's selected signing
// provider (fiscal.ActiveProvider for the shop country) equals that key AND
// that provider's connection environment (fiscal.signing_provider_env.<cc>) is
// the one the host belongs to. A production host also needs the shop's switch
// for real signing and a shop known not to be a test shop
// (fiscal.RealSalesAllowed, ADR-0226 amendment 2026-12-26, ut-docs#8920).
// Everything else admits nothing: an unknown key, another provider's key,
// provider none / hardware_tse / unset, environment unset.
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

// providerHosts is the core-side allow-list of hosts a provider's
// provider_permissions may name, by the connection environment each belongs
// to. Another host needs an ADR-0226 amendment. ut-cloud's pkg/manifest keeps
// the same list.
var providerHosts = map[string]map[string][]string{
	fiscal.ProviderFiskaltrust: { // core-neutral:allow ADR-0226 hosts, provider-scoped (#7838, #8920)
		fiscal.CloudEnvSandbox:    {"possystem-api-sandbox.fiskaltrust.eu"}, // core-neutral:allow ADR-0226 sandbox host (#7838)
		fiscal.CloudEnvProduction: {"possystem-api.fiskaltrust.eu"},         // core-neutral:allow ADR-0226 production host (#8920)
	},
}

// providerHostEnv is the environment host belongs to for provider key; ok is
// false when the list does not name it.
func providerHostEnv(key, host string) (env string, ok bool) {
	for env, hosts := range providerHosts[key] {
		for _, h := range hosts {
			if normGrantHost(h) == normGrantHost(host) {
				return env, true
			}
		}
	}
	return "", false
}

func providerHostAllowed(key, host string) bool {
	_, ok := providerHostEnv(key, host)
	return ok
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
// is malformed or names anything but an allow-listed host of a known
// provider. Called by validatePermissions, so ParseManifest and
// ManifestVerifier.VerifyManifest both run it.
func validateProviderPermissions(m *Manifest) error {
	for key, entries := range m.ProviderPermissions {
		if _, known := providerHosts[key]; !known {
			return fmt.Errorf("manifest provider_permissions: unknown provider %q", key)
		}
		for _, e := range entries {
			h, ok := providerPlainHost(e)
			if !ok {
				return fmt.Errorf("manifest provider_permissions[%q]: %q is not a plain net:<public hostname> entry", key, e)
			}
			if !providerHostAllowed(key, h) {
				return fmt.Errorf("manifest provider_permissions[%q]: host %q is not an allowed host for this provider (another host needs an ADR amendment)", key, h)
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
// for a known provider and one of its allow-listed hosts.
func isProviderPermissionRow(perm string) bool {
	_, ok := ProviderPermissionEnv(perm)
	return ok
}

// ProviderPermissionEnv is the environment of the host such a row names, for
// the grants UI; ok is false for any other permission.
func ProviderPermissionEnv(perm string) (env string, ok bool) {
	key, host, ok := splitProviderRow(perm)
	if !ok {
		return "", false
	}
	return providerHostEnv(key, host)
}

// activeProviderEnv returns the selected provider key and the environment whose
// hosts count right now; "" when none do, including on any read error (fail
// closed). Production needs RealSalesAllowed. The country is the shop's store
// country, as for fiscal_credential_get. Read at every use, never cached.
func activeProviderEnv(ctx context.Context, db *sql.DB) (key, env string) {
	settings := data.NewSettingsRepo(db)
	country, _, err := settings.Get(ctx, data.StoreCountrySettingsKey)
	if err != nil {
		return "", ""
	}
	country = strings.TrimSpace(country)
	if country == "" {
		return "", ""
	}
	active, err := fiscal.ActiveProvider(ctx, settings, country)
	if err != nil || active == fiscal.ProviderNone || active == fiscal.ProviderHardware {
		return "", ""
	}
	env, ok, err := settings.Get(ctx, fiscal.SigningProviderEnvKey(country))
	if err != nil || !ok {
		return "", ""
	}
	switch env = strings.TrimSpace(env); env {
	case fiscal.CloudEnvSandbox:
		return active, env
	case fiscal.CloudEnvProduction:
		if !fiscal.SupportsSigningProviderChoice(country) {
			return "", ""
		}
		if ok, err := fiscal.RealSalesAllowed(ctx, settings, country); err != nil || !ok {
			return "", ""
		}
		return active, env
	}
	return "", ""
}

// expandGrantedPermissions turns the granted rows into the permission list
// readers match against: provider rows are removed, and each one that holds
// RIGHT NOW (key == active provider, host on the list for its environment)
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
	active, env := activeProviderEnv(ctx, db)
	if active == "" {
		return out
	}
	for _, p := range provRows {
		key, host, ok := splitProviderRow(p)
		if !ok || key != active {
			continue
		}
		if hostEnv, known := providerHostEnv(key, host); known && hostEnv == env {
			out = append(out, "net:"+host)
		}
	}
	return out
}
