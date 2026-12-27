# Currency and where reports are kept, from my. (ut-docs#8963)

Independent review: **pending**. ADR-0295 (Proposed) overrides the till-only rule of ADR-0147 §1. The cloud asks for the report `shop_basics` only while `my_shop_basics_enabled` is on for the shop.

`set_shop_currency` and `set_report_storage` run on the main till only.

| Risk | Held by |
|---|---|
| Recorded amounts change their meaning | Refused once a completed or voided sale exists, and while one is open or on hold (tests). |
| The next check-in flips the currency back | The cloud's earlier currency is marked as settled in the same write (test). |
| Two code paths write the currency differently | One function, `switchShopCurrency`, for the check-in rule and for my.; the older tests of that rule pass unchanged. |
| Reports leave the till without a plan | "cloud" and "both" need the same entitlement check as the card on the till; "till" always works (test). |
| A repeated message writes twice | Same value: applied, nothing written, no second audit row (tests). |

The currency list carries the decimals the shop would have, so the cloud can record both.
Failing first: the types and the handlers were missing. After: the focused cloudsync, pages and i18n runs pass. No full suite locally; CI runs it. No real shop or cloud was used.
