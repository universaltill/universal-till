# 2026-12-02 — tips payee: translated 403, key held by a login user is a 409 (ut-docs#7312)

Pre-flight: till user-visible behaviour: `web/help/en/reports.md` updated (one sentence, reworded in review), no screenshot change (a refusal sentence, no new surface), but the edited `reports.md` re-pins its markdown hash in `web/help/img/manifest.json` (CI `build` caught it: `guard-docs-shots_test.sh`; fixed by `make docs-shots`, PNG re-render noise reverted, only the manifest line committed; `guard-docs-shots.sh` + its `_test.sh` pass); `en.json`: 2 keys added (`reports.tips.payee_forbidden`, `reports.tips.payee_key_held`) with `web/i18n-meta/en.meta.json` entries (English only, ADR-0160); `reference/`: contract `reference/contracts/tips-suggest.md` + ADR-0063 Amendment 1 line in ut-docs branch `docs/7312-payee-key-held`; README: n/a (no claim changed); migration: none; schema/auth: none; review record: here; follow-up: F1 below. Commands: `gofmt -l .` (clean), `go build ./...` ok, `go vet ./internal/data/ ./internal/pages/` ok, `go test ./internal/data/ -count=1` ok, `go test ./internal/pages/ -count=1` ok (full package, 445 s), `go test` i18nmeta, msgfmt, httpx, web/locales, pages/common, ui, problemclass, notify, config, shoptemplate ok, `golangci-lint run ./internal/data/... ./internal/pages/...` 0 issues, guards i18n, i18n-meta, help-topics, help-drift, help-breadcrumbs, help-terms, data-access, no-native-confirm, no-showmodal, fixed-dates, compliance-claims, rtl-logical-css, mail-addresses, core-neutral: all pass.

## What shipped

Branch `fix/7312-payee-forbidden-key-held`.

- `data.ErrPayeeKeyHeldByLogin`: `FindPayee` wraps it (`%w`) when the username `payee:<name>` belongs to a non-payee (login) user. `ensurePayee` propagates it; nothing is reused, renamed or created (fail closed).
- `internal/pages/tips_suggest.go`: the two `worker_allocation` 403s (create payee, suggestions read) are `common.LocalizedError(..., "reports.tips.payee_forbidden")`; `payeeLabelError` maps the key-held error to 409 `reports.tips.payee_key_held`. Both the primary path (`EnsurePayeeAudited`) and the replica path (`FindPayee` on a till that follows a main till) go through `payeeLabelError`, so neither leaves a 500.
- Tests: `TestAuthRepo_PayeeKeyHeldByLogin_7312` (data), `TestPayeeForbiddenIsTranslated_C9`, `TestPayeeKeyHeldByLoginUserIs409_C9` (pages).

## Review (Opus 5.5, combined Tester+Reviewer; author Sonnet)

Verdict: **ship** with the fixes below applied (uncommitted, for the orchestrator).

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | Low | `ensurePayee`'s `ON CONFLICT DO NOTHING` branch re-reads with `FindPayee` and wrapped its error with `%v`, breaking the `errors.Is` chain: a login user that takes `payee:<name>` between the first lookup and the insert gave a 500 instead of the new 409. | **Fixed.** Error kept with `%w`; the "conflict without a row" case is its own error. Race only, no deterministic test (accepted gap). |
| R2 | Low | The create handler's empty-label refusal was still the raw English `label is required`, while the contract now says create refusals are translated sentences. | **Fixed (TDD).** Now `reports.tips.payee_name_invalid` (existing key, "The name is empty or longer than 80 characters."). New `TestPayeeEmptyLabelIsTranslated_C9` failed first with body `"label is required\n"`, passes now. |
| R3 | Low | Help sentence said a sign-in name "uses the same key": "key" is internal jargon for a shop owner. | **Fixed.** Now "If an older till login already holds this name as its sign-in name, the till says so: add a word to the name, for example a surname initial." (wrapped to the file's width). |
| R4 | Info | The suggestions read is an `hx-get`; htmx discards a `text/plain` error body and `app.js` shows the generic `#pos-alert` banner, so the translated 403 sentence does not reach the screen on that route. The create route's `fetch` does show the body for any status < 500 (`reports_tips_suggest.html` `payeeError`), so the 403 and both 409s reach the manager there. The suggest button only renders for a user who can record (`CanRecord`), so the 403 needs a permission removed mid-session. | **Follow-up F1** (show the 403 sentence inline in `#tips-suggest-result`). Not a regression: the old raw text was not shown either. |
| R5 | Info | `payee_key_held` ("A till user already uses this name.") and `payee_name_held` read alike. | Accepted: both tell the manager what to do; the key-held one says to add a word because picking the login user is not the fix. |

Checked and correct: `errors.Is` chain from `FindPayee` through `ensurePayee` / `EnsurePayeeAudited` to `payeeLabelError`; every caller of `FindPayee` / `ensurePayee` (two handler paths, repo-level `EnsurePayee`) stays fail-closed and writes nothing; no 500 left for key-held; meta entries have `description` + `review: standard`, no placeholders (none in the strings); `reports.tips.*` keys are not in a legal namespace; SQL stays in `internal/data`; no fixed date in tests; no `window.confirm`/`showModal`; ut-docs contract and ADR line match the code.

## Tester's verification

- TDD re-checked inline in one turn (file copies to the scratchpad, `git diff` hash compared before/after; tree restored byte-identical): with `FindPayee` back to the plain error, `TestAuthRepo_PayeeKeyHeldByLogin_7312` fails ("is held by a non-payee user, want ErrPayeeKeyHeldByLogin") and `TestPayeeKeyHeldByLoginUserIs409_C9` fails (500, "Something went wrong recording the payout"); with the 403s back to `http.Error`, `TestPayeeForbiddenIsTranslated_C9` fails (body `"worker_allocation permission required\n"`). Restored: all pass.
- The 403 test uses `?lang=xx` (this codebase picks the locale from `?lang=`, not `Accept-Language`): an unknown locale falls back to the English sentence, never the code literal.
- No driven browser run: the change is a response body on two refusal paths; the client code that displays it was read (R4). No e2e run (per-card gate; batch gate runs it).

## Deferred

- F1: tips suggestions `hx-get` 403 shows the generic banner, not the server's sentence (R4). Card to file.
- Left alone (outside the payee area): the same raw `worker_allocation permission required` literal in `internal/pages/reports_page.go` payout/allocation handlers.
