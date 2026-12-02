# Review: api-1201 merge batch (#2837, #2816, #2803) - 2026-12-02

Reviewer: one combined Reviewer (not Dev/Tester). Scope: only the conflict
resolutions of the origin/main merges and the added fix per PR, not the
features (reviewed in their own records).

Pre-flight: walked; no file writes or cwd paths in the scope; no secrets, no
real shop names in the changed lines; UI surface limited to a settings row and
existing CSS.

## What was reviewed
- #2837 feat/2758 (merge f6af75dfa): new `settings-user-sync` CoreSettings row
  (Icon "sync", ClassCommon, Order 1860, Group staff) in `internal/uislot/slot.go`;
  `class_test.go` (count 40 + class map entry, uncommitted); settingsnav fixtures
  and 2 goldens regenerated.
- #2816 feat/7349 (merge 8c6481d50): union of `web/i18n-meta/en.meta.json`,
  `web/locales/en.json`, `web/public/app.css`.
- #2803 feat/2630 (merge 324b21291): union of `demoDeniedRoutes` in
  `internal/pages/demo_mode.go`.

## Findings (ranked)
1. [Medium, must-do before merge, #2837] `internal/uislot/class_test.go` fix is
   uncommitted in the working tree. Committed HEAD still has count 39 / no map
   entry, so CI would fail `TestEveryCoreRowDeclaresValidClass` and
   `TestCoreSettingsBaseClasses`. Commit it with the merge fix.
2. [Low, info, all three] origin/main has moved since the merges
   (origin/main 5ae42817 is not an ancestor of HEAD). Per the no-update-for-behind
   rule do not re-merge unless the PR goes `dirty`; check mergeability at merge time.
3. [Info, #2816] Keys present on the PR side but absent now:
   `permissions.action_desc.notices.view`, `settings.till_registration.new_shop_pending`
   (main removed/renamed them; `permissions.action.notices.view` text changed on
   main). Correct resolution (main wins), not damage.

No other findings.

## Verification
- #2837: slot row matches the precedent (Icon field, Order between 1850 and 1900,
  Common with the e2e template-matrix reason in the comment). gofmt clean.
  TDD re-verified personally: removing the row from slot.go fails
  `TestEveryCoreRowDeclaresValidClass` ("settings has 39 rows, want 40") and
  `TestCoreSettingsBaseClasses`; restored, `go test ./internal/uislot` and
  `./internal/pages -run '2758|SettingsNav|Golden'` pass.
- #2816: en.meta.json parsed with a duplicate-aware hook: 0 duplicate top-level
  keys, 2388 keys; every key of main-at-merge (parent 2) present with identical
  value (0 lost, 0 changed); every PR-side key kept except the 2 main-removed
  ones above. `en.meta.json` keys are a subset of `en.json` keys (no meta without
  a string); `en.json` has no duplicate keys. app.css union keeps both the
  `.fiscal-hw` block and main's `.location-address-*` block intact, balanced
  braces in the hunk. `go test ./web/...` passes (incl. `web/locales`).
- #2803: `demoDeniedRoutes` has both `POST /api/settings/notifications` (ADR-0193)
  and `POST /api/cloud/heal/check-again`; gofmt clean. TDD re-verified
  personally: dropping the check-again entry fails `TestDemoRouteClassification`
  (336 denied expected); restored, `go test ./internal/pages -run '2630|Demo|CloudHeal'` passes.
- Tester notes + gate logs: only failure is the environmental stale-sibling
  ut-docs cloudsync schema test.

## Verdicts
- #2837: APPROVE after finding 1 (commit class_test.go).
- #2816: APPROVE.
- #2803: APPROVE.

Deferred: none.
