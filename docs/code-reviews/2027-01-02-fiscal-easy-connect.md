# fiskaltrust easy connection, till part (version 1, sandbox)

**Independent review: pending.** This record is by the author of the change.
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

## To confirm

- The audit says `"source":"my"`; the contract says `"from_my"`.
- The actor of a change from my. is `system`; the contract says "owner in my.".

## Tests

Written first and seen failing. Go: `internal/pages/fiscal_easy_connect_test.go`,
`internal/fiscalconnect`, `internal/cloudsync`; a marker key is searched for in pages,
logs, audit and errors. Browser: `e2e/tests/fiscal-easy-connect.spec.ts` at 1024x600,
1280x800 and phone size, left to right and right to left, keyboard only, double tap.

Found in the pictures and fixed: the card under the pointer turned green and looked
like the chosen one.

Open: no run against the real cloud or the fiskaltrust sandbox. The picture record of
the manual topics `cloud-signing-connect` and `hardware-tse` needs the Linux run.
