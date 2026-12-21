# Review: cloud signing connect topic as a step-by-step guide (ut-docs#8108, slice 1)

- **Date:** 2026-12-11
- **Card:** universaltill/ut-docs#8108 (slice 1; epic ut-docs#7755)
- **Branch:** `docs/8108-cloud-signing-step-guide`
- **Roles:** Dev (Sonnet subagent), Tester + Reviewer (Opus subagent, independent of the author)
- **Pre-flight:** help topic updated (`web/help/en/cloud-signing-connect.md`); en.json / en.meta.json n/a (no template or string change); docs-shots n/a: the page UI did not change, so the existing `web/help/img/en/cloud-signing-connect.png` still matches (per-step shots deferred); other locales n/a (no translated topic exists; Weblate / translated topics only drift-warn); `reference/` n/a (no behaviour change); README n/a; cloud mirror n/a (no file in `cloud-mirror-files.txt`).

## What shipped
Docs only. The "Connect" part of `web/help/en/cloud-signing-connect.md` is now "Connect step by step": one `###` heading per step, one action each, plain words, bold labels copied from `web/locales/en.json` (`settings.fiscal_connect.*`, `settings.fiscal_provider.*`). A short "What you need" replaces "Before you start". The recovery, failure, pausing and audit detail stays below, under "After connecting" / "If the test does not pass". Front matter (id, routes, `public: false`), the testing-only notice and the "does not say your shop meets its legal duties" line are unchanged.

## Verification
- Fact survival: every statement of the old topic (`HEAD~1`) is present or moved (token kept only on this till, never sent/logged/copied; 36-character id under Configuration > CashBoxes; owner PIN and nothing open to choose a provider; test environment only until the add-on reports a live one; "Token stored"; empty token keeps the stored one; Remove token; satellite note; test result lines; permission note; recovery, unsigned-sale, pausing and audit sections verbatim).
- Labels checked against `web/ui/pages/fiscal_provider.html`, `fiscal_provider_connect.html` and `internal/pages/fiscal_provider_connect.go`: **CashBox id**, **Access token**, **Environment** (a radio fieldset; `offeredEnvironments` falls back to sandbox only), **Test environment**, **Owner PIN** (on the save form), **Save**, "Token stored" (chip next to the token label once stored), **Test connection** (only when `canTest`), **Result**, **Choose**, **Connect the signing service** (button on the fiskaltrust card), menu path from `uislot` (`menu.group.administration`).
- Renderer: `internal/manual` renders topics with goldmark + GFM and does no heading post-processing; `###` headings already render in other topics (payments, multitill).
- Guards: `guard-help-topics.sh`, `guard-help-breadcrumbs.sh`, `guard-help-terms.sh`, `guard-compliance-claims.sh`, `guard-competitor-naming.sh`, `guard-mail-addresses.sh`, `guard-private-repo-links.mjs` green; `guard-help-drift.sh` warnings only, none for this topic.
- `go test ./internal/manual/... ./scripts/ci/checkhelptopics/...` ok; `go test ./internal/pages/ -run 'Help|Fiscal|Connect|Manual'` ok. The full `./internal/pages/` run did not finish within 10 minutes in this session (killed by timeout, no failure seen); the change touches no Go code or template, so CI's full run is the gate for it.

## Findings (Reviewer)
| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | major | Steps out of UI order: Step 4 had you choose the provider before Step 5 told you to close the shift / held sale, which choosing requires | Fixed: install add-on → close everything open → open provider page → choose |
| 2 | major | Several steps held two actions (install + open page + choose; type PIN + Save); choosing the provider (owner PIN + **Choose**) was implied, not a step, though Test connection fails with "not the provider chosen" without it | Fixed: split into one action per step (14 steps), explicit "Choose the service" step with skip note |
| 3 | minor | Token location stated as fact ("In the same CashBox in the portal, copy the access token") though not verified against the portal docs (not reachable from this session) | Fixed: softened to "belongs to the same CashBox", plus "if you cannot find it, ask the signing service's support"; confirming the portal location is deferred |
| 4 | minor | Last step did not say the button may be missing (shown only when the add-on can be tested) | Fixed: one sentence added |
| 5 | minor | Troubleshooting list lacked two result lines the page can show (`step.provider_inactive`, `step.http_status`) | Fixed: two bullets added |
| 6 | info | "Recovery card" wording: the card's heading on the page is "Send recovery receipt" | Accepted: unchanged pre-existing text, outside this slice |

No certification/compliance claim, no competitor naming, no invented portal menu names (Configuration > CashBoxes is the existing `account_id.help` string).

## Deferred (follow-ups from the BA note, epic ut-docs#7755)
- Stripe guide (plugin + my. Stripe Connect; where to find the key / reader id).
- SumUp guide (plugin repo; API key / reader pairing).
- "Where do I find the Reader ID" per provider in `card-readers.md` + helpLink on the add-reader form partial.
- Per-step screenshots (docs-shots crops per heading).
- Printers and other hardware connect screens: inventory them.
- Cloud-stored keys (my.universaltill.com vs till): product decision for the owner.
- Confirm the access token's location in the fiskaltrust portal from their own docs and name it exactly.

## Verdict
Ship (docs-only), after the fixes above.
