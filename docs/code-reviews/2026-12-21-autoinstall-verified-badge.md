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

## Fable review finding and fix
Finding (should-fix): the read-time Verified was inferred from install
history (the tax status record), not current trust. Every update rewrites
`trust_level` from the cached snapshot, so after a catalogue demotion an
update stores "untrusted" but the card still said Verified because the tax
record still named the plugin. The manager-override check also leaned on an
`audit_log` row.

Fix (read-time, snapshot first; no write, no migration):
- `cardTrustLevel` (`internal/pages/plugins_page.go`, replaces
  `autoInstalledTrustLevel`): with a cached catalogue snapshot, the two
  marketplace levels (`trusted`/`untrusted`) follow the snapshot's tier for
  the listing the till recorded installing the plugin from
  (`plugin_install_status`, looked up with the new listing-only
  `CatalogIndex.ByListing`, never the author+name guess), mapped by the
  installer's own `plugins.MarketplaceTrustLevel`. A demoted listing shows
  Unverified, including a store install stored "trusted" (what its next
  update stores). A listing missing from the snapshot, or a row whose last
  write was not a marketplace install (file import: no checksum, `file://`
  URL; `ManagedPluginRow.InstalledSHA256/InstalledFromURL`), keeps its stored
  level. The tax-history inference runs only when the till has no snapshot at
  all.
- An upgrade never overrides a manager's hand-set level (audited
  `plugin_trust_change`) and a lookup error keeps the stored level; a
  downgrade needs neither (a manager cannot set "trusted"). `system`,
  `verified` (manager) and `revoked` are never re-derived.
- Why not a persisted backfill: it would still need the same audit check at
  backfill time and freezes the label at that moment, so a later demotion
  without an update would again show Verified.
- Nit (base plugins / shop-type suggestion installed before the fix): covered
  by the same rule; with a snapshot rating the listing official they show
  Verified, exactly what a store install of that listing records.
- Residual: the manager-override still reads `audit_log`. Production code
  never deletes from it, but `UpdatePluginTrustLevel` writes the audit row
  outside the trust update (logged on failure); if that insert failed, an
  official listing would show Verified over a manager's "untrusted". Moving
  the audit into the same transaction is a separate change.

TDD (`internal/pages/autoinstall_trust_test.go`), red at 2211e04d6:
- `TestPluginsPage_DemotedListingShowsUnverifiedDespiteTaxAutoInstall` (red)
- `TestPluginsPage_SnapshotWithoutListingNeverInfersVerified` (red)
- `TestPluginsPage_DemotedStoreInstallShowsUnverified` (red)
- `TestPluginsPage_BasePluginFromOfficialListingShowsVerified` (red, the nit)
- `TestPluginsPage_SnapshotTierNeverOverridesManagerOrFileImport` (guard)

## Not done here
No device run in this session.
