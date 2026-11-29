# Review: plugins-wire2 batch (2026-11-28)

Combined review of the P1 "plugins-wire2" batch (follow-ups to plugins-wire),
all on ABI 2, nothing published. Reviewer: one Fable agent (the code was
built by Sonnet agents), reading every PR diff with `gh pr diff`, after the
combined Tester (`temp/plugins-wire2/tester.md`). Nothing merged by this review.

## What shipped (PRs)
- universal-till #2807 (boot tests start from a migrated DB, ut-docs#7275),
  #2808 (payee-only till user, #7247), #2809 (manifest `shop_types`, #7246),
  #2810 (setup wizard suggestion, #3706, stacked on #2809), #2811 (WASI
  `random_get` from crypto/rand, #7280).
- ut-cloud #1209 (host-ABI + channel mirror, records.received rule, #7274/#7272),
  #1210 (`shop_types`: signing, validation, listing, catalogue filter).
- ut-docs #7276 #7277 #7278 #7279 #7281 #7282.
- ut-plugin-page-appointments #5 #6; ut-plugin-page-service-logbook #2.

## Findings
| # | PR | Sev | Finding | Result |
|---|---|---|---|---|
| 1 | till #2808 | important | `users` is a shop-wide table the main till owns (ADR-0115, admin bundle prunes rows the main till lacks). `POST /api/reports/tips-payees` wrote the payee locally on any till, so on an additional till the row was pruned (or retired with a mangled username) at the next pull while that till's own `worker_allocations` rows still named it: the payout record lost who was paid, and the same label minted a second payee | fixed: a till that follows a main till only reuses an existing payee (`AuthRepo.FindPayee`), else 409 `reports.tips.payee_replica_use_primary`. Test `TestTipsPayee_FollowingTillNeverCreates_7247` (red before: 200 + created row) |
| 2 | till #2808 | important (security) | the `payee:` username is the payee's key but nothing reserved it: `UpdateUserProfile` (cloud `update_user` directive) could rename a payee row or give a login-capable user a `payee:` name; ADR-0063 Amendment 1 already claimed the directives refuse it | fixed: `CreateUser`, `CreateUserWithID`, `MirrorUser`, `UpdateUserProfile` refuse a `payee:` username (any case); `UpdateUserProfile` never touches a payee row. Test `TestAuthRepo_PayeeUsernamePrefixIsReserved` (mutation: guard off fails) |
| 3 | till #2808 | nit | the Create payee button did nothing visible when the request was refused or failed | fixed: inline `role="alert"` text (server sentence for a 4xx, `reports.tips.payee_failed` otherwise) |
| 4 | till #2810 | important (security) | the suggestion was "highest semver among listings naming the shop type". `shop_types` and the version are the publisher's own words, so any publisher could become the first-run suggestion of every new shop of a type, installed by one tick with none of the plugin store's consent step for an unverified plugin | fixed on the #2810 branch: only `official` or `verified` listings, official first (`suggestionTrustRank`, marketplace tier only, never the id prefix). Test `TestShopTypeSuggestionFor_NeverSuggestsAnUnverifiedListing` (red before). Contract updated in ut-docs #7278 |
| 5 | till #2810 | nit | comment said a failed ticked install "leaves no trace"; the shared install path records a failed-install status like any install | comment corrected; behaviour accepted (skip still leaves nothing) |
| 6 | logbook #2 | important | `Apply`: when the guarded insert wrote nothing, a failed read-back (`GetEntry` error other than not-found) was answered as terminal `already_linked`: the replica showed "Not accepted by the main till" for an entry the main till holds | fixed: read error => retry. Test `TestApplyUnreadableOutcomeAfterSkippedInsertIsRetried` (red before) |
| 7 | ut-docs #7276 | nit | ADR-0063 Amendment 1 said nothing about additional tills and overstated the directive rule | amended (main till only, reserved prefix) |
| 8 | ut-docs #7278 | nit | contract named `marketplace.ListFilter.ShopType` (the type is `ListPluginsRequest`) | fixed |

## Accepted / deferred (cards for the orchestrator)
- **ADR-0063 Amendment 1 is "proposed"**: it changes the users/role model, so
  the owner accepts it before till #2808 merges (document-first, ADR-0007).
- Payee creation from an additional till: a write-through to the main till
  (ADR-0115 §1 style) instead of the 409. Not needed for correctness.
- `EnsurePayee` is check-then-insert: two simultaneous confirmations of one
  new label give one 500 (UNIQUE) and one success; retry works. Accepted.
- A `role_permissions` row for role `payee` can still be written through
  `SetRolePermission` by an admin request naming that role. Harmless (a payee
  is inactive and has no PIN, every login path needs both), but the matrix
  editor should refuse the role: small card.
