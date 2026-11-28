# Review: removed-online till stays linked (ut-docs#7305)

Pre-flight: gofmt, go vet ./internal/tills ./internal/pages, targeted tests, i18n/i18n-meta/help guards green.

**Shipped:** `internal/tills/reconcile.go` new state `removed_online`: a local till in the account's
removed_tills and seen/enrolled inside the 24 h stale-after window stays listed, no Remove; at >=24 h
unseen (or never seen) it becomes an Old entry. en.json + en.meta.json keys, help topic sentence,
`RemovedOnlineIDs` exposed on the Other tills tab data.

**Review (Opus, fresh agent) findings:**
- Roster template does not yet render the tag/hint (template owned by the parallel #7304 run) — accepted, hand-off recorded in notes-b.md (important, open).
- ADR-0222 section 10 says removed rows are labelled Old entry: amendment text queued in notes (ut-docs) — open.
- Help topic stale — fixed. Hint wording (way back = pair again with a new code; "seen recently") — fixed.
- Ambiguous account list test — added. Future-dated last-seen — accepted.

**Tester (Sonnet, fresh agent):** new tests red with the logic reverted, green with it; package tests and guards green.

Verdict: logic approved; UI rendering and ADR amendment deferred to the orchestrator.
