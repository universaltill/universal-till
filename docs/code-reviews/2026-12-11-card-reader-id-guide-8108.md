# Review: where to find the Reader ID (Stripe, SumUp), ut-docs#8108 slice 2

Pre-flight: docs-only change (help topic + docs-shots topic hash); no Go, template or locale change, so build/lint/unit gates are unaffected. Guards run locally: guard-docs-shots, guard-help-topics, guard-compliance-claims, guard-competitor-naming, guard-mail-addresses, guard-help-terms, guard-help-breadcrumbs, guard-fixed-dates, guard-private-repo-links, `go test ./internal/manual/` — all pass.

## Scope
- `web/help/en/card-readers.md`: new section **Where to find the Reader ID**, numbered one-action steps per provider (Stripe internet readers; SumUp Solo), placed before **Your own terminal**.
- `web/help/img/manifest.json`: topic hash re-pinned (sha256 of the English topic; fa/ar/tr fall back to it). The screenshot depends only on the UI, which did not change.
- No helpLink added on the add-reader form: the page heading already carries `{{ helpLink "card-readers" }}` and the partial is swapped in under it, so a second link to the same topic would be redundant.

## Independent review (different model: Sonnet reviewer; author Opus orchestrator, one-file docs fix [no-subagent: one help-topic file])
Findings and outcome:
1. MAJOR — section inserted mid-flow, splitting the page-wide internet paragraph from its context. Fixed: moved directly before "Your own terminal".
2. MAJOR — SumUp steps promised that a partner/support pairs the reader, and stated unsourced facts. Fixed: only sourced facts remain (ID from pairing, code runs out after 5 minutes, ut-docs `reference/card-reader-matrix-2026-11.md`); owner pointed to SumUp's own Solo help; till says it cannot pair yet.
3. MINOR — Stripe menu path and registration-code step stated as fact. Fixed: "usually under Terminal", search fallback, "follow Stripe's own reader setup guide".
4. MINOR — steps holding several actions. Fixed: split into one action per step.
5. MINOR — incomplete list of non-cloud SumUp readers. Fixed: "for example Solo Lite or Air".
6. NIT — none needed.

Verified by the reviewer: every UI label matches `en.json` and the partial, including the provider labels "Card (Stripe)"/"Card (SumUp)" from the plugin manifests; the example `tmr_` id passes the plugin's check and the field pattern; the re-pin is correct.

## Not verified
The provider portals could not be reached from this session (docs.stripe.com and developer.sumup.com blocked). The Stripe Dashboard location of readers is hedged; someone with a Stripe account should confirm it. SumUp gives a non-technical owner no in-till way to pair a Solo today; that is the attach flow designed in ut-docs `reference/ux-card-readers-attach-flow.md`.
