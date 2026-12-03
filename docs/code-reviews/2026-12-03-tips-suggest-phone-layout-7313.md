# Review: tips suggestion card on a phone-width card (ut-docs#7313)

- **Change**: `web/public/app.css` (`#tips-suggest-card` becomes an
  `inline-size` container `tips-suggest`; `@container tips-suggest
  (max-width: 32rem)` turns each row into a 2-column grid — name + amount on
  one line, the action cell full-width below, full-width button, reuse note
  `display: block` only under `:not([hidden])`; `.tips-suggest-name` /
  `.tips-suggest-act` get `overflow-wrap: anywhere` at every width),
  `web/ui/partials/reports_tips_suggest.html` (classes `tips-suggest-table`,
  `tips-suggest-name`, `tips-suggest-act`, `tips-payee-note`;
  `data-cards="off"` on the table), new test
  `internal/pages/tips_suggest_phone_layout_7313_test.go`, allow-list entry in
  `internal/pages/basket_container_css_test.go`, surface hashes in
  `web/help/img/manifest.json`.
- **Author**: Sonnet subagent. **Tester**: subagent (found D1, since fixed).
  **Reviewer**: Opus 5.5 subagent (a different model from the author), one
  round, in a detached worktree at the WIP commit.
- **Pre-flight**: help topic → n/a (`web/help/en/reports.md` §"Suggest from
  staff logbook" describes what Use / Create payee and use do, never the
  card's layout; prose still accurate); `make docs-shots` → n/a for pixels (no
  docs-shots spec renders the suggestion card — it needs a plugin
  suggestion), surface hashes refreshed and `guard-docs-shots.sh` passes;
  en.json / en.meta.json → no key added or changed; `reference/` → n/a (no
  behaviour change); README → n/a; RTL → logical properties only
  (`guard-rtl-logical-css.sh` passes).

## What shipped

The suggestion card's table has no `<thead>`, so `table-cards.js` never
marked it `t-cards` and the phone card rules never applied: at 390px the
3-column table outgrew the card (page `scrollWidth` 408 > 390) and squeezed
the action buttons to ~96px wide / 107px tall. The card is now a size
container; below 32rem of its own width each row is a grid block. Wider cards
(1024x600 till: card ~872px; 1280x800) keep the table, numerically identical
to the pre-fix build per the Tester.

## Review checks

- **Containment side effects**: `container-type: inline-size` applies
  size/layout/style containment, so the card becomes the containing block
  for `position: fixed`/`absolute` descendants. The card's descendants are a
  table, buttons and two spans — no dialog, popover or fixed element. The
  confirm it opens is `UT.confirm` → the shared `#ut-confirm` in the layout
  (`till-confirm.js` never inserts next to the opener), outside the card.
  The card sits in normal block flow inside `#tips-suggest-result` (not an
  intrinsically sized flex/grid item), so inline-size containment cannot
  collapse it. No paint containment, so nothing new is clipped.
- **`data-cards="off"`**: `table-cards.js` `skip()` returns true for it before
  any annotation. Today the table has no thead so it was skipped anyway; the
  attribute keeps it out of the phone card rules if a thead is ever added.
  Claim accurate.
