# A signing service gets its time (ut-docs#8922)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.**

## What was wrong
Seen on 2026-12-27 with a real sandbox account. A signer's host counts as a network permission only while the shop has chosen that provider. The till read this when the add-on was loaded or a permission changed, not when the provider was chosen. So every call to the service, a sale too, was stopped after 2 seconds until the next restart. The connection test passed its health check, then lost the answer to the start receipt, and the screen said that the answer was unexpected.

## What changed
- The network time of a signer is read for every `fiscal.*` call.
- Test, Recover and start receipt may take 30 seconds, because one press can send up to four requests. A closed day or a cash movement may take 10 seconds, like a sale. A sale keeps its 10 seconds.
- A call stopped by its own deadline is "The service did not answer in time". For a sale it counts as an unreachable service, so three in a row pause signing.

## Risks
- The provider's documentation names no answer time; it says to send the request again under the same id. The numbers come from the sandbox.
- One more read of the permissions per signing call.
- Closing a shift during an outage can wait up to 10 seconds per record.

## Tests
Seen failing first, then passing: provider chosen after loading, a stopped call, a service that needs 5.5 seconds.
