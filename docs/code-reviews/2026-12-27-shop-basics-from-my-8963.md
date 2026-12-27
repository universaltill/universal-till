# Currency and where reports are kept, from my. (ut-docs#8963)

Reviewer: a417dd10f0d999d01 read the non-test code at 2c084da6489e814302499557a5cfee91dce1cf80 and approved it; no tests were run by the reviewer. The refusal of "cloud only" came after that. ADR-0295 (Proposed) amends the till-only rule of ADR-0147 §1, except for "cloud only". The cloud asks for the report `shop_basics` only while `my_shop_basics_enabled` is on for the shop.

`set_shop_currency` and `set_report_storage` run on the main till only.

| Risk | Held by |
|---|---|
| Recorded amounts change their meaning | Refused once a completed or voided sale exists, and while one is open or on hold (tests). |
| The next check-in flips the currency back | The cloud's earlier currency is marked as settled in the same write (test). |
| Two code paths write the currency differently | One function, `switchShopCurrency`, for the check-in rule and for my.; the older tests of that rule pass unchanged. |
| The till deletes its own reports after a change from my. | "Cloud only" does that (the daily clean-up removes what the cloud has confirmed, except the newest and highest Z of each kind), and not every plan keeps records in the cloud for the full legal time. The till refuses it from the cloud (`shopbasics.error.cloud_only_at_till`, test); it stays a choice at the till. |
| Reports leave the till without a plan | "both" needs the same entitlement check as the card on the till; "till" always works (test). |
| A repeated message writes twice | Same value: applied, nothing written, no second audit row (tests). |

The currency list carries the decimals the shop would have, so the cloud can record both.
Failing first: the types and the handlers were missing. After: the focused cloudsync, pages and i18n runs pass. No full suite locally; CI runs it. No real shop or cloud was used.
