# Review: auto-installed first-party plugins show Verified (2026-12-21)

## Found
Plugin test run 2026-12-20 on a Pi 5 (0.44.0, GB shop): Settings > Plugins
showed `com.universaltill.tax-uk` 1.4.0, installed automatically at setup
(ADR-0172), as "Unverified", while hand-installed first-party plugins showed
"Verified". The log shows its manifest signature was verified, and the public
catalogue lists it with `trustLevel: official`. The same log shows
`[RefreshPendingUpdates] ... no catalog snapshot available` right after the
install.

## Cause
The card label comes from `plugins.trust_level` (`installedTrustKeys`,
`internal/pages/plugins_page.go`). The installer records it from the listing's
catalogue tier (`marketplaceTrustTier`), and `cloudInstallPluginVersionWith`
read that tier only from the cached catalogue snapshot
(`listingCatalogTier`). A till on its first setup has no snapshot yet, so the
tier was "" and the install recorded "untrusted". The store install reads the
same function, but by then the store page has cached a snapshot. The setup
base-plugin path, its retry queue and the shop-type suggestion had the same
gap.

## Change
- `cloudInstallPluginVersionTiered` / `cloudInstallListingVersion`: callers
  that just fetched the listing pass its tier (`installTrustTier`: the fresh
  listing's tier, else the cached snapshot's). The tax auto-install, base
  plugins and the shop-type suggestion use it. The mapping is unchanged: only
  official/verified/trusted/approved become "trusted"; empty or unknown stays
  "untrusted".
- Existing tills: `autoInstalledTrustLevel` shows "trusted" at read time only
  for the plugin the tax auto-install recorded as installed, stored as
  "untrusted", with the first-party id prefix, and with no manager trust
  change in the audit log (`PluginRepo.PluginTrustSetByHand`). That path
  installs only an `official` listing whose Ed25519-verified manifest id is
  first-party (ADR-0172 §2.2/§2.4, ADR-0158), which is what a store install
  records as "trusted". A lookup error keeps the stored level. Nothing is
  written; no migration.

## Trust
No label is upgraded without a first-party/official signal from the
catalogue (the same source the store install uses) or, for the read-time
case, the auto-install's own preconditions. Signature verification is
unchanged and the label stays display-only (permissions are separate).

## TDD
`internal/pages/autoinstall_trust_test.go`, red at bbd0d7af3, green after:
- `TestSetupGBJoin_AutoInstalledTaxPluginIsVerified` (red)
- `TestResolveAndInstallBasePlugin_OfficialListingIsVerified` (red)
- `TestPluginsPage_AutoInstalledTaxPluginOnExistingTillShowsVerified` (red)
- `TestResolveAndInstallBasePlugin_UntieredListingStaysUnverified` (guard)
- `TestPluginsPage_ManagerSetTrustOnAutoInstalledTaxPluginWins` (guard)

## Not done here
No independent reviewer agent and no device run in this session.
