# After Cancel, say when the card machine cannot stop a payment (ut-docs#8548)

**Change.** With the card machine off, Cancel showed only "Cancelling..." for minutes. After a requested cancel the waiting panel asks for the progress
at once and has two lines of its own: the machine never took the payment (`not_on_machine`), or the customer is still on it (`on_machine`). Both
name the longest wait (the shop's card wait plus its margin). Neither says anything about a charge: the open tender request alone decides.

Builds on the progress poll of ut-docs#6577 (universal-till#3136) and merges after it.

**Risks.** Display only. No money, no journal row, no plugin call that #3136 does not make already; the poll restarts once at Cancel.

**Merged with main after v0.46.0 (2026-12-26).** Text merged cleanly, but main and this branch both set `module.exports` in `card-reader-picker.js`, so
main's `card-charge_test.js` failed: `promptParts is not a function`. The second block now adds to the exports. In the browser both were separate names.

The waiting panel's attributes are `data-progress-*` since #3136 changed them (html/template escapes `data-on*`).  **Tests.** `e2e/unit/card-progress_test.js`, `e2e/unit/card-charge_test.js`, `card_cancel_lines_test.go`. No card machine and no provider sandbox was used.

**Changed after the independent review (2026-12-26).** After Cancel the plugins answer `cancelling`, also while the machine is off, so the new line was not shown where it was
needed. The panel now remembers the last thing the machine said before (`progressTracker`): a payment the machine never took keeps "does not answer" until the machine
reports it. The memory can be up to 3 seconds old: a machine that took the payment just before Cancel gets the wrong line until its next answer. Each payment starts
with an empty memory (my first version kept it, so a second payment could show the line of the first). Red first: `e2e/unit/card-progress_test.js`.

The Go test no longer looks for names in the script: `e2e/unit/card-progress_test.js` runs the script itself through Cancel.

Independent review: pending.
