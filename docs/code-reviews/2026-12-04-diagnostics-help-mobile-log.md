# Diagnostics help topic + mobile recent-events ring (2026-12-04)

Scope: new help topic `diagnostic-mode`, "?" on the Diagnostic mode card points at it;
`internal/logging/ring.go` (bounded, data-free warn/error ring) shown on tills with no log file.

Findings / checks:
- Privacy: the ring stores level, component and a constant error class only; message text never enters it.
  Component must match `^\[?[A-Za-z_.-]{1,32}[\]:]` (no digits/spaces), else `app`. Per-subject Problem keys are deliberately ignored (they can embed ids). Tested with prices, product and customer names.
- Bound: 200 entries (oldest evicted) and 16 KiB of rendered text; both tested.
- Surfaces: shown only when `logging.FilePath()==""`; manager-only card, unchanged gating.
- i18n: en.json + en.meta.json only; `log_off` described and removed from the shrink-only baseline.
- Open: no native Share sheet (Copy only); a Share button needs Android/iOS bridge work, follow-up.

## Tester + Reviewer pass (combined, independent)

- Finding (important, fixed): ring component was taken from the formatted message, so `Warnf("%s: ...", "Latte")` stored `latte`; the redaction test only used a multi-word name and so passed falsely. Component now comes from the format literal; regression test `TestRing_ComponentNeverFromArguments` fails on the old code, passes now.
- Accepted: error class matches substrings like `500`, so a price can be misclassified as `http_5xx` (a constant, leaks nothing).
- Verified: caps (200 entries, 16 KiB), mutex-guarded add/snapshot, Copy button handled by app.js `[data-copy-target]` (no inline JS, CSP-safe), ring shown only when `logging.FilePath()==""`, help topic + `?` link, i18n/meta baselines; guards, build, vet, plugins/logging/pages tests green. Not driven visually (no device/browser).
- Pre-flight: guards run; shellcheck n/a (no scripts changed).
