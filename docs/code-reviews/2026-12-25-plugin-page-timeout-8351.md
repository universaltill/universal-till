# Plugin pages: 5 s on Android, and an honest message at the limit (2026-12-25)

Branch `fix/8351-plugin-page-timeout`, from `dcbef5b23`. ut-docs#8351.
Independent review: pending.

## Why

Android and iOS run plugins in wazero's interpreter. Measured with the booking
calendar and scaled to a tablet (an estimate, not measured on a device), a busy
week takes 2.7 to 3.0 s and saving a booking 2.6 s. The limit was 2 s. The
booking was saved within about 0.9 s, then the call was stopped and the page
said "That didn't go through ... try again": the way to a double booking.

## What changed

1. `internal/plugins/wasm_runtime.go`: `ui.view.ask` and `ui.action.ask` have a
   deadline floor of 5 s when the platform is Android or iOS. It only widens
   (a plugin with a network permission keeps its 10 s) and applies to asks
   raised by core only, not to published or scheduled events. The page layer's
   own bounds are unchanged: 5 s for a page or a button, 2 s for a panel drawn
   with a core screen. So a panel still loads within 2 s or is left out.
2. `internal/pages/plugin_view.go`, `pluginview/document.html`: an action that
   ended because its time ran out shows `plugin.view.action_unsure` and a
   Reload link instead of `plugin.view.action_failed`. On a page the link loads
   the page again and keeps its query (the chosen day); in a panel or the
   sell-screen overlay it redraws that box only, so the sale stays. Without
   JavaScript the message stands above the page, also when the page cannot be
   drawn again. This holds on every platform, not only on Android.
3. A call that surely never ran (module not loaded, no free call slot: new
   `plugins.ErrNoCallSlot`) keeps "That didn't go through".
4. `wasm_runtime_ask_log_integration_test.go`: `syscall.Dup2` does not exist on
   Linux arm64; `unix.Dup2` does, and on macOS too.

New texts are in English only; the other languages come from Weblate and show
the English text until then.

## A slow page cannot delay a sale or a card payment

- Call slots: a page never takes the slot kept free per plugin and overall.
  `TestPageAsk_SlowPagesNeverDelayASale_8351` runs the most slow pages an
  Android till allows (seven, in the interpreter, with seven more waiting) and
  then makes the tax, charge, receipt, signing, authorize, refund and cancel
  calls in the plugin whose page is slow. All start at once.
- Event bus: `AskPlugin` runs the plugin without the bus lock.
  `TestPageAsk_SlowPageHoldsNoBusLock_8351` reloads the plugins and makes a
  tax call while a page runs.
- Limits: `TestPageAsk_OtherEventsKeepTheirDeadline_8351` lists every other
  event class on five platforms.
- Both proofs were checked by taking the protection away: each test then fails.

## Known limits, not changed here

- A slow page uses the processor for up to 5 s instead of 2 s. No slot or lock
  is held, but the tablet has fewer free cores in that time.
- A plugin's own ordinary events (`sale.completed`, `payment.<key>.requested`,
  `fiscal.order.start`) share the one ordinary slot with its page on Android.
  The first two are queued and wait up to 5 minutes. `fiscal.order.start` is
  best effort, runs in the background and never blocks the sale; it can now be
  missed when the signing plugin's own page is slow for longer than that
  event's limit. A signing plugin with a network permission already had 10 s
  for both.
- One statement of a plugin's own database can run up to 3 s and a second call
  of the same plugin waits for it. Before, the 2 s limit ended it sooner.
- A long task (a job) that fails keeps its own messages.

## Tests

Red first: the four Android and iOS deadlines ("2s, want 5s"), the message
tests, and `GOOS=linux GOARCH=arm64 go vet ./internal/plugins` ("undefined:
syscall.Dup2"). Changed on purpose: `failingAnswer` in `plugin_view_test.go`
now returns a plugin's own error (it was a time-out), and
`TestPluginView_HtmxActionTimeoutKeepsForm_3879` expects the new message.
A browser test in `e2e/tests/plugin-views-4378.spec.ts` runs a real plugin
past the limit and follows the Reload link.

Full `go test ./...` on a Mac: all packages pass except two tests that compare
a contract file with a neighbouring `ut-docs` checkout; the one on that machine
is out of date and this branch does not touch those files. golangci-lint: 0
issues.

The manual's screenshots: the surface record is refreshed because no picture
shows this message. `web/help/en/plugins.md` changed too, so the guard asks for
one `make docs-shots` run on Linux (it refuses to run with macOS fonts). Still
to do, for example with the release's other help changes.

Not driven in a browser: the Reload link in a panel and in the sell-screen
overlay (covered by Go tests of the answers), and nothing ran on a tablet.
