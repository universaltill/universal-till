# Review: Tap to Pay leftovers from #126 (ut-docs#7509)

- **Change** (branch `fix/126-tap-to-pay-leftovers`):
  1. Android: the Tap to Pay manifest overlay moves from the `arm64` flavour
     source set to the `arm64Debug`/`arm64Release` variant source sets, so it
     merges on top of the sideload manifest instead of replacing it;
     `android-ci.yml` flag-on step checks the merged manifest (install
     permission, battery-optimisation permission, FileProvider, NFC, and that
     a manifest was found at all).
  2. Settings card: the action button leaves the `role=status` live region
     (`#tap-status` / `.tap-actions` / `#tap-notices`), CSS re-scoped, themed
     focus ring; after a successful "Allow card taps" (grant 200 only) the
     title takes focus (`FocusTitle` marker + `app.js` afterSwap). Android
     Setup answers now carry a code-shaped `detail` (`DetailCode`: Stripe SDK
     error enum name or cloud code head, `[A-Za-z0-9_. -]{1,64}`, same rule
     as Go's `devicepay.detailShaped`).
  3. `POST /api/pay/attempts/attention/resolve` settles a
     `warned/tap_charged_no_sale` leg with the same no-broker rules as the
     settings card (`settleChargedNoSale` extracted; one audit, `source: api`);
     `docs/data-model.md` updated.
- **Author**: Dev agent (Sonnet). **Reviewer**: Opus 5.5, the one combined
  Reviewer of the epic-fiscal-devices batch (Fable unavailable until
  2026-12-02; Opus differs from the Sonnet author).
- **Pre-flight**: help topic -> n/a (no shop-visible text or flow changed;
  focus/landmark only; screenshots byte-identical before/after per Tester);
  `make docs-shots` -> n/a (pixels unchanged); en.json -> no new key;
  `reference/` -> n/a; `docs/data-model.md` -> updated; README -> n/a; RTL ->
  logical CSS only (`margin-block-start`, `inline-size`), `guard-rtl-logical-css` ok.

## Checked

- **Money / single audit:** the JSON route calls the same `settleChargedNoSale`
  as the card, under the same `tapLegInFlight` key and after the same
  manager-role + fresh-PIN step-up; no broker call, no refund; one
  `tap_resolve` audit carrying `amount_minor` (integer) and a masked
  transaction ref; a journal failure keeps the stamp, writes no audit and
  answers `leg_resolved:false`; a retry audits once with `already_stamped`.
  `not_charged` is refused 409 for a charged leg (a captured charge can never
  be written off as not charged). Pinned by the 13 `_126` JSON tests incl.
  concurrent posts (one 200, one audit).
- **Security:** `detail` cannot carry a message, body, token or card data
  (enum name / code head, shape-checked on Android and again in Go; new Go
  rows prove a sentence with a card number is dropped). Flag-off Android
  builds are untouched (change sits inside `if (tapToPay)`).
- **Offline-first:** nothing on the sale path changed; settle is local.
- **UX:** no new modal; focus only on the grant answer, so the 2 s poll never
  steals focus; live region no longer re-announces the button.
- Recurring bugs: no new file write (no `MkdirAll`/`paths.Data` concern).

## Findings

None that need a change. Observations:

| # | Severity | Observation | Outcome |
|---|---|---|---|
| O1 | Info | The JSON route ignores `reason` for a charged-no-sale leg (the card's `note` is not available on the API). | Accepted: the audit records `reason_text` and `source: api`; same as the design. |
| O2 | Info (pre-existing) | `TestSetupGBJoin_AutoInstallsEligibleTaxPlugin`, `TestTaxFirstLoadCheck*`, `TestSyncLink_AdminChangeNudgesAdmin` time out at load 400+ on base and branch alike (2 s wasm deadline). | Not this change; needs CI's unloaded runner green before merge. |
| O3 | Info | `tap.settings.*` has no German strings yet, so the long-locale check of the card is not meaningful until Weblate fills them. | Re-look when Weblate has them. |

## TDD re-verified by the Reviewer (2026-12-01)

Reverted `internal/pages/tap_attention.go` to HEAD (the JSON hunk), ran
`go test ./internal/pages -run 'TestChargedNoSaleJSON_Settles200OneAuditSourceAPI_126|TestChargedNoSaleJSON_ZeroBrokerCallsZeroRefunds_126'`:
both **FAIL**. Restored, same run: **ok**. `git diff --stat` after restore =
Dev's +12 lines. Tester already proved the e2e focus spec bites (2 FAIL with
`app.js` reverted) and the Go live-region tests were seen red by Dev.

Not run by the Reviewer: Android Gradle builds (60-75 min each here; Dev ran
the flag-on build + merged-manifest checks; flag-off reasoned and left to
`android-ci.yml`).

## Verdict

Ready to commit. Merge only after CI is green on an unloaded runner (O2).
