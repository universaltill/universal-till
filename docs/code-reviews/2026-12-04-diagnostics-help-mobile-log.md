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
