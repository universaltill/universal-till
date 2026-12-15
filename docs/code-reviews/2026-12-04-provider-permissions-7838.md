# Review: provider-scoped sandbox grants, manifest field `provider_permissions` (ut-docs#7838, epic #7812)

Date: 2026-12-04. Branch: `feat/7838-provider-permissions` (+ ut-cloud and
ut-plugin-tax-de branches of the same name, ut-docs
`docs/7838-provider-permissions`). Author: Sonnet 5.5 (Dev). Combined Tester +
Reviewer: Fable 5.2, a separate agent with fresh context (security-relevant
change, so the Fable route of MODEL-ROUTING). Verdict: **approve after
fixes**. No blocker is left; one open product question is reported on the card.

Germany stays shadow/test only. Nothing here is a compliance claim. The real
fiskaltrust sandbox was not called by any test.

Pre-flight: till user-visible behaviour: one new line under a permission row
on the plugin settings page; help `web/help/en/cloud-signing-connect.md`
updated; docs-shots: n/a (no help screenshot shows the permissions table of a
plugin with this row; the row was looked at in a running till, see below).
`reference/`: ut-docs `reference/plugin-manifest.md` updated (ut-docs PR of
the same card). README: n/a. Amended ADR: ADR-0226 gets a dated amendment
(ut-docs PR); index unchanged. New `en.json` key:
`plugins.permissions.desc.provider_sandbox`, with `en.meta.json` (English
only). Manifest field mirrors: ut-cloud `pkg/manifest` and
`signing.CanonicalManifest` (field directly after `permissions`;
`TestCanonicalManifestMirrorsPOS` green against this branch). Host functions:
n/a. Review record: this file.

## What shipped

- `Manifest.ProviderPermissions` (`provider_permissions`, `omitempty`):
  `{"<provider key>": ["net:<sandbox host>"]}`.
- `internal/plugins/permission_provider.go`: validation (called from
  `validatePermissions`, so `ParseManifest` and
  `ManifestVerifier.VerifyManifest` both run it), the per-provider sandbox
  allow-list (fiskaltrust: `possystem-api-sandbox.fiskaltrust.eu` only), the
  stored row form `provider:<key>:net:<host>`, and `expandGrantedPermissions`.
- `grantedPermissions` resolves provider rows at every read: a row counts as
  `net:<host>` only while the shop's provider (store country) equals the key
  AND `fiscal.signing_provider_env.<cc>` is exactly `sandbox`. Any read error,
  provider none / hardware / unknown, any other environment: nothing.
  Egress (`netGrantMatch`), `PluginNetworkNeeds` and `pluginHasNetPermission`
  all go through it.
- `PersistManifest` inserts and prunes the rows; `GrantDeclaredPermissions`
  grants them on first declaration like a `net:` permission.
- The plugin settings page shows a plain-language line under the row.

## Findings

| # | Sev | Finding | Status |
|---|---|---|---|
| C1 | Medium | A manifest could name the sandbox host under `provider_permissions` AND as a plain `net:` permission. The plain grant is unconditional, so the provider scoping was silently defeated. | Fixed, test first (`TestProviderPermissions_HostAlsoOnPlainListRefused` failed with "got <nil>", passes now): validation refuses it. ut-cloud's lint refuses it too. |
| C2 | Medium | Compatibility wording. The Dev notes said the marketplace "must serve it only to cores that know it". Checked: nothing does. An old till (v0.36.9) refuses the signed manifest ("manifest signature verification failed; manifest content signature verification failed") in the installer's scratch directory and keeps the installed version. | Fixed in docs and in the plugin (`min_pos_version` 0.36.10, ut-cloud upload rule). Safe on the till. Open question on the card: whether the catalogue should also withhold such a release from older tills. |
| C3 | Low | The help topic quoted a label the page does not show. | Fixed: describes the line without quoting it. |
| C4 | Low | `w.hasNet` (event-deadline widening) is computed at `Sync`, so for a plugin whose ONLY network permission is a provider row the wider deadline appears at the next plugin sync after the provider is selected. Not a security matter (it only shortens the time allowed), and tax-de also holds a plain `net:` grant, so it is not affected. | Accepted; line added to epic #7812's follow-up list in the final report. |
| C5 | Low | The allow-list lives in two repos (core and ut-cloud) with no mirror test. | Accepted for one host; follow-up line in the final report. |
| C6 | Info | A second plugin may declare the same field. It gets the same sandbox host under the same condition, which is less than a plain `net:` grant any signed plugin may already declare. | Accepted. |
| C7 | Info | Reading provider rows costs up to three settings reads per permission read, only for a plugin that has such rows. | Accepted (local SQLite, not per item). |
| C8 | Info | Pre-existing, not from this change: at 1280 px the permissions table's action column extends past the card edge. | Not changed here. |

