# Card plugins against the real sandboxes: four till faults (2026-12-26)

Branch `fix/8546-sandbox-till`, card ut-docs#8546. **Independent review: approved** (2026-12-26, second round, at `1e798c373248e975722d149ffe295c7f3d62312b`).

A v0.46.0 till with the SumUp and Stripe plugins was driven through its own
screens against both providers' sandboxes. The money agreed in every case. These
faults were in core.

| Fault | Fix | Test (failed first) |
|---|---|---|
| A plugin whose `net:` or `tcp:` permission was allowed after it had loaded kept the 2 s limit of a plugin without network, until the next plugin sync. Its first payment was cut off: Stripe took 10.00, the till said "may have been charged". | Grant and revoke re-read the permission (`WasmRuntime.RefreshNetworkTime`). | `TestPluginGrant_NetworkTimeFollowsAtOnce` |
| ADR-0266 gives every payment plugin the page key `setup`; the install check refused the second one. | A page in `payments.providers` owns no menu key: skipped in `validatePageEntryKeys`, `FindPageKeyConflicts` and `loadMenuEntries`, like `docs`. | `TestPersistManifest_TwoPaymentPluginsWithASetupCard` |
| With two card plugins Find readers said that no payment plugin is installed. | The form asks which one; Add sends it back. | `TestReaderSettings_FindAsksWhichProviderWhenThereAreTwo` |
| A refused card (SumUp `payment_failed`, Stripe `generic_decline`) did not say that nothing was charged, although the plugin had the provider's proof (`not_charged`). | New text, only with that proof. | `TestTenderDeclineKey_FailedOnReaderSaysNotChargedOnlyWithProof` |

## After the merge with v0.46.2

- Main had none of the four fixes. Only the screenshot record conflicted.
- Each fix was switched off by itself on the merged code (twelve places, the review fixes included); its test
  failed every time and passes with the fix.
- The other places that grant a permission (the Allow card of a payment plugin,
  Tap to Pay) grant only the payment service and the phone's own reader. Neither
  sets the network time, so they need no refresh. One case is left for a later
  card: a signing provider's sandbox address counts only while that provider is
  selected, so changing the provider or environment changes the network time at
  the next plugin sync. It is not a payment.
- Added: the manual says that Find readers can ask for the provider, and the
  changelog names the fixes.

## Sandbox run repeated after the merge with PR 3188

2026-12-26, code of 8b9edb39e (the same files as this branch on main 76e5346dd), next to v0.46.2, Stripe 1.16.5 and SumUp 1.14.7.

- Internet permission allowed late, 0.5 s more network delay: v0.46.2 stopped the Stripe payment after 2 s and
  locked the sale; this code waited 10.8 s and it was approved, charged once.
- Refused cards at Stripe and at SumUp: "Nothing was charged", and both providers show no charge.
- Stripe and SumUp together: Find readers asks for the provider, and a payment with each was approved. Teya and Dojo
  together: both setup cards are drawn; v0.46.2 refuses the second plugin.
- Not tried: a physical card machine, a live key, a Pi.

## Review findings (first round, on 67edddf7e)

| Finding | Change |
|---|---|
| A failed read of the permissions (browser gone, database busy) took the network time away from a working card plugin. | The read no longer stops with the request, and a failed read keeps the last good value, in the plugin sync too. `TestRefreshNetworkTime_AFailedReadKeepsTheTime`, failed first. |
| The new text named the card machine, but the payment may fail before it, or on a phone. | "The payment did not go through. Nothing was charged. ..." |

Look at:

- A marketplace install grants `net:` at the first install, so the first fault
  needs a permission that was allowed later (imported file, older row, switched
  off and on again).
- `loadMenuEntries` no longer keeps a setup card in `MenuPlugins`: `/ext/setup`
  no longer resolves to it. The card is drawn from `ListPageEntries`, which is unchanged.
- `TestCardReaders_RelayProviderIsNotInTheTypedForm` now reads the typed form
  only; it read the whole page, where Find readers may offer that provider.
