# Code review: per-surface Pay button names, manager rename (ut-docs#8075)

- Date: 2026-12-10
- Card: ut-docs#8075 (universal-till slice S2, PR universal-till#2978; ut-docs slice S1 on branch `docs/8075-pay-button-name`)
- Author: Dev agent (Sonnet)
- Reviewer: Opus 5.5 (`claude-opus-5-5`, independent, different from the Sonnet author)

Pre-flight: help topic `web/help/en/payments.md` (new "Rename a card button") + `tap-to-pay.md` updated, one sentence corrected in review (finding 3); docs-shots n/a (no new screen, button text only; Tester screenshots 360px / 1024x600); reference ut-docs `reference/plugin-manifest.md` `config.button` row updated (tightened in review, finding 1); ADR-0198 + ADR-0235 amendment notes (ut-docs S1), ADR index n/a (no new ADR); en.json key `plugins.settings.error.single_line` → `en.meta.json` updated (English only); manifest struct / cloud mirrors n/a (entry `config` is free-form, no file in `cloud-mirror-files.txt` touched); migrations n/a; README n/a. Deferred: S3 plugin v1.11.0, S4 bundle bump, reader receipt wording (architect open points, on the card).

## What shipped

- `internal/plugins/entry_button.go`: generic entry `config.button` (base `name_setting`, `reader` / `ios` variants), tolerant `ParseButtonConfig` for render, `validateButtonFields` at manifest parse (payment entries only; `name_setting` must be a text, global, `max_len` 1..24 setting of the same manifest). Wired into `validatePermissions` beside `validateTapFields`.
- `internal/pages/pay_button_label.go` + `index_page.go`: `payLabels` per method id: one `ListPaymentEntries` read, one `GetPluginSetting` per entry with a name setting; surface reader > ios > base; stored override shown only when trimmed, non-empty, valid UTF-8, no control rune, ≤ 24 runes; any error → default label.
- `web/ui/pages/index.html`: Pay grid button and Split `<option>` use the label (plain `{{ .Text }}` / `{{ T .Key }}`, html/template escaped); fallback `T .Name`.
- `plugin_settings_fields.go`: declared text settings refuse control runes (422, `plugins.settings.error.single_line`).
- `app.css` `.pay-btn` wraps (`overflow-wrap: anywhere`), help topics, en.json/meta key.
- `payment_methods.name`, `payments.method_id`, receipts, reports: untouched (template button text only).

## Findings

