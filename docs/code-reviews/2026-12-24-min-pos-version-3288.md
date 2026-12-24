# min_pos_version is compared with the real till version (ut-docs#3288)

**Bug.** The installer compared a plugin's `min_pos_version` with the fixed text `2.5.0`, so a plugin made for a newer till was installed on an older one.

**Change.** `refuseOnOlderTill` (`internal/plugins/min_till_version.go`) runs on the verified manifest at marketplace install and update, and at file import, before
the live folder is touched. Own message key, no retry offered. A till build that is not a plain release number is never refused.

**Nobody loses updates on v0.45.0.** Public catalogue read on 2026-12-24 (27 listings), minimums from each repo's `origin/main`:

| Minimum | Plugins |
|---|---|
| `1.0.0` (placeholder, no till ever had it) | No Sale 1.1.0, FAQ 0.2.4, Webhook 1.2.1, Demo Card Terminal 1.1.2, QR Pay 1.1.4, themes Buttons Left, Midnight and Screen Top 1.0.4; tax-tr 0.1.1 |
| 0.30.11 to 0.37.1 | UK VAT 1.4.0, ZVT 0.1.1, Epos Now import 0.2.0, AI Assistant 2.6.1, Stripe 1.14.1, SumUp 1.13.0, Germany Fiscal 0.16.4 |
| 0.43.0 | Appointments 0.5.0, Teya 0.4.2 |
| the release line the pack was built for, or `1.0.0` | language packs (`tools/build_bundle.py`) |
| not installed on tills | cloud channels (Shopify, Demo channel) |

The card planned to release the first group again before this check. Reading exactly `1.0.0` as "any till" makes that unnecessary.

**Risks to check**
- The minimums were read from the repos, not from the signed bundles in the marketplace; the versions match the catalogue.
- A new plugin that adds a manifest field an old till does not know still fails there with "failed verification": the signature is checked first.
- The catalogue sends no minimum (`minHostVersion` is empty), so an older till is still offered the update and then refuses it. Filling it is cloud work.

**Tests** red first: `min "0.45.1" on till "0.45.0": <nil>, want refused true`; `update for a newer till: err = <nil>, want ErrTillTooOld`.

Independent review: pending.