- **Cascade**: `#tips-suggest-card …` selectors (1,1,x) beat the later
  generic `table.table, .card table` rules (0,1,1) at line ~4985, including
  their `overflow: hidden` (overridden to `visible` so the full-width
  button's focus ring is not cut; Tester saw the ring unclipped at 390).
- **Dark theme**: only `var(--border)` is new; error/note colours come from
  existing tokens (Tester: dark 390 PASS).
- **Status/lock reachability, showModal, native confirm**: untouched;
  `guard-no-showmodal.sh`, `guard-no-native-confirm.sh` pass.
- **Strings**: none added; `guard-i18n.sh` passes.
- **Intermediate widths** (my own Playwright check, static page with the real
  app.css and the rendered partial, card widths 500–900px): block layout up to
  a ~578px card, table from ~618px; in the table range "Create payee and use"
  wraps to two lines at word boundaries (screenshot at 620px), no mid-word
  breaks, table `scrollWidth == clientWidth` at every width.

## Findings

| # | Sev | Finding | Disposition |
|---|---|---|---|
| D1 | High (Tester) | An unbroken 60-char name in the reuse note overflowed the card at 320–390px (page horizontal scroll). | Fixed: `overflow-wrap: anywhere` on `.tips-suggest-act` (outside the container block). Reviewer mutation: removing it fails the test at line 81. |
| R1 | Nit | `overflow-wrap: anywhere` also lowers the action column's min-content in the desktop table layout, so a very long single-word button label (some locale) could break mid-word at card widths just above 32rem instead of widening the column. English checked at 620–900px: word-boundary wraps only. | Accepted: the alternative was overflow; German render not checked (no ut-translations overlay here). |
| R2 | Nit | Inside the container block `.btn` gets `display: flex` at specificity (1,2,0), which would beat `.btn[hidden]` (0,2,0) if one of these buttons were ever hidden. | Accepted: the card's JS never hides its buttons. |
| R3 | Nit | The Go test is a text/regex check of the CSS, not a layout check; layout was verified by the Tester's driven run (390/360/320/1024/1280, RTL, dark). | Accepted: same shape as the other app.css tests in `internal/pages`. |

## TDD re-verification (reviewer, in the worktree)

Reverted only `web/public/app.css` and `web/ui/partials/reports_tips_suggest.html`
to `origin/main`:

```
--- FAIL: TestTipsSuggestCard_NarrowLayout_7313 (0.01s)
    tips_suggest_phone_layout_7313_test.go:23: the table needs class tips-suggest-table and data-cards="off", got "<table class=\"table\">"
    tips_suggest_phone_layout_7313_test.go:31: action cell "<td>" must carry class tips-suggest-act
    tips_suggest_phone_layout_7313_test.go:31: action cell "<td class=\"muted\">" must carry class tips-suggest-act
    tips_suggest_phone_layout_7313_test.go:41: the reuse note span must carry class tips-payee-note, got "<span class=\"muted\" role=\"status\" data-tips-payee-note hidden>"
    tips_suggest_phone_layout_7313_test.go:47: app.css must declare `#tips-suggest-card { container: tips-suggest / inline-size; }`
    tips_suggest_phone_layout_7313_test.go:50: marker "@container tips-suggest" not found
FAIL
```

Restored (`git checkout HEAD -- …`, `git status` clean):

```
--- PASS: TestTipsSuggestCard_NarrowLayout_7313 (0.11s)
ok  	github.com/universaltill/universal-till/internal/pages	0.151s
```

D1 mutation (only `.tips-suggest-act { overflow-wrap: anywhere; }` emptied):
`tips_suggest_phone_layout_7313_test.go:81: app.css needs .tips-suggest-act { overflow-wrap: anywhere; } outside the @container block` → FAIL; restored.

## Gate run (reviewer)

- `go vet ./internal/pages/` — ok
- `go test ./internal/pages/ -run 'Tips|Container|AppCSS|Table' -count=1` — ok
- `go test ./internal/pages/ -count=1` (full package) — ok (476s)
- `guard-rtl-logical-css.sh`, `guard-docs-shots.sh` (41 topics fresh, 713
  surface files), `guard-i18n.sh`, `guard-help-topics.sh`,
  `guard-no-showmodal.sh`, `guard-no-native-confirm.sh` — pass

## Not checked

German / longest locale (no ut-translations overlay), real RTL locale pack
(forced `dir` only), real touch hardware (Tester: emulated).

## Verdict

**Approve.** No blocking findings; D1 fixed and pinned by the test; R1–R3
accepted nits, no follow-up cards needed.
