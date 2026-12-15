# Code review: card-reader picker Confirm label on two lines (ut-docs#8262)

- Date: 2026-12-15
- Repo / branch: universal-till, `fix/8262-reader-confirm-label` (worktree `ut-wt-8262`)
- Scope reviewed: the staged diff (`git diff --cached`), 6 files, +82 / -22
- Reviewer: independent reviewer agent (Fable 5.2), reading the diff cold; no source file edited, nothing committed

## What shipped

The Confirm button in the "Which reader?" picker used one sentence ("Pay %s on %s").
In a narrow panel the generic `.pay-btn { overflow-wrap: anywhere }` broke it letter by letter.
The change makes the label two centred lines:

- line 1, bold: `card_reader.pick.confirm_pay` ("Pay %s")
- line 2, smaller (.85rem, weight 400): `card_reader.pick.confirm_on` ("on %s"), clamped to two lines with an ellipsis

Files:

- `web/locales/en.json`, `web/i18n-meta/en.meta.json`: old key `card_reader.pick.confirm` removed, two new keys with description, review, placeholders, max_length
- `web/ui/partials/card_reader_picker.html`: two `<span>`s rendered with `printfBDI`; `data-label-pay` / `data-label-on` replace `data-label`
- `web/public/card-reader-picker.js`: `line()` builds one span per line from DOM nodes; `setConfirmLabel(btn, amount, name)`
- `web/public/app.css`: column flex button, whole-word wrapping, line clamp; the `max-width: 480px` forced-column media query is removed, `flex-wrap` now decides side by side or stacked; Back basis 8rem to 9rem
- `e2e/tests/card-reader-picker-6566.spec.ts`: new O5 geometry test at 360 / 480 / 720 px

## Rule check (repo CLAUDE.md)

| Rule | Result |
|---|---|
| No hardcoded strings; keys in `en.json` | Pass. `guard-i18n.sh` green (run by me) |
| Every key has meta | Pass. `guard-i18n-meta.sh` green. New keys, not a placeholder change on the old key, as the rule asks |
| English only in a code PR | Pass. No other locale touched; `ar`/`fa`/`tr` in the repo never held the old key |
| RTL logical CSS | Pass. `guard-rtl-logical-css.sh` green; only `min-inline-size`, `max-inline-size`, `min-block-size`, `text-align: center` |
| No new font sizes | Pass. `.85rem` is already used 51 times in `app.css`, including the sibling `.card-reader-kind` |
| No innerHTML of shop data | Pass. JS uses `createElement` + `textContent`; the server side goes through `printfBDI`, which escapes format and argument |
| Touch target 44px | Pass. `min-block-size: 56px` kept on both buttons; measured 56 to 81 px |
| No orphan reference to the removed key | Pass. No other template, Go file, help topic, Android string or e2e spec uses `card_reader.pick.confirm` or `data-label` |

## Findings

### Medium

**M1. The e2e test does not cover three things the card asks for: German (long text), RTL and 200% zoom.**
O5 runs English only at 100%. The "whole words" check is `overflow-wrap != 'anywhere'`, which tests a CSS value, not the behaviour, and nothing asserts that the ellipsis really happens.
I checked these by hand in a standalone harness (below) and they pass today, so this is a test gap, not a defect. A later CSS change could break RTL or zoom with the suite still green.
Suggested: one more O5 case with `dir=rtl` (`fa` is in the repo) and one with the root font size at 200%, and replace the CSS-value check with a real one (reader line is at most two line boxes and `scrollHeight > clientHeight` for the long name).
Status: open, for the Dev or a follow-up line on the card.

### Low

**L1. The translator note for `confirm_on` does not say what "on" means.**
"on %s" is a sentence fragment. The description says where it sits ("second, smaller line ... under the amount") but not that it continues line 1 and means "the payment is taken on this reader". A translator who sees only this key can pick the wrong preposition. Suggested description: "Second, smaller line of the Confirm button. Continues the first line (Pay <amount>): the payment is taken on this card reader. The placeholder is the reader's name, which can be long."
Status: open, one-line meta edit.

**L2. `line()` is shadowed inside `showChecking`.**
`showChecking` declares `var line = document.createElement('p')`. It does not call the new top-level `line()` helper, so nothing breaks, but the next edit there can trip on it. Rename the helper (for example `labelLine`).
Status: open, nit.

