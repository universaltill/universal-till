# A skipped settings re-derive is retried; a save cannot write stale values (2026-12-25)

Branch `fix/rederive-retry-stale-save`, on top of
`docs/code-reviews/2026-12-25-settings-rederive-read-fault.md` (a re-derive
whose read fails changes nothing). Findings M4 and L5 of that change's money
review.

## The gap (M4)

After a skipped re-derive the settings store can hold values the in-memory
`RuntimeState` does not (a pull from the main till or a cloud directive wrote
them; the read that should have applied them failed). Two consequences:

1. Nothing tried again: the new values stayed unapplied until the next pull,
   directive or save.
2. `common.SaveState` rewrites EVERY state key from memory. The next
   Settings save of any field would have written the old values back over
   the new ones in the store.

## What changed

- `internal/pages/common/state.go`: `MarkStateStale(store, bool)`,
  `StateStale(store)`, `ErrStateStale`. `SaveState` refuses while the state
  is behind its store. Keyed by store, so several stores in one process (the
  tests) stay apart.
- `internal/pages/init.go`: a skipped re-derive marks the state as behind the
  store and starts `retrySkippedRederive`: one goroutine per re-derive
  function, first wait 2 s, doubling to 30 s, a fresh 15 s context per try,
  until one run has read the store. A run that reads the store clears the
  mark. The goroutine uses `logging.RecoverAndLog`.
- `internal/pages/settings_sync_proxy.go`: `saveStateThrough` refuses on the
  same mark before anything is written or sent to the main till.
- `internal/pages/currency_decimals_in_force.go` (L5): the two start loops
  wait with `waitOrDone` and stop trying once the context is over (the
  refusal is returned at once, not after ten seconds of sleeps).

## What the operator sees

A Settings save during that time fails with the handler's usual "could not
save" answer. No own message was added. In practice the window is the time
the database stays unreadable plus one retry wait.

## Risks for the reviewer

- The retry never gives up while the state is behind the store (30 s
  between tries). On a database that stays broken this is one failed read
  every 30 s and one error line each.
- The mark is in process memory: a restart clears it, and the start reads
  the store afresh.
- Writers that do not go through `SaveState` / `saveStateThrough` (single
  key `Settings.Set` calls, `/api/settings/upsert`) are not refused; each
  writes its own key only, not the whole state. Not audited one by one.
- The retry runs the whole re-derive (engine config, window mode push) from
  a background goroutine, as the pull loop already does.

## Tests

Red first, all three: `TestRederiveSettings_SkippedRederiveIsRetried`,
`TestSettingsSave_WhileBehindTheStoreWritesNothingStale`,
`TestCheckCurrencyDecimalsAtStart_ReturnsAtOnceWhenTheContextIsOver` (slept
9.8 s before the fix). The first version of the fix kept one process-wide
mark; an earlier test's retry then blocked the next test's, which is why the
mark is keyed by store.

Independent review: pending.