- #2810: the wizard GET may wait up to 3 s once per 30 s for the catalogue
  when the till is offline (same budget and pattern as the tax catalogue).
- #2807 is a test-only speed-up; a fresh install still pays the migration
  cost (132/134 ALTERs). Tracked on ut-docs#7275.
- appointments: ids come from `crypto/rand` alone, so the plugin needs a till
  with #2811; `min_pos_version` ("1.0.0" placeholder) must be raised to the
  first release that ships #2811 before any publish. Logbook keeps its own
  clock+sequence mix and its `min_pos_version` placeholder (0.40.0) must be
  raised to the release shipping #2809 (it declares `shop_types`).
- appointments #5 `isReplica` treats an unreadable role as "not a replica"
  (needed for a single till without the `records:sync` grant). A replica
  whose grant is missing therefore behaves as a standalone calendar, as in
  0.2.0. Design question for #7207, not a regression.
- Merge conflicts found by the Tester stay as described there (ut-cloud
  `pkg/manifest` struct: keep `Hooks` and `ShopTypes`; ADR-0149 notes).

## Checked and clean
- Payee guards: PIN login and session lookup need `is_active = 1` and a PIN
  (`ListActiveUsersWithPIN`, session join); `SetUserPIN(+Tx)`,
  `SetUserActive(+Guarded)`, `SetUserRole(+Guarded)`, `CreateUser*`,
  `MirrorUser` refuse a payee; custom role keys must match `c_<ULID>` so no
  role named `payee` can be minted by a directive; route is permission-gated
  (`worker_allocation`), audited, demo-denied; label is stripped of
  control/format runes and capped before it becomes a username; hidden from
  the users page and the cloud users report.
- #2811: the only `NewModuleConfig` site now passes
  `WithRandSource(crypto/rand.Reader)`; mutation (option removed) makes
  `TestWasmGuestRandomIsNotDeterministic` fail with identical bytes.
- New permissions: logbook adds `payout:suggest` (core asks only a granted
  subscriber), appointments adds `records:sync` with
  `records_forward.snapshots: ["calendar"]`; both manifests pin the exact
  permission set in `validate.sh`; permissions install ungranted.
- ABI: `wasm_abi` 2 (logbook explicit, appointments default); no ABI 3
  anywhere in the diffs; ut-cloud `hostabi` gains only the ten existing ABI-2
  functions with the till's permissions. `PUBLISH_ENABLED` untouched, no tag,
  no release.
- `shop_types`: last field after `records_forward` with the same tag on both
  sides, `omitempty`; exact-match validation on upload and both install
  paths; proto fields 10/11/16 additive with VERSIONING/COMPATIBILITY entries.
- ut-cloud #1209 `Capability()` returns "" for a non-string capability
  (fail closed); mutation of the records.received rule fails its test.
- No secret, no real shop name, no file write without `MkdirAll`, no
  cwd-relative path in the diffs; commits authored by the developer with the
  Claude trailer.

## Extra verification
Mutation checks: #2811 random source, logbook tip guard (`tipGuarded` off:
tip counted twice), ut-cloud hook rule, payee username guard: each makes its
test fail. Targeted runs after the fixes: `go test ./internal/data -run
'Payee|AuthRepo|User'`, `./internal/pages -run
'Payee|Tips|Users|Locale|CloudUser|Directive|Template|UserSync|Demo'`,
`./internal/pages -run 'ShopType|Setup|Suggest'` (#2810 branch),
i18nmeta/msgfmt, guards i18n, i18n-meta, help-drift, help-terms, help-topics,
data-access, deadcode-baseline, core-neutral; logbook `go vet` (native +
wasip1) and `go test ./...`. Not re-run: full suites, real-host scripts,
browser drive of the Create payee button and the wizard checkbox.

Pre-flight: help topic updated (`web/help/en/reports.md`, main-till sentence;
`choose-shop-type.md` by #2810); new `en.json` keys
(`reports.tips.payee_replica_use_primary`, `reports.tips.payee_failed`) have
`en.meta.json` entries, English only; docs-shots deferred -> one `make
docs-shots` after the last till merge (Tester note); manifest field and
host-function mirrors updated on both sides (#2809/#1210, #1209) and in
`reference/`; ADR-0063 amendment + ADR-0121/0149 notes updated, index guard
ok (Tester); review record = this file; follow-ups listed above for cards.

## Verdict
Approve after the fixes above. Order and conditions are in
`temp/plugins-wire2/reviewer.md`; till #2808 additionally waits for the
owner's acceptance of ADR-0063 Amendment 1.
