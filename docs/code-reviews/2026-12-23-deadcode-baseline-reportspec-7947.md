# 2026-12-23 deadcode baseline: reportspec functions the cloud calls (ut-docs#7947)

Scope: `scripts/ci/deadcode-baseline.txt` only, +8 entries, in its own PR as
`guard-deadcode-baseline-growth.sh` requires (ut-docs#3406).

What: `reportspec/` is the shared report engine (ADR-0280), a nested Go module
the cloud requires by tag, the same arrangement as `catimport/` (50 entries in
this list for the same reason). The whole-program `deadcode` pass starts from
the till's own roots, so a function of the module that only the cloud calls is
listed as unreachable:

| Function | Who calls it |
|---|---|
| `AssistantDatasets` | cloud: the assistant's report tools |
| `Builtin`, `BuiltinByID` | cloud: report builder home, assistant report list and run |
| `CanonicalDefinition` | cloud: storing and serving a shop's report definition |
| `EntryConfig` | cloud: signing a `report` plugin entry |
| `PrintStylesFor` | cloud: report builder |
| `DerivedParts` | cloud: report builder and feed |
| `Presets` | cloud: report builder home, assistant |

Each was checked by search in the cloud change that goes with the till change
(non-test call sites: 1, 2, 4, 2, 1, 2, 6, 3 in that order).

Finding: false positives, not dead code. The till change itself removes the
functions that had no caller outside tests (`reportspec.BuiltinFor`,
`reportlib.Money`, `reportlib.BuildRollup`, `ReportDefinitionsRepo.Get`,
`AggregateCache.Builds` moved to a test file) and calls `HasLoader` where the
library checks a dataset, so none of those is baselined.

Verdict: approve. No behaviour change; the entries are inert until the
feature PR lands. Reviewed by the author of the till change only (a list of
eight names, each with its call sites counted); no separate reviewer run.

Pre-flight: baseline-only change, no secrets, no UI.
