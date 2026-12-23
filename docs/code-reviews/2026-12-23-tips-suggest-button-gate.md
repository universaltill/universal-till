# Review record: tips "suggest" button only with a permitted plugin; core names no plugin there

Date: 2026-12-23. Owner order (2026-12-23): the staff-records plugin of epic ut-docs#3691 is dropped; nothing specific to it stays in core.
Dev: Fable 5.2. Reviewer: Opus 5.5, independent, read-only.

## Change
- Reports > Tips: the suggest button was always drawn and its label named one plugin. It is now drawn only when a subscriber of `tips.suggest.ask` holds `events:receive` and the granted `payout:suggest` (`EventBus.HasPermitted`, `CanSuggestTips`). The generic hook, the permission, the suggestion card and payee creation are unchanged.
- i18n: keys `reports.tips.suggest_btn` and `reports.tips.suggest_title` replaced by `reports.tips.suggest_plugin_btn` and `reports.tips.suggest_plugin_title` (new keys so no old translation survives); `en.meta.json` updated.
- Help topic `web/help/en/reports.md` updated; `make docs-shots` rerun in a Linux container (4 `reports-payees` PNGs and `manifest.json`).
- Test fixtures renamed to generic plugin ids and table names (plugindb, plugin data delete, data lifecycle, retention by country); behaviour and assertions unchanged.
- One review record that covered only the dropped plugin deleted; its mentions removed from mixed records; the deleted repo removed from `scripts/ci/guard-private-repo-links.mjs` (same edit in ut-translations, the files stay byte-identical).

## TDD
`TestTipsTab_SuggestButtonOnlyWithPermittedPlugin` written first and seen red (all three subtests: button present with no plugin, present without the grant, old label), then green.

## Findings and triage
| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | medium | Help still said "With no such plugin ... it shows No suggestions" | Fixed |
| 2 | low-medium | `HasPermitted` counts a subscriber left over from a plugin disabled after load (the bus never unsubscribes; `AskPermitted` asks the same no-op handler), so the button can stay until restart and then shows "No suggestions". Not a security matter | Accepted for this change; follow-up: the runtime sync should drop the previous generation of subscribers |
| 3 | info | One render site (`renderTipsTab`), both POST re-renders use it; no other reference to the removed keys in templates, JS, Go, e2e, Android, other locales or baselines; renamed fixtures weaken no test | No action |

## Gate
gofmt clean; `go build ./...`; `go vet` and `go test` for `internal/plugins`, `internal/db/plugindb`, `internal/pages`, `web/...`; every guard of the ci.yml build job run locally (armv7-seccomp needs qemu: CI only; sdk-hostfns run against the ut-docs branch of the same change); docs-shots guard fresh. Full `go test ./...` left to CI (the Mac was loaded).

cloud-mirror:none (no mirrored file changed).

## Verdict
Approve with fixes; fix 1 applied, 2 recorded.