Recurring-bug checks: no file write without `os.MkdirAll`, no cwd-relative
path (the change writes no file). No secret, no shop name in tests. No raw
SQL outside `internal/data` (`guard-data-access.sh` passes).

No change for plugins without the field: `declaredPermissionRows` returns
`m.Permissions` itself, `expandGrantedPermissions` returns the same list with
no settings read, and the manifest marshals byte-identically (tested).

## Adversarial checks (Tester)

| Case | Result |
|---|---|
| Provider key with other case or spaces in the manifest | refused ("unknown provider") |
| Shop setting `Fiskaltrust` (wrong case) | admits nothing (e2e step G) |
| Environment `Sandbox`, empty, `production` | admits nothing (e2e steps C, D, E) |
| Host with trailing dot or upper case | normalised to the allow-listed host; row stored normalised |
| Host with port, IP literal, wildcard, `tcp:`, `@setting`, `{account}`, `validation:` | refused |
| Production host, alone or next to the sandbox host | refused |
| Same host also on the plain list | refused (C1) |
| Stored row for a host no longer on the allow-list | never applies (re-checked at read) |
| Provider switched away mid-session, no restart, no sync | grant gone at the next call, zero requests reach the host (e2e step B) |
| Row revoked by the operator, then granted again | refused, then works again without a restart (e2e steps H, I) |
| Settings read error | fails closed (code read; `activeSandboxProvider` returns "") |
| First-declaration grant | grants the provider row and the plain permissions, nothing else; a revoke survives an update |
| Sideload import | rows inserted ungranted |
| Uninstall, prune on update | rows removed (running till: 0 rows left after uninstall; unit test for prune) |
| Install paths | marketplace installer and sideload importer both run `VerifyManifest`; the bundled loader runs `ParseManifest`; all reach `validatePermissions` |

## TDD re-verification

- C1: test written first, seen failing, fixed, green.
- Mutation check of the Dev's core claim, in this worktree, reverted in the
  same step: with the provider comparison in `expandGrantedPermissions`
  forced true, and separately with the sandbox comparison removed, the
  `TestProviderGrant_*` tests fail; restored, they pass. See the final report
  for the exact output.

## Gate

Run once, after the fixes (log: `temp/fast-1204/e2e/core-gate.log`):
`gofmt -l internal/ cmd/` (empty), `go vet ./...`,
`go test -p 1 -count=1 -timeout 40m` for `internal/plugins`, `internal/pages`,
`internal/data`, `internal/fiscal`, and the guards `guard-data-access`,
`guard-i18n`, `guard-help-topics`, `guard-core-neutral`,
`guard-compliance-claims`, `guard-i18n-meta`, `guard-fixed-dates`. Results are
in the final report of the card.

## End to end

1. In process (`internal/plugins`, external test, not committed because it
   needs a signed bundle and a running stand-in): the tax-de 0.16.0 bundle,
   signed by the ut-cloud signer with a throwaway key, is installed through
   the real `Importer` + `ManifestVerifier`; the real `WasmRuntime` and
   permission gate run; only DNS and the final dial are routed to a local TLS
   stand-in (the plugin's `ftstub`, certificate for the sandbox host name,
   fake credential stored in the cloud-account credential store). fiskaltrust
   + sandbox: Test `ok`, test sale `approved` with stub-marked evidence. Every
   other state: Test `not_permitted`, sale `unreachable` with no evidence,
   zero requests at the stand-in.
2. Running till built from this branch (temp data dir, free port, provider
   left at none so no dial is possible): signed bundle imported over
   `POST /api/plugins/import-from-file` (signature verified), permissions
   table looked at on 1280x800 light, 1024x600 dark, 390x844, `?lang=de` and
   `?lang=fa` (RTL): the row wraps inside its cell, the line is readable, no
   horizontal overflow; Grant then Revoke on the row work; uninstall leaves no
   row; the till logged no egress.

Not covered: the Connect screen driven in a browser with this plugin (a real
binary uses system DNS and roots, so selecting fiskaltrust + sandbox there
would dial the real host); the real sandbox; `make docs-shots`; the full
Playwright suite and `go test ./...` for the whole module (batch gate).
