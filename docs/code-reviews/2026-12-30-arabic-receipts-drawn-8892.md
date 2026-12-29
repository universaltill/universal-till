# Arabic and Persian receipts are drawn on the till (ut-docs#8892, slice A1)

Branch `feat/8892-arabic-receipt-raster`. Built by Claude Sonnet, tested by a separate agent, reviewed by Claude Opus 5.6. ADR-0294.

## What ships

- A print job with Arabic-script text is drawn as a picture on the till (`internal/print/drawn.go`, `textraster/`) and sent as `GS v 0` bands. Every other job is byte-identical to before.
- Drawn: receipt, refund, invoice, credit note, failed-refund slip, designer sample, printer test page, backup key. Still text (`Doc.TextOnly`): X, Z, shift, library and cloud reports, until slice A2.
- Embedded font (Vazirmatn 33.003, OFL-1.1), one new dependency (`go-text/typesetting` 0.3.5), a copy of `x/text`'s bidi core.

## Findings

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | high | CI's `guard-deadcode-baseline.sh` fails: three functions in the copied `core.go` and `bidilevel.Levels` were unreachable from product code, and a PR may not extend the baseline. | Fixed: the four are gone (`Levels` is now a test helper). File header and `THIRD-PARTY-NOTICES.md` name the omission. The `.golangci.yml` exclusion is no longer needed and is removed. |
| B1 | medium | After an Arabic label the Unicode rules reorder digit groups: a phone number printed as another number, date and time swapped, `SIG==` as `==SIG`, `@shop` as `shop@`. | Fixed: `internal/print/numberorder.go` puts a left-to-right mark in front of such values. |
| B2 | low | Marks above the letters were cut off on the first row of a job and after a logo. | Fixed: the canvas grows upwards (`Canvas.raise`). |
| B4 | low | The speed test compared a wall-clock median with 150 ms and could fail on a busy runner. | Fixed: fastest of 20 renders under 500 ms, plus at most 100,000 allocations (measured 8.6 ms, 29,981). |
| R2 | medium | Printers with 512 dots cut 64 dots off the right edge, where every Arabic line starts. There is no margin or setting; the help says only "80 mm". | Open: paper-width card (slice C), and check the model before a pilot. |
| R3 | medium | The print deadline stays 10 to 15 s. A 40-line receipt (about 25 cm) is fine; a drawn job over about 1.3 m can be cut off on a slow printer. | Open: planned in A2. |
| R4 | low | Dates in Arabic-Indic digits (`٣٠/٠٩/٢٠٢٦`) and percentages (`%5`) keep the order the Unicode rules give. Which form a Qatari reader expects is not decided. | Open: question for the Arabic reader (slice D). |
| R5 | low | ADR-0294 is still Proposed, and calls the bidi core a copy without naming the omission. | Open: must be accepted before merge (ADR-0007). |

### B1 in detail

Left edge of the paper first:

| Typed | Before | After |
|---|---|---|
| `هاتف: +974 4444 1234` | `1234 4444 974+ :هاتف` | `+974 4444 1234 :هاتف` |
| `… المالي: 2026-08-15 10:31` | `10:31 15-08-2026 :المالي …` | `2026-08-15 10:31 :المالي …` |

Marked: numbers side by side, numbers grouped by anything but one decimal, time or date separator, numbers with Latin letters, and values that start or end with a symbol. Not marked: a single plain number, a percentage, Arabic words. Amount cells do not go through it. Accepted side effect: two unrelated numbers side by side, or a range such as `5-10`, read left to right.

### Checked and accepted

- **Backup key drawn:** safe. It has no Arabic, so it is laid out left to right; the alphabet has no I, L, O or U; the key carries a checksum and is read back without regard to spaces and line breaks. About 4 % of key lines wrap onto a second row with every character kept.
- **Hostile text:** 20,000-letter fields with alternating scripts, brackets, isolates and marks draw in under 0.2 s with at most about 210 MB allocated in total, or fall back to text at the 2 m cap. All text becomes dots, so no field can send a printer command. The fallback log line holds no receipt text.
- **Copied and vendored files:** `bracket.go` and the rest of `core.go` equal `x/text` v0.45.0 apart from header and package clause; licence identical; font checksums match the notes; `go mod tidy` changes nothing.
- **Unicode test file:** 154 kB trimmed copy, runs in the normal test job (at least 2,000 cases required). No size guard applies.
- **Screenshots:** two of the eight were compared with main by pixel and differ only in a few edge dots.

## Verification

- Broken on purpose, seen red, restored: ten breaks of the B1 and B2 fixes and twelve of the original code (mirroring, label over amount, sanitiser, bold total, sub row, trigger, `TextOnly`, panic text in the log, 2 m cap, amount order, bracket pairing, `RenderJob` wiring).
- `go test -race ./internal/print/...`, `go build ./...`, `go vet` (print, pages), `gofmt`, `golangci-lint` 2.14.0 on `./...`, `gen-licenses -check`: clean.
- `CGO_ENABLED=0` builds: linux/arm v7, linux/arm64, windows/amd64.
- Guards run: deadcode-baseline, core-neutral, i18n, data-access, fixed-dates, help-drift, help-topics, help-terms, compliance-claims, competitor-naming, rtl-logical-css, emoji-font, docs-shots.
- Whole `internal/pages` package with `TZ=UTC`: green (660 s).
- Not run here: `guard-mail-addresses.sh` and `guard-help-breadcrumbs.sh` (need bash 4), `shellcheck` (no script changed), the Android build, any real printer, Pi or tablet.

Pre-flight: help topic updated (`printing.md`, `designer.md`, screenshots); README n/a (no claim about receipt languages changed); `en.json` n/a (no new text); ADR index updated (0294, Proposed); `ut-docs/architecture/receipt-printing.md` still calls bitmap printing a follow-up, deferred → with the last PR of #8892; licences and notices updated; follow-up cards named above, to be filed by the orchestrator.

## Verdict

Merge after the fixes in this branch, once ADR-0294 is accepted, the owner has confirmed the font licence, and CI is green.
