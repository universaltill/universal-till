# Review: every till sends shop name, till name, country and city; shop details shared by default (epic ut-docs#7714, slice 1)

- Date: 2026-12-02. Cards: #7715 (ADR), #7716 (legal), #7717 (till names and city), #7718 (cloud store), #7719 (admin), #7720 (wizard and Settings details), #7721 (cloud contact data). #7722 (location button) is deferred and not in this change.
- Branch `feat/7713-every-till-sends-names` in `ut-docs`, `universal-till`, `ut-cloud`, `ut-admin-app`. ut-cloud folds the unmerged ut-cloud#1254.
- Reviewer: one combined independent review by Fable. The code was written by Opus subagents; the Tester was a separate agent (`PASS` after 5 fixes).
- This same record is in all four repos.

## Verdict

**APPROVE**, after the six fixes below. Three merge conditions come from the legal record and are not code findings; see "Before merge".

## What shipped

- **ut-docs:** ADR-0238 (supersedes parts of ADR-0200 s1 and the ADR-0148 2026-12-01 amendment; resolves ADR-0026 d3 for the address; amends ADR-0144). Each superseded passage is marked in its own file. Legal record `legal-reviews/2026-12-02-shop-names-location-contact-7716.md`. Data inventory 1.3 with rows D03 and D24. Wire contract `reference/contracts/till-shop-details-v1.md`.
- **universal-till:** required "Town or city" on wizard step 2; optional step 9 with seven contact fields and the ticked "Share these details with Universal Till" box; Settings "Shop details" card; the legacy city prompt on `/name-shop`; one dismissible reminder banner; `checkin-notice-v3` under new keys `registration.notice.v3.*`; names on every register and check-in after v3; versioned minimal allow-list (V2 unchanged, V3 adds role, name, store_name, city, shop_details); the stop switch strips values but still sends a withdrawal. No migration: settings rows only.
- **ut-cloud:** the refused (402) check-in adopts the shop name for any store and records the till name (#7684); `claims.ApplyTillShopDetails` writes city, country and the shared details into `ShopProfile`; eight new `ShopProfile` columns (additive, with defaults); the switch `till_shop_details_ingest_enabled` (class gate, default off); admin list `city`, admin detail `store.contact` only while shared; my. keeps `contact_name` when a save omits it.
- **ut-admin-app:** "Name not shared yet" is back to "Unnamed shop"; a "Shop location" column; a "Shop contact" section only while shared.

## Findings

| # | Severity | Finding | Outcome |
|---|---|---|---|
| F1 | High | **A till name left the till before `checkin-notice-v3` on the second register endpoint.** `/v1/stores/devices/register` sent `device_name` with no notice check, both for a main till's own device (`registerDevice`) and for a joined till that the main till vouches for (`VouchForReplica`). Legal H1 says no name in any register before v3. | **Fixed.** Both paths send the real name only after v3 on the sending till; before that the existing `"Till"` fallback goes out. Test `TestDeviceRegister_TillNameOnlyAfterV3` (red first). Three older tests now seed a v3 till. |
| F2 | Medium | **A stopped till still sent its names in an operator register.** With "Send usage facts" off, Reconnect and "Register as a new shop" carried `store_name` and `device_name`. The v3 notice says a stopped till "stops sending your shop name, till name and city". The automatic and lazy registers were already blocked. | **Fixed.** `registerSend` adds names only when v3 was shown and the till is not stopped. Test `TestOperatorRegisters_StoppedSendsNoNames` (red first). A shop with an account still gets its names from the full report. |
| F3 | Medium | **The cloud's writer rule was not per field.** One hash covered city and country. (a) A city change on the till wrote the till's unchanged country over the one the owner set in my.; billing (`AllUK`) and Stripe Connect read that country. (b) A report with a country but no city (a stopped till's withdrawal) made the next city report "not the first", so it overwrote a city curated in my. | **Fixed.** `till_report_t1_hash` now holds one hash per field (`<city>:<country>`); no schema change. Tests `TestApplyTillShopDetailsTier1WriterRuleIsPerField` and `...CountryOnlyReportKeepsTheCityRule` (both red first). |
| F4 | Medium | **The public demo till accepted shop contact details.** Both shop-details POST routes were in the demo allow-list, although the Dev notes say "denied" and the route's own comment gives the reason for a denial. The card tells the visitor "we keep these details in our cloud", which is false on a demo till. The reminder banner and the city prompt would also show to demo visitors. | **Fixed.** Both POSTs are in `demoDeniedRoutes`; a demo till shows no reminder and never asks for a city. Tests in `shop_details_demo_7720_test.go` (red first). |
| F5 | Medium | **ADR-0238 did not match the build.** Decision 7 said the intake switch defaults on; the code ships it off as a legal gate. The README index line still said "tier-2 basis pending legal". Consequences named store-form row D15 instead of D24. In ADR-0148 the new blockquote swallowed the next sentence (no blank line). | **Fixed** in the ADR texts. ADR-0238 also now names the device register, the operator registers and the per-field writer rule. |
| F6 | Medium | **The wire contract file was missing.** ut-cloud cites `reference/contracts/till-shop-details-v1.md` in three places; the architect assigned it; nobody wrote it. | **Fixed:** written, index regenerated by `gen-docs-index.sh`. |
| F7 | Low | ut-cloud `docs/api-reference.md` described the old combined tier-1 rule. | **Fixed.** |
| A1 | Medium | The Settings card says "Shared with Universal Till since ..." while the cloud switch is off and the cloud stored nothing. The till cannot know. The error is in the safe direction (we hold less than stated). | Accepted for now. Follow-up card 1. |
| A2 | Medium | Staff reading a shop's shared contact (a sole trader's phone and email are personal data) in the admin store detail is not audited. The owner's account email has an audited endpoint (#4687). | Accepted while the switch is off. Follow-up card 2: decide before the switch is turned on. |
| A3 | Low | `POST /pair` and the move call send `device_name` without a notice check. They are operator actions that join an account, and the owner sees the name in my. as part of pairing. | Accepted. Follow-up 3: legal confirms on #7716. |
| A4 | Low | A store merge copies `contact_name` but not the sharing record or the report hashes. The next till report restores both. | Accepted. Follow-up 4. |
| A5 | Low | Tier 2 replaces all seven fields, and a withdrawal clears all seven, including values the owner typed in my. This is ADR-0238 d3 as written, and the Settings text says so. | Accepted by design. Noted for the owner sheet. |
| A6 | Low | A `shop_profile.updated` audit row written for a till has actor type `user` (the id is the device id and the payload says `source: till`). | Accepted. Follow-up 5. |
| A7 | Low | ut-cloud removes `admin_app.shops.col.country` before the new admin build is live; the old build shows its bundled English for that header until then. | Accepted (cloud deploys first; admin follows). |
| A8 | Nit | Tester O1-O4: no check-in right after v3 is marked; "since" shows the last edit time; the wizard place line mixes directions in one `<bdi>`; the notice title repeats in the Settings card. The admin "unnamed" hint always says "older version", though a stopped or pre-v3 till is unnamed too. | Deferred. Follow-up 6 (epic checklist lines). |
| A9 | Info | Tester's surviving mutation (refused-country guard in `applyTillShopDetails`) and the missing Postgres-tagged variant of the claims tests. | Accepted: a refused store is stopped before this path; the lock reuses `lockShopProfileRow`. |

Checked and found correct:

- **Notice gate.** No name, city or detail leaves before v3 in the register (automatic, lazy, Reconnect, new shop), the minimal check-in and the full report, `till_settings["store.name"]` included. After F1 the device register is covered too.
- **Stop switch.** City and shared values are stripped from every report; names are stripped from the minimal report; a pending withdrawal still goes out and is acknowledged on a 2xx or 402.
- **Tier 2.** Sent only with sharing on; stored only with the cloud switch on; the switch is off by default; a withdrawal clears and is recorded with the switch off.
- **Wording.** The word "consent" is not used for tier 2 in any UI string, help topic or locale. It appears only for marketing (separate, not built) and to say tier 2 is not consent.
- **Audits.** `shop_details_sharing_changed`, `shop_details_changed`, `shop_profile.sharing_changed` and `shop_profile.updated` carry field names only. Logs name fields only.
- **No public display.** `ShopProfile` is read only by my., admin, the export, the shop's own connector, billing, notifications (country only) and Stripe Connect. No unauthenticated reader.
- **Fleet safety.** A v2 till sends exactly the V2 keys. `city` and `shop_details` are `omitempty`, and the golden quiet-hash test for an old till passes. An old till's report is accepted unchanged.
- **Names.** `NormalizeStoreName` = `NormalizePlaceName` plus the placeholder refusal; bidi controls refused, ZWNJ and ZWJ kept, 80 runes (till name 60). The cloud mirror has the same rules.
- **#1254.** One `adoptRefusedStoreName`; the ADR-0148 rename rules still hold (device credential, itself only, main-till role, pending rename wins, placeholder refused).
- **my.** A save without `contact_name` keeps it; the sharing columns and hashes are never written by a my. save.
- **Migration.** Eight columns, all with defaults or nullable: additive. universal-till adds no migration, and no SQL outside `internal/data`.
- **i18n.** English keys and `en.meta.json` only; no translation file touched; the v3 keys are new, so stale v2 translations cannot show.
- **Recurring bugs.** No new file write, so no missing `os.MkdirAll`; no cwd-relative path.
- **Test data.** Example names, `example.com` addresses and an Ofcom drama phone range; no real shop; no secret.
- **UI.** Labels above fields, logical CSS, no new modal, error and empty states present, LTR phone/email/website inside RTL (Tester's screenshots at 1024x600 and 360).
- **ADR consistency.** ADR-0007 (superseding ADR, passages marked), 0200, 0148, 0026 and 0144 agree with ADR-0238 after F5.

## Extra verification

TDD claims re-verified by hand in scratch worktrees (`temp/api-1201/l-review/`, removed afterwards). Each fix was reverted, the test seen failing with the expected message, then restored:

| Reverted | Failing test |
|---|---|
| till: the pre-v3 strip in `buildSyncRequest` | `TestFullReport_NamesOnlyAfterV3`, `TestFullReport_TillSettingsShopNameOnlyAfterV3` |
| till: the stop-switch strip | `TestStoppedV3_NoValuesButWithdrawalKept`, `TestFullReport_StoppedStripsCityAndValues` |
| till: the versioned allow-list | `TestMinimalReport_V2SendsExactlyV2Keys` ("carries role") |
| till: the v3 gate in `registerSend` | `TestAutoRegister_V2OnlySendsNoNames`, `TestEnsureRegistered_NamesOnlyAfterV3`, `TestOperatorRegisters_NamesOnlyAfterV3` |
| cloud: the claimed-only check reinstated | `TestRefusedSyncUnclaimedStoreAdoptsMainTillName` |
| cloud: the intake switch ignored; the withdrawal gated by the switch | `TestApplyTillShopDetailsSwitchOffIgnoresValuesButHonoursWithdrawal` (both ways) |
| cloud: my. save wipes `contact_name` | `TestSaveShopProfileKeepsTillContactNameAndSharingRecord` |
| cloud: admin contact served when not shared | `TestAppAdminStoreDetailContactOnlyWhileShared` |

Runs after the fixes:

- universal-till: `go build ./...`, `go vet ./internal/...`, gofmt and golangci-lint (enroll, pages) clean. `go test` green for `internal/pages/...` (full package, 343 s), `enroll`, `cloudsync`, `config`, `shopdetails`, `auth`, `uislot`, `data`, `httpx`. Guards green: i18n, i18n-meta, data-access, help-topics, docs-shots, deadcode-baseline, fixed-dates, rtl-logical-css.
- ut-cloud: `go build ./...`, `go vet`, gofmt and golangci-lint (claims) clean. `go test` green for `claims`, `httpapi/handlers`, `httpapi/router`, `api`, `merchantexport`, `storemerge`, `featureflag`, `i18n`.
- ut-admin-app: `npm run check` exit 0.
- ut-docs: `guard-adr-index`, `guard-store-listings` and `gen-docs-index.sh --check` green. `guard-secret-register` fails on the overdue `docs-read-token`, which is on main already and unrelated.
- The full suites were not re-run; the Tester ran the full gate before these fixes.

Docs-shots: the review fixes touch three files under `internal/pages` (demo-only branches). They change no rendered pixel on a normal till, so the surface record was refreshed with `scripts/ci/update-docs-shots-surface-hash.sh`, not by hand. The universal-till commit should carry the trailer `Docs-Shots-Unchanged: true`.

Pre-flight: till user-visible behaviour → `web/help/en/shop-details.md` new, `claim.md`, `display.md`, `users.md` updated, docs-shots regenerated by the Tester (manifest written by the tool), `reference/app-data-inventory.md` and `app-data-store-forms.md` updated, `README.md` n/a (it does not describe what the check-in sends); new `en.json` keys → `en.meta.json` updated, English only; admin UI → the 10 ut-cloud locales updated (English copies, listed in `english-only-until-weblate.txt`), `help/en/stores.md` updated; my. UI n/a (no screen change, API only); new ADR → `adr/README.md` index updated, status lines of ADR-0200, 0148, 0026 and 0144 updated, reference pages and the wire contract updated; plan or price n/a; plugin type or host function n/a; website notice deferred → ut-website#117 (owner OK needed); review record → this file; follow-ups → listed below.

## Before merge (conditions from the legal record, not code findings)

1. universal-till merges only after the owner's explicit OK on the notice texts on #7716 (`shop-details-notice-v1`, `checkin-notice-v3`).
2. Legal says #7657 (the lazy `EnsureRegistered` path through the full reporting gate) blocks the #7717 merge. This branch already keeps names off that path before v3; the rest of #7657 is still open.
3. The cloud switch `till_shop_details_ingest_enabled` stays off until the website notice `app-privacy-shop-details-v1` is live (ut-website#117).

Merge order: ut-docs, then ut-cloud (close ut-cloud#1254 as superseded), then universal-till, then ut-admin-app.

## Deferred (cards to file)

1. Cloud tells the till whether it stored the shared details, so the Settings card never says "Shared" while the intake switch is off (A1).
2. Audit staff views of a shop's shared contact, like the owner-email endpoint (#4687); decide before the intake switch is turned on (A2).
3. Legal confirms on #7716 that the pair and move calls may carry the till name before notice v3 (A3).
4. Store merge carries the sharing record and report hashes (A4).
5. `writeShopProfile` takes an actor type, so a till write is not recorded as `user` (A6).
6. Epic #7714 checklist lines: Tester nits O1-O4 and the admin "unnamed" hint wording (A8).
7. Already known, from the legal and architect notes: the `stopped` marker and cloud blanking for unclaimed stores (H4, on #7718); a my. sharing switch; my.'s `checkProfileText` refusing bidi characters; a guard that no public surface shows till-shared details; marketing consent, separate and unticked.
