# Code review: categories two-way sync (ut-docs#7848, 2026-12-04)

- **Reviewer**: Sonnet 5.5 (combined Reviewer, independent of Dev and Tester). No real Shopify call, nothing committed.
- **Scope**: uncommitted diff of this worktree for ut-docs#7848 (ADR-0244).
- **Pre-flight**: read-only review plus the fixes below; gofmt, vet and affected package tests re-run by the Reviewer; full gate was run once by the Tester (cat-tester-report.md).
- **Verdict**: APPROVE. Additive omitempty fields only; round trip and omitted-when-empty tested.

## Findings
None. Four optional fields on Listing (category_source, also_in, category_legacy, category_notes); older hosts ignore them. Merge this PR before the plugin so its go.mod replace can be replaced by the real pseudo-version.
