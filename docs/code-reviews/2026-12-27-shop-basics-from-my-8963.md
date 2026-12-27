# Currency and where reports are kept, from my. (ut-docs#8963)

Independent review: **approved** for the currency guard at 9fa2e849a0ddef868c72d3d9b793be6c0a72a608; its three low findings are fixed and approved at 47581784936855e989b32e46105c738d96fd5b95 (last section). A second reader, a417dd10f0d999d01, read the non-test code at 2c084da6489e814302499557a5cfee91dce1cf80 and approved it, without running tests. The refusal of "cloud only" came after that and is approved with 7ad2b97bcea2ac695edfc1c2bc719319318719a2. ADR-0295 (Proposed) amends the till-only rule of ADR-0147 §1, except for "cloud only". The cloud asks for the report `shop_basics` only while `my_shop_basics_enabled` is on for the shop.

`set_shop_currency` and `set_report_storage` run on the main till only.

| Risk | Held by |
|---|---|
| Recorded amounts change their meaning | Refused once a completed or voided sale exists, or a joined till's sale waits in quarantine, and while one is open, being paid or on hold (tests, for each way to change it). |
| A sale starts between the check and the change | The sale and parked-sale checks and the write are one database transaction. The cashier's and the kiosk's engine stay locked until the new currency runs, so a scan waits (tests, with the reviewer's race tests). An order from outside the shop holds its own lock. |
| A joined till has sales the main till does not know | With each pull a joined till says whether it is idle: no open, parked or unsent sale. The main till refuses, and names the till, unless every joined till said so in the last 70 seconds. An offline till, or one too old to say it, counts as not idle (tests, one with a real pull). |
| The next check-in flips the currency back | The cloud's earlier currency is marked as settled in the same write (test). |
| Two code paths write the currency differently | One guard, `changeShopCurrency`, for my., the check-in rule, both forms of the Settings page, an additional till's Settings page and an import. The Settings page had no sale check before (ut-docs#8984). The first-run wizard is not covered: nothing can have been sold before it. |
| The till deletes its own reports after a change from my. | "Cloud only" does that (the daily clean-up removes what the cloud has confirmed, except the newest and highest Z of each kind), and not every plan keeps records in the cloud for the full legal time. The till refuses it from the cloud (`shopbasics.error.cloud_only_at_till`, test); it stays a choice at the till. |
| Reports leave the till without a plan | "both" needs the same entitlement check as the card on the till; "till" always works (test). |
| A repeated message writes twice | Same value: applied, nothing written, no second audit row (tests). |

Known limits:
- A joined till that opens a sale after it said it was idle keeps selling in the old currency until its next pull; that sale arrives in the old currency. The gap is the time since its last answer: up to 2 seconds when it answers the question at once, up to 70 seconds when it does not.
- A currency message has no end date. A main till that was offline for weeks still applies it, under the same guard.
- A shop with sales can no longer change its currency in Settings. That is wanted; there is no way round it on the till.

The currency list carries the decimals the shop would have, so the cloud can record both.
Failing first: the types and the handlers were missing. After: the focused cloudsync, pages and i18n runs pass. No full suite locally; CI runs it. No real shop or cloud was used.

Low findings after the approval, each with a test that failed first:
- A joined till without a name did not stand in the way. It does now, and the refusal shows its id.
- A sale that was voided before the main till had it did not count as unsent. It does now. Such a sale is never sent, so that till keeps the currency locked.
- A change sent by a joined till waited for the tills twice (up to 4 seconds), close to that till's own limit of 5 seconds. It waits once now, as does the Settings page.