| # | Severity | Finding | Outcome |
|---|----------|---------|---------|
| 1 | **High** (legal, ADR-0198 Apple naming condition) | iPhone rename hole. On the `ios` surface `ButtonConfig.For` inherits the base `name_setting` when the manifest has no `ios` variant, and `validateButtonFields` accepted a tap entry whose `ios.name_setting` names a setting. Either way a manager's text would replace "Tap to Pay on iPhone" on an iPhone build. The Stripe manifest planned for S3 is correct, but the binding rule lived only in plugin data. | **Fixed by reviewer** (TDD: tests red first). Render: `payButtonLabels` drops the name setting on the ios surface for any entry with `config.tap: true` (`plugins.IsTapEntryConfig`, generic, no provider named). Parse: a tap entry with non-empty `button.ios.name_setting` is refused. Tests `TestPayButtonLabels_IOSTapEntryNeverRenamed`, `TestButtonConfig_TapEntryIOSRenameRefused`. ut-docs `reference/plugin-manifest.md` row states the rule. |
| 2 | Medium | `validateTextField`'s new control-rune check ran for a nil decl too, i.e. list/map settings ("keep today's raw text box, unchecked") and undeclared keys. A stored list value holding a tab, re-submitted unchanged, would 422 the whole settings save. Architect scoped it to text-kind decls. | **Fixed by reviewer**: check gated on `decl != nil`; `TestValidateTextField_RefusesControlRunes` now uses a text decl and asserts a nil decl stays unchecked (red before the fix). Secrets are handled in an earlier branch and were never affected (PEM/JSON keys keep newlines). |
| 3 | Low (help accuracy) | Help said "The new name shows the next time the Payment screen opens". `payLabels` is resolved when the sale screen (index page) renders; the payment overlay is a fixed-at-load part of it, so an already-open sale screen keeps the old name. | **Fixed by reviewer**: step 3 now says the name shows once the sale screen is opened again or reloaded. |
| 4 | Low (test false-pass) | `TestButtonConfig_RefusedAtParse` "non-payment entry" uses a fixture carrying `tap: true`, so the refusal came from `validateTapFields`, not the button rule. | **Fixed by reviewer**: added `TestButtonConfig_NonPaymentEntryRefusedWithoutTap` asserting the `config.button is only allowed on a payment entry` error. Passes (the rule itself was correct). |
| 5 | Info | Escaping/XSS: override rendered via `{{ .Text }}` in a `<button>` and `<option>`; no `template.HTML`. `TestPayButtonRender*` asserts `<b>x</b>` → `&lt;b&gt;x&lt;/b&gt;`. | OK |
| 6 | Info | Rune vs byte: host cap `utf8.RuneCountInString` after `TrimSpace`; save path counts runes (`max_len`), labels capped in bytes (128, i18n keys). 24 × "é" accepted, 25 refused (tests). | OK |
| 7 | Info | Cross-plugin setting: `name_setting` checked against the same manifest's `SettingDecl`, and read with the entry's own `PluginID`; another plugin's setting cannot be named or read. Entry keys are unique across plugins (install-time `FindPaymentKeyConflicts`), so the `byKey` map is safe. | OK |
| 8 | Info | Performance: per sale-screen render one extra `ListPaymentEntries` query plus ≤ 1 indexed `plugin_settings` read per entry declaring a name setting (2 for Stripe). Not per button press, not N+1 over catalog rows. | Accepted |
| 9 | Info | Checkout safety: every error path returns the default label; nothing writes; `payments.method_id` / `payment_methods.name` untouched. Other renderers of `index.html` (`buttons_api.go`) render only named button templates, never the pay grid, so a missing `payLabels` cannot break them. | OK |
| 10 | Info | ADR text vs code: ADR-0198 amendment item 3 and ADR-0235 amendment match the code after finding 1. Core neutrality: no provider, entry key or plugin id in core (`guard-core-neutral` ok). | OK |

## Verification (reviewer, personally)

- TDD red re-verified for the reviewer's own fixes: before the fix, `TestButtonConfig_TapEntryIOSRenameRefused` (`err = <nil>`), `TestPayButtonLabels_IOSTapEntryNeverRenamed` (`Text:Tap here` on ios) and `TestValidateTextField_RefusesControlRunes` (nil decl refused) failed; after, all pass.
- `go test ./internal/pages/ ./internal/plugins/ -run 'Button|PayButton|SingleLine|ButtonName|ValidateTextField' -count=1 -timeout 25m`: both ok (202 PASS lines in `-v`, including the Dev's render, resolution, parse-refusal and end-to-end save tests).
- `gofmt -l internal/` clean; `go vet ./internal/pages/ ./internal/plugins/` ok; `golangci-lint run ./internal/pages/... ./internal/plugins/...` 0 issues.
- Guards ok: i18n, i18n-meta, core-neutral, help-topics, help-breadcrumbs, help-terms, compliance-claims, competitor-naming, fixed-dates, rtl-logical-css, private-repo-links.
- Not run here: the whole suite (CI), real touch / screenshots at 360px and 1024x600 (Tester's report).

## Verdict

Approve with the reviewer fixes above. Deferred (on the card, not this PR): S3 Stripe plugin v1.11.0 (`config.button`, two settings, `min_pos_version` = first till tag with this change), S4 bundled-lock bump, reader receipt/report wording (architect open point 1).
