# Review record: help topic for the German fiskaltrust route (ut-docs#7877, epic #7812)

Date: 2026-12-04. Scope: new `web/help/en/german-fiscal-setup.md` only (no routes, `public: false`; not linked from any screen until the production switch). Text follows the AI legal review record (ut-docs legal-reviews/2026-12-04-de-go-live-adr-0241.md: F2, F5, F6, F8, F10, F12, F15, F16, N8). No compliance claim; the shop's own duties are named as the shop's; the token is described as kept on the till only and the till as built not to send it to Universal Till, to logs or to other tills.

Pre-flight: docs only; English only (ADR-0160); guard-help-topics, guard-help-terms, guard-compliance-claims PASS; internal/manual tests PASS. Reviewed in the combined Tester + Reviewer rounds of #7874/#7877 (run folder reports). Known open: link from the sell/connect screens and a `?` link come with the production switch; docs-shots unaffected (no routes). Verdict: fine to merge.
