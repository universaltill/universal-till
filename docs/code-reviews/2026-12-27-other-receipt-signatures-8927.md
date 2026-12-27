# The till keeps the signatures of receipts without a sale (ut-docs#8927)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.**

## What changed
- New table `fiscal_other_receipts`: start receipt, zero receipt, day closing and cash movement, each with number, queue, time and signature list as the provider sent it (contract 1.27.0). Nothing changes or deletes a row.
- The answer of a signer to a status or record question may be 256 KB instead of 4 KB. Before, a long answer counted as no answer.

## Risks
- Which signatures the provider puts on these receipts is unverified until the sandbox run.
- A cash movement is asked once. When its answer is lost, the till has no copy of its signature; the provider has it.
- The table is in the till's backup, not in a sync between tills.

## Tests
Seen failing first, then passing: all kinds, a long answer, the same receipt twice, nonsense from an add-on.
