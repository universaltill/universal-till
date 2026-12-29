# How a till signs, reported for my. (ut-docs#8963)

Independent review: approved by a1d5f59c21a617b94 at 64c8645af2cc5bfbfc41649c6be30a581bca92a9 and 41892a0f79c5ca2f8ca9ed8b2cbfe8f88fd4aa3c. The cloud's switch `my_signing_state_enabled` (off, per shop) decides whether anything is sent.

One more report of the check-in, `fiscal_signing`, in markets where a shop chooses its signing provider: provider, account proven, real sales on, signing on, off or
paused, the last check, and the state of a signing card. It reads only; no message changes any of it.

| Risk | Held by |
|---|---|
| A secret or an account detail leaves the till | Named fields only: no host, environment, account, proof, serial number, certificate or counter (test with marked values). |
| "Not ready" is said where the till cannot know | `ready` is empty for a signing card, on an additional till and after a read error. |
| A shop that practises looks live | `ready` and `real_sales` are two separate values. |
| The pause is shown too late | The report is part of every check-in, so a change forces one. |
| The cloud keeps an old "ready" | The report is outside the config lists' gate and goes with every full check-in; the cloud drops its copy when one comes without it (tests on both sides). |
| "On" is said where the till cannot know | Settings that cannot be read are reported as `signing: "unknown"` with no provider (test). |

Failing first: `internal/pages` did not compile without the report. After: the named tests of `internal/cloudsync` and `internal/pages` pass. The full suite was not run
locally; CI runs it. Tested with stored settings, not with a real provider or card.

Follow-up after the review of the joined branch (ad3a97d81f805be1e, low): while the signing device is marked as failing the till refuses sales, but the report said signing is "on". It says "failing" now, before off and paused; a read error says "unknown". my. does not know the new value yet and shows "Unknown"; its own sentence follows. The test failed first. Independent review of this follow-up: approved by ad3a97d81f805be1e at 06c69d47d4da1cca62bd53a2c53aeb55a0b2db7b.
