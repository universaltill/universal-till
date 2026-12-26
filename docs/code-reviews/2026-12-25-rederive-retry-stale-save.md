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

## Money review, second pass (same day)

- **Letting go and looking at the mark are one step.** The retry was an
  atomic flag released by a deferred call after the loop had already seen
  "caught up". A re-derive failing in between marked the state and asked
  for a retry while the flag was still held, and the mark then stayed with
  nobody retrying. `rederiveRetry` now reads the mark and releases
  `running` under one mutex, and `start` takes the same mutex.
  `TestRederiveRetry_ASkipWhileTheRetryEndsIsStillRetried` forces that
  order (red before: "stale true, running false, runs 1").
- **A panic in a run restarts the retry.** Before, the recovered panic
  ended the goroutine and the mark stayed. Now the loop lets go and starts
  again; the wait keeps growing across the restart, so a re-derive that
  panics every time is tried at most every 30 s
  (`TestRederiveRetry_GoesOnAfterAPanic`).
- **The retry belongs to the till's background context.**
  `newRederiveSettings` takes `bgCtx`; the waits use `waitOrDone(bgCtx)`
  and each run gets a 15 s context under `bgCtx`. No `time.Sleep`, no
  `context.Background()`. After shutdown it runs nothing and starts
  nothing (`TestRederiveRetry_StopsAtShutdown`,
  `TestRederiveSettings_RetryStopsWithTheBackgroundContext`). The retry
  goroutine is not added to the app's WaitGroup: a run in flight at
  shutdown ends through its context, as a directive-driven re-derive does.
- **The refused save says why.** `respondSettingsSyncError` and
  `respondSettingsSyncPage` answer `common.ErrStateStale` with 503,
  `Retry-After: 2` and the translated `settings.error.refreshing`
  ("Settings are being refreshed. Try again in a moment."), marked as a
  refusal so the card shows it. Every `saveStateThrough` caller in
  `settings_page.go` goes through the first; the import page's currency
  confirmation and the setup wizard's save answer the same key.
  `setup_base_plugins.go` (derived language after a language-pack install)
  only logs, as before: it has no response of its own.
  (`TestSettingsSave_WhileBehindTheStoreSaysTryAgain`: three handlers.)
- **Tests for the surviving mutants**:
  `TestSaveStateThrough_AdditionalTillBehindItsStoreSendsNothing` (the
  refusal on an additional till: no call to the main till, nothing written
  on either), `TestRederiveRetry_RunsUntilCaughtUpWithGrowingWaits` (seven
  runs; waits 2, 4, 8, 16, 30, 30, 30 s),
  `TestRederiveRetry_ALaterSkipIsRetriedAgain` (the release),
  `TestRederiveRetry_OneAtATime`.
- Not done: the 503 was not looked at in a browser; the import page and
  setup wizard answers have no test of their own.

Independent review: pending.
