# fiskaltrust easy connection, till part (version 1, sandbox)

**Independent review: done, 2027-01-02. Result: ship.** The reviewer did not write the code. The first round, on `6e3182c93`, asked for seven changes. The second round, on `2878e107b`, confirmed all seven.

Checked: who may open and use the pages, the order of checking, saving and testing, changes made at the same time, a choice from my., where the key is kept, time limits, and the page at 1024x600, 1280x800 and phone size in both text directions.

Ran: the Go tests of the touched packages (for `internal/pages` the signing and settings tests), the race detector on the connection tests, and the browser test in Chromium. In WebKit everything passed except the keyboard test, because Tab skips links there by default. A tap also works when the till is opened by a network name.

Not run: the full Go suite, the real cloud, the fiskaltrust sandbox, a real device, and a build with a signing card driver. The manual's picture record needs the Linux run.
Contract: ut-docs `architecture/fiskaltrust-easy-connect.md` at `78a4c123`, ADR-0298.
Card ut-docs#9084.

## Card wording

An admin opens Fiscal / TSE provider on the main till, taps fiskaltrust, taps the
CashBox and sees a tick and "Connected". No id, key or PIN. The owner can also pick
the CashBox in my.; the main till then connects by itself or says why not. Test
environment only, and only for shops the cloud switched on.

## How

- `internal/fiscalconnect`: the two cloud calls. No redirects, https only, size
  limits. A key opens only with this till's shop, device, request and CashBox.
- `connectPickedCashbox` (`internal/pages/fiscal_easy_connect.go`) is the one function
  for a tap and for the directive `connect_fiscal_provider`. Order: no open shift or
  sale, key from the cloud, the same checks again, clear the proof if the account
  changed, save, provider and environment, audit, connection test.
- Today's page stays when the cloud does not offer it, for an additional till, with
  sign-in off, and for a live connection.
- A change at the till sets a mark. While it is there every directive is refused
  (`replaced`). The first check-in that started after the change removes it. No clock
  is compared. A choice made in my. between the change and that check-in is refused
  too; the owner taps again.
- From my. live signing that is proven is never changed (`change_at_till`); if the
  till cannot tell, it says no.
- "Applied" means saved. my. learns "Connected" from the till's signing report.

## Mirrored file

`internal/pages/testdata/shop_setup_answered.json` (`till-shop-setup-answers`) has the
new directive. The copy in ut-cloud must get the same change.
`internal/fiscalconnect/testdata/fiscal-credential-v1.json` is a byte copy of ut-cloud
`internal/hpke/testdata`.

## After the first independent review

The review asked for changes. All seven are made, each with a test that failed before:

1. Every POST of these pages checks that the form comes from the till's own pages.
2. The change mark is read before the key is asked for and compared before anything
   is written, for a tap too. Typed save, remove, provider change and the last part
   of a tap hold one lock.
3. The last test result is marked as "other account" before the new account is saved,
   by tap and by hand. If that cannot be written, nothing is saved.
4. The change mark and the notice from my. are written by the till only.
5. The till waits 30 seconds for the key. No answer in time has its own sentence.
6. Leaving a card that was set up, or a live or proven account, for another provider
   asks for the owner's PIN. From my. the answer is `change_at_till`.
7. The audit says `"source":"from_my"`. `"actor":"owner in my."` is inside the entry:
   the actor column takes only users of this till, so it stays `system`.

Result codes agreed with the cloud: `busy` and `not_available` are new there. No answer
from the cloud becomes `provider_unavailable`. my. needs a sentence for the two new ones.

## Tests

Written first and seen failing. Go: `internal/pages/fiscal_easy_connect_test.go`,
`internal/fiscalconnect`, `internal/cloudsync`; a marker key is searched for in pages,
logs, audit and errors. Browser: `e2e/tests/fiscal-easy-connect.spec.ts` at 1024x600,
1280x800 and phone size, left to right and right to left, keyboard only, double tap.

Found in the pictures and fixed: the card under the pointer turned green and looked
like the chosen one.

Open: no run against the real cloud or the fiskaltrust sandbox. After the review the
manual's pictures were made again in the Linux container: none changed because of this.