**L3. The server-rendered two-span markup has no test of its own.**
`onPickerSwapped` rebuilds the label in JS right after the swap, so O4/O5 only ever see the JS version. `internal/pages/card_readers_page_test.go` does not assert the two span classes for the default row. A one-line `strings.Contains` on `class="card-reader-confirm-pay"` and `class="card-reader-confirm-on"` would pin it.
Status: open, small.

**L4. Side by side starts at exactly 344px of row width.**
12rem + 9rem + .5rem gap = 344px. From 344px up to about 400px the two buttons share a row and Confirm is only 192px wide, so a long name shows as "on Front counter / wireless card reader...". It is legible and passes every check; noted so nobody is surprised. The CSS comment does not say why Back went from 8rem to 9rem.
Status: accepted.

**L5. CSS leftovers.** `font-weight: 700` on `.card-reader-confirm-pay` repeats `.pay-btn`; `display: block` on `.card-reader-confirm-on` is overridden two lines later by `display: -webkit-box`. Harmless.
Status: accepted.

### Information

- **Truncated name on a money button.** A long reader name is cut on the button, so two readers that differ only at the end look the same there. The selected row above still shows the full name with a tick, and the accessible name of the button keeps the full text, so this is acceptable.
- **Other languages.** The local `ut-translations` checkout holds the old key in English only, so no existing translation is lost. The two new keys show English until Weblate delivers them (ADR-0160).
- **Working tree differed from the index during the review.** `git status` showed `MM web/public/app.css`: the working copy was back at the HEAD version while a Playwright run (`card-reader-picker-6566 -g O5`) was active in the worktree, which looks like the Tester's revert check. I reviewed the index blob `b6f903985`. Before committing, confirm the status is `M ` again and not `MM`.

## Extra verification (done by me)

- `go build ./...`, `go vet ./internal/pages/ ./internal/httpx/`: clean
- `go test ./internal/pages/ -run 'CardReader|Reader'`, `./internal/i18nmeta/`, `./internal/httpx/`: pass
- `guard-i18n.sh`, `guard-i18n-meta.sh`, `guard-rtl-logical-css.sh`: pass
- Standalone Playwright harness (scratch folder, staged `app.css` exported with `git show :web/public/app.css`, no repo file touched): 5 label cases (short, long name, long hyphenated single token, German, Persian RTL) x 4 widths (280, 360, 480, 720) x 2 zoom levels (100%, 200%) x 2 engines (Chromium, WebKit), 80 renders per engine.
  - Tap target at least 56px everywhere
  - Reader line never more than two lines; ellipsis shown, also for an unbroken 45-character name
  - Reader line 13.6px against 18.4px for the amount line; amount line bold
  - No overflow of the button in any case; RTL renders mirrored and centred
  - Accessible name is "Pay £2.50 on Counter 1" in both engines (the space between the two spans is kept)
  - Amount line wraps to two lines, by whole words, only for the German case at 200% zoom and 280 to 360 px: acceptable
  - One page overflow (60px) at 200% / 280px came from my invented long Back label, not from this change
- Revert check: the same harness against the HEAD stylesheet gives 3 to 5 reader lines at one font size (18.4px for both), so O5's `onLines <= 2` and `onSize < paySize` assertions fail without the fix, as claimed.

Not verified by me: the O5 e2e spec itself (the worktree was in use by the concurrent Playwright run, and a second run would clash with it); a real device (S710, tablet).

## Pre-flight

Pre-flight: `en.meta.json` updated; `web/help/` n/a (no topic quotes the Confirm label; `card-readers.md` only names the "Which reader?" list); docs-shots n/a (the `card-readers` shot is the settings page, not the picker); `reference/` n/a; README n/a; review record: this file; follow-ups M1, L1 to L3 to go on the card.

Also checked: no real shop or client name in test data ("Front counter ... TESTS710 upstairs annexe" is invented); no secrets; no new file write or path handling (the two recurring bugs do not apply: no Go code changed).

## Verdict

Approve. No blocker. M1 (test coverage for RTL / zoom / real wrap check) and L1 (translator note) are worth doing before the commit since both are small; L2 and L3 can ride along or go on the card.

## Post-review update (final pass)
Fixes applied after this review: helper renamed confirmLine (L2), meta wording + max_length 32 (L1), Go test pins both spans (L3), O5 asserts text-overflow ellipsis. Fresh Reviewers and Testers re-checked the final diff (7 files): approve, e2e 14/14, guards green. Open follow-up (M1): RTL and 200 percent zoom cases in the suite. go test ./internal/plugins hangs in TestMain on the Mac, unrelated to this diff.
