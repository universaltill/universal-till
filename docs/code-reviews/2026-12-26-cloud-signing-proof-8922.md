# Real sales need a proven cloud signing account (ut-docs#8922)

Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.

## What was wrong
In Germany the sales gate (ADR-0048) asked one question about the signer: is the "configured" mark on? An owner can set that mark by hand. So a shop with a cloud signing account could take real sales with a test account, with an account that never signed anything, or with none. Seen on a running till (Android emulator, build of 7f12e88d): no internet, made-up account, mark set by hand, real sales on: the sale was recorded.

## What changed
- `internal/fiscal/provider_proof.go`: the proof record and the gate's extra condition. While a cloud account is the active provider, a real sale needs the mark **and** a complete proof: start receipt accepted **and** one ordinary sale signed with complete evidence, both with the production account in use. Missing proof = "never configured": hard block, no owner override.
- `internal/pages/fiscal_provider_proof.go`: how the till earns, clears and checks the proof.
  - Start receipt: **Test connection** passed and the queue is `ready` or `initial_operation_sent`, not in failed mode. An unknown queue state does not count.
  - Self-test: the first approved sale after it with signature, transaction number, counter, log time, algorithm and the serial number of the TSE. Refunds and zero totals do not count.
  - The mark is set by the till only for a production proof. A sandbox proof is kept for display.
  - Cleared: another account, environment, provider or country; account removed; this till starts, or becomes the main till, without that account on its disk. A new token for the same account keeps it. An unreadable disk changes nothing.
- Failing mark (ADR-0226 Decision 3): set only for a proven shop, and only by the provider's own answer: a refused credential, or a queue out of service in the answer to a recovery receipt. A connection test shows the last known queue state, so that state never stops a shop. Never for a timeout, missing internet or a server error: in such an outage the shop goes on selling, each sale declared as not signed. Cleared by a healthy test or a signed sale.
- Provider choice, environment, status and proof keys are refused in the settings editor, in the additional till's settings call and as a cloud directive. Before, only `fiscal.signing_provider.<cc>` was refused, and only in the editor.
- Connect page: shows the two steps, and warns before removing the account of a live shop that real sales stop.
- `fiscal.LiveForRealSigning`: one answer for screens that say "not ready for real sales".

Turkey, shops with another provider or none, and shops that do not take real sales keep their rules.

## Found in review of 10faf56c and fixed
- An additional till gets the mark and the proof from its main till, but never the signing account. Its gate was open, and every real sale there would have been recorded as an outage. Now it takes no real sale, refund or cash movement and says that the main till can. Practice mode is unchanged. Signing through the main till does not exist; it needs its own card and an ADR amendment (ADR-0226 Decision 7, ADR-0251).

## Risks
- **Known limit:** a proxy that answers 403 while the owner presses Test looks like the provider's refusal and marks a proven account as failing. A later passed test or signed sale clears it.
- **Known limit:** a German shop with provider "none" and a hand-set mark is still let through, as before. #8924 (the per-shop switch) is meant to close this.
- **Known limit:** the German plugin keeps the queue state per till, not per account (ut-docs#8956). After a change of account an old "ready" could be taken for the new account's start receipt. The self-test still stops it: that needs a sale signed by the new account.
- A restored backup or a new main till must do both steps again before real sales. This is intended: the account is not on that till.
- The gate reads three more local settings per sale, and the tender reads the account file, only for a shop with a cloud account.

## Tests
- Red first for the gate (seven of eight proof cases let the sale through, and the override lifted a missing proof) and for the Connect page.
- The tests in `fiscal_provider_proof_test.go` were written before the code but first run together with it. So six deliberate mistakes were tried: account not compared, failed mode ignored, sandbox sets the mark, evidence not checked, any failure marks failing, start without the account. Each made a test fail.
- Everything ran against a fake signer. No call to fiskaltrust was made, sandbox or production.
- Outage of a proven shop with real sales on (unreachable, failed mode, server error): every sale is recorded and declared as not signed, the proof stays, and the next sale after it is signed again.
- **Android emulator** (arm64 debug build, no tablet; made-up account, no internet), upgraded over the state a user of the old build could have forged: at start the till took the mark back and emptied the proof. The real sale was refused (5 sales before and after). Setting the mark by hand again did not help. Writing the proof or the environment by hand was refused (400). With real sales off it sold again (tender 0.23 s and 0.13 s).
- All guards of `ci.yml` pass, except four that this Mac cannot run (python yaml, qemu-arm, a parent commit, pull request text).
- Run before the commit: the signing-proof, connect and fiscal tests in `internal/pages`. The full runs of 10faf56c ended after its commit: `internal/pages`, `internal/data`, `internal/fiscal` and `web` pass; `internal/plugins` (no file changed there) hit the 40 minute limit on an overloaded Mac, so CI has to show it. Not run: `-race`, docs screenshots.
