# Review (round 1 + scoped re-verify; APPROVED 2026-12-06): satellite tills relay the main till's cloud notices (ut-docs#7579)

Date: 2026-12-06 · Lane: lane:cloud-41 · Author model: Sonnet · Reviewer model: Opus 5.5 (fresh agent, never the author)
Status: **approved, not merged.** The card hit its 90-minute budget at commit time, so per `BUILD-CYCLE.md` it is parked in Admin Review + `budget-exceeded`. A later PR sweep may merge it once CI is green (#5153). Merge the ut-docs ADR PR first (docs-first, ADR-0007).

Tester (fresh agent): PASS. All 14 BA acceptance criteria are mapped to tests. Three mutation checks were killed (endpoint role gate, satellite check-in without notices, hostile-main re-validation and cap), plus the 256 KiB body cap. Full `go test ./...` passed (152 packages). `-race` on the relay tests is clean. The pre-existing `time.Local` race in `TestAuditPage_RendersLocaleFormattedCreatedAt` is in untouched files. Driven run: two real till binaries and a fake cloud. The main pulled 3 notices, the satellite relayed them and showed them at `/notices`, and a cloud removal reached the satellite while its own read mark stayed on the satellite.

Pre-flight: help `web/help/en/notifications.md` and `web/help/en/multitill.md` updated (English only; translated topics follow); ADR-0193 and ADR-0176 amendments and the lan-sync and notification-centre reference lines are on ut-docs branch `docs/7579-satellite-notice-relay`; no migration; no new i18n keys; README n/a; no cloud-mirror file touched.

Open, non-blocking (follow-up lines on ut-docs#7579): R1 a dropped or skew-expired item makes the main re-send the full set every tick until it expires; R2 the doc comment of `relayMaxBody` is misplaced; R3 the "answer without a version" warning is not rate-limited; R4 no test pins steady-state `unchanged`; L3 (pre-existing) an id collision with a local row stalls `Mirror`.

---

Scope: universal-till `feat/7579-satellite-notice-relay` (uncommitted diff plus new files), ut-docs `docs/7579-satellite-notice-relay`.
Reviewer did not edit, commit or push. One scratch test was run through `go test -overlay` (no file in the tree touched).

## Verdict: approve after fixes (H1 and H2 block; the rest are small)

## Findings

### H1 (high): every relayed notice is dropped on a main till whose language is not en-gb, and the satellite set is then wiped
- Where: `internal/cloudsync/notices_relay.go:43` (relay sends `Texts: {r.Lang: ...}`, one language only) and `:88` (`cleanNoticeItems` -> `cloudnotice.Clean` -> `validateCore`, `internal/cloudnotice/cloudnotice.go`: `if _, ok := it.Texts[FallbackLang]; !ok { return errors.New("no en-gb text") }`).
- Scenario: a German shop. The main till pulls with lang `de`, so `PickText` stores `Lang="de"`. The relay sends `texts: {"de": ...}`. On the satellite, every item fails `Clean` with "no en-gb text", `keep` is empty, and `Mirror(empty)` deletes every relayed row. The satellite shows no cloud notice at all, critical ones included, and the cursor is still advanced. Only en-gb shops work.
- Proof: a scratch test fed `cleanNoticeItems` one `de`-only item. Result: `WARN cloudsync: dropped notice a:1: no en-gb text`, kept 0.
- Why tests miss it: every relay fixture uses `Lang: "en-gb"` (`sync_notices_relay_test.go:27`, `notices_relay_test.go:113`, T17).
- Fix: a relay-specific clean that does not require the en-gb text. Either add a `requireFallback bool` parameter (or a `cloudnotice.CleanRelayed`) that runs every other check, including the per-language title and body checks, and accepts exactly one text entry. Add a T5 variant with a `de` main. Change the ADR-0193 amendment wording "re-validated as a cloud item" to name this one exception.

### H2 (high): turning notices off and on again on a satellite leaves it empty until the main's set changes
- Where: `internal/cloudsync/notices_relay.go:68-74` (`RelayHave` trusts the stored `sync.notices_version` whenever `notices.relayed=1`) and `internal/pages/notices_page.go:165-169` (turning off runs `ResetCloud` and clears rev/lang, but not `notices.relayed` or `sync.notices_version`).
- Scenario: a manager turns notices off on the satellite (rows erased), then turns them on again. The next tick sends `have=<main's current version>`, the main answers `unchanged:true`, and the satellite returns. It shows nothing for days, until the main's set changes. The same stale cursor appears in a smaller race: a cloud check-in that `attach` registered while the till was `additional` can land after the role turns `satellite`, and `apply` then mirrors the till's own cloud set over the relayed one.
- Fix (robust): stop trusting a stored cursor. Send `have = "n1:" + cloudnotice.Have(repo.Pairs())` of the rows the satellite actually holds. The cloud path already does this, and the main's version is built the same way. `sync.notices_version` can then go. Minimum fix: clear `notices.relayed` (and `sync.notices_version`) on the off path. Add a test: relay, toggle off and on, tick, and the rows are back.

### M1 (medium): the version ignores content, so a language change on the main never reaches the satellite
- Where: `internal/cloudsync/notices_relay.go:48`, where the version is `Have(id:rev)` only.
- Scenario: the main's language changes from en-gb to de. The main re-pulls with `have=""`, and `Mirror` rewrites title and body under the same id and rev. The relay version does not change, so the satellite keeps the old-language text until a rev bump or expiry. The same happens to any field the cloud changes without a rev bump.
- Fix: include the row's `lang` in the version (for example `Have` over `id:rev:lang`), or hash the content fields.

### M2 (medium): a 200 answer with no version wipes the satellite's rows
- Where: `internal/pages/sync_notices.go:173-190`.
- Scenario: `{"data":null,...}` or `{"data":{}}` with status 200, from a buggy or hostile main or a proxy error page that is valid JSON, decodes to `Unchanged=false, Items=nil`. `ApplyNoticeRelay` then mirrors an empty set and every relayed row is deleted. By design the main never sends an empty version ("never "" so an empty set is still a version").
- Fix: if `out.Data.Version == ""`, log and return without applying. Add a test for it.

### L1 (low): 403/409 answers log a Warn on every tick
- Where: `internal/pages/sync_notices.go:157-162`.
- Scenario: the main was demoted to a replica (409), or the satellite was changed to additional and has not yet re-read its role. The log gets a Warn every 30 s.
- Fix: rate-limit the Warn the way `syncPullPlugins` does, as the design asked.

### L2 (low): while a satellite's notice feature is off, it keeps expired relayed rows
- Where: `notices_relay.go:98-101`. `PurgeRelayed` runs only when `RelayWanted`, which needs `featureOn`.
- Scenario: the store channel or the memory floor turns `featureOn` false. Relayed rows past `expires_at` then stay in the database. The display filters them out, but AC10 says they are deleted at expiry.
- Fix: gate the purge on the role (`RelaysCloudNotices`) or on `notices.relayed=1`, not on `featureOn`.

### L3 (low): a relayed id that collides with a local row's id makes Mirror fail on every tick
- Where: existing `Mirror` (`notifications_repo.go:145-152`), now fed by a second producer.
- Scenario: a relayed `id` equals the id of a local-source row. The SELECT filters on `source='cloud_notice'` and finds nothing, so the INSERT fails on the primary key. The whole relay apply then fails on every tick. A hostile main can stall the relay on a satellite this way (its rows are kept, never wiped). The cloud path has the same weakness, so this is not a regression. Local ids may already use a different shape.
- Fix (optional): skip ids that already belong to a non-cloud row inside `Mirror`.

### N1 (nit): the test helper is named `NoticeVersionForTest`
- Where: `internal/pages/sync_notices_relay_test.go:361`.
- Fix: rename it to `noticeVersionForTest`. It is test-only, and the exported style misleads.

### N2 (nit): the help text says "dismissed" for both tills
- Where: `web/help/en/multitill.md`, the "Stays on one till" bullet.
- Detail: the bullet is accurate. Help is English only, and the translated multitill topics will drift. `guard-help-drift` only warns, so this is fine.

## Checked and fine
- Auth: `syncTill` (bearer, lockout, failure accounting) is the same as its siblings. The exempt list and the `TestSyncPullPathsAreExempt` pin are both present. The demo-deny entry is present.
- Role gating: 403 for additional, 409 from a replica main.
- No marks or local rows leak: the wire type is `cloudnotice.Item`, and `RelaySet` is scoped to `cloud_notice`. T4 asserts it on the raw JSON.
- Hostile main is bounded: 256 KiB body, 4 KiB per item, 20-item cap ordered critical first, full `Clean`, and `Mirror`'s 100-row / 256 KiB bound.
- Satellite cloud gate: `enabled()` covers `attach` and the `checkin.go` `?notices=` parameter and `acksWaiting`. `onNotices` is registered only by `attach`.
- Promote and unpair: the reset in `attach` happens before `PurgeExpired`, and `have`/`rev` are sent empty.
- Offline: runs on the pull goroutine, the client timeout is 60 s, and a transport error keeps the set.
- Repo pattern: the only new SQL is in `internal/data`.
- No hardcoded user-facing strings: log lines and machine error codes only.
- The ADR amendments are dated, marked Accepted, and narrow the decisions rather than reverse them (ADR-0007 is respected). The wording needs the H1 adjustment.
- Build passes.

## Re-verify (fix round, same reviewer)

Verdict: approve. All seven findings are FIXED. No blocking regression. Relevant tests pass (`cloudsync`, `cloudnotice`, `data`, `pages`), and `gofmt -l internal/` is clean.

- H1 FIXED: `cloudnotice.CleanRelayed` (`internal/cloudnotice/cloudnotice.go:124`) runs `clean(..., requireFallback=false)`. The en-gb check is the only one skipped (`:192`). The language-tag, title, body and content checks still run for every text. `cleanNoticeItems(..., relayed=true)` (`internal/cloudsync/notices.go`, the `cleanFn` switch) is used only by `ApplyNoticeRelay` (`notices_relay.go:103`). The cloud path still passes `false` and uses full `Clean`. The ADR-0193 amendment and lan-sync.md now name this one exception. Hostile main is still bounded: 256 KiB body, 4 KiB per item (which also limits how many texts one item can carry), the 20-item severity-first cap, and Mirror's bound. CleanRelayed does not require exactly one text, as I suggested, but every text is validated, so this is acceptable.
- H2 FIXED: `RelayHave` (`notices_relay.go:78-88`) hashes the rows the satellite actually holds (`RelaySet`). The stored cursor is gone, with no remaining `notices_version` reference. After notices are turned off and on, the satellite holds no rows, so its version is `n1:`. That differs from the main's version unless the main is also empty, so the full set is sent. The cloud-checkin race also heals on the next tick for the same reason.
  - No re-send loop: `RelaySet` filters only on `source` and `expires_at` and ignores marks, and both sides hash `id:lang:rev`. Scratch test via `-overlay` (no tree change): main has en-gb, en-gb and de rows, one tick, then the satellite's `RelayHave` equals the main's `NoticeRelaySet().Version`. The steady state is therefore `unchanged`.
- M1 FIXED: `relayVersion` (`notices_relay.go:52-58`) hashes `id:lang` with rev, and `TestSyncPullNotices_LangChangeDelivers` covers it.
- M2 FIXED: `sync_notices.go:84-87` ignores an answer with an empty version, and `TestSyncPullNotices_NoVersionAnswerIgnored` covers it.
- L1 FIXED: `sync_notices.go:54-59` logs a keyed `warnPluginSyncOnce` (INFO while the problem is open) and resolves it on a 200. A 404 is not warned.
- L2 FIXED: `PurgeRelayed` (`notices_relay.go:115-123`) is gated on the satellite role or `notices.relayed=1`, not on `featureOn`.
- N1 FIXED: the helper is deleted, with no remaining reference.

Minor notes (non-blocking, new):
- R1 (low): if the main relays an item the satellite's `CleanRelayed` drops, or an item that clock skew makes expire on one side only, the two versions never match. The main then re-sends the full set (at most about 85 KiB) every 30 s, and a "dropped notice" Warn is logged each tick, for as long as the item lives. This is bounded, LAN-only and self-healing at expiry, and a hostile main could cause the same anyway. Accept, or rate-limit the dropped-notice Warn on the relay path.
- R2 (nit): `sync_notices.go:17-23`: the `relayMaxBody` doc comment now sits above `relayRefusedKey`. Move it back above `const relayMaxBody`.
- R3 (nit): `sync_notices.go:85`: the "answer without a version" Warn is not rate-limited. A broken main logs it every tick. It could reuse `warnPluginSyncOnce(relayRefusedKey, ...)`.
- R4 (test gap): no committed test pins the steady state (a second tick gets `unchanged`). `TestSyncPullTick_RelayMarksStayPerTill` would pass even on a full re-send, because Mirror keeps the marks. Consider asserting `RelayHave == NoticeRelaySet().Version` after one tick, including a `de` row.

## CI fix after review (PR sweep, routine `:41`)

`desktop-shell`'s `guard-deadcode-baseline.sh` flagged `cloudnotice.Validate`
as unreachable: `Clean` now validates through a closure, so `Validate` had
only test callers. Fixed by folding both into one unexported
`validate(it, now, requireFallback)` used by `clean` and the tests; the
checks themselves are unchanged (strict path still requires en-gb). The
`cloudsync/notices.go` header now names `cloudnotice.Clean`. Verified:
`go build ./...`, `go test ./internal/cloudnotice/ ./internal/cloudsync/
./internal/pages/ -run 'Notice|Clean|Relay|Valid'`, and `deadcode` over the
guard's non-desktop roots reports nothing in `cloudnotice`/`cloudsync`.
Mechanical refactor, no behaviour change: no second review round.
