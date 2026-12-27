# How a till signs, reported for my. (ut-docs#8963)

Independent review: **pending**. The cloud's switch `my_signing_state_enabled` (off, per shop) decides whether anything is sent.

One more report of the check-in, `fiscal_signing`, in markets where a shop chooses its signing provider: provider, account proven, real sales on, signing on, off or
paused, the last check, and the state of a signing card. It reads only; no message changes any of it.

| Risk | Held by |
|---|---|
| A secret or an account detail leaves the till | Named fields only: no host, environment, account, proof, serial number, certificate or counter (test with marked values). |
| "Not ready" is said where the till cannot know | `ready` is empty for a signing card, on an additional till and after a read error. |
| A shop that practises looks live | `ready` and `real_sales` are two separate values. |
| The pause is shown too late | The report goes with the first check-in after its content changed. |
| The cloud keeps an old state after the shop moved to another country | Not held: the till then sends nothing and the cloud keeps the last one. Moving a shop with sales is not possible today as far as I know: unverified. |

Failing first: `internal/pages` did not compile without the report. After: the named tests of `internal/cloudsync` and `internal/pages` pass. The full suite was not run
locally; CI runs it. Tested with stored settings, not with a real provider or card.
