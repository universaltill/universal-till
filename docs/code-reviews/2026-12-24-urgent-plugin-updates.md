# Urgent payment plugin fixes install by themselves (ADR-0284)

**Date**: 2026-12-24. **Independent review**: pending.

## What changed
- `internal/plugins/urgent.go`: reads the marketplace's urgent list and decides on the downloaded, verified manifest (same id, exact version, payment type, newer, our publisher signature, till new enough, no added permission).
- `internal/pages/plugin_urgent*.go`: the loop, the state (`plugin_urgent.state`, this till only), the notice on Plugins.
- `internal/switchgate`: holds back changing requests for the seconds of a switch. `WasmRuntime.TryHoldPlugin` does the same for calls into the plugin.
- `internal/data/plugin_open_payment_repo.go`: payments and refunds of a plugin without a final state.
- An additional till follows the main till as before, but switches an urgent payment version only while idle.
- A manager's rollback is remembered. Status bar chip, texts, help, changelog. No migration.

## Risks to check (payments, code that installs itself)
- **Gate in front of every changing request** (`init.go`). A request waits at most 20 seconds and then goes on. Look for a long-running request that would keep the gate from closing (the update then only waits), and for money moved outside a request or `tillRestartBlocker`.
- **What counts as open**: `tillRestartBlocker` plus the payment leg journal (every state that is not final) plus any tap payment that waits for a manager, of any provider.
- **Going back**: health means installed, not marked broken, module loaded, tender still there. It does not prove that the provider answers.
- **Trust**: without the publisher key in the build, or without `publisher_signature` on the release, nothing installs. Both are missing today, so shops only see the notice.
- **Additional till**: it checks that the module compiles before the switch, but has no return step of its own afterwards.
- **Footer chip**: the urgent text replaces the ordinary plugin-update chip and keeps its class, so the footer-chip guard (ADR-0193) sees no new chip. It is a state (something waits), not an event.
- A dev build (`devplugins`) accepts the id prefix alone, as in ADR-0266.

## Tests
- Red first: `internal/switchgate` (`undefined: Gate`). The code in `internal/pages` and `urgent.go` was written before its tests; the tests were then checked by breaking the code: gate, second look after closing, open payment, rollback memory, publisher check, additional till, failed version. Each break made a test fail. Removing the permission check in `urgent.go` alone does not fail the page test, because the installer's own consent check refuses too; `internal/plugins/urgent_test.go` covers it.
- Not done: a real till, a real card machine, a real power cut during the switch, browser tests and screenshots.
