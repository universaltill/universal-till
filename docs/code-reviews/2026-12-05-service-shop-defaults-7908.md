# Review: service-shop defaults for NEW shops (ut-docs#7908)

Reviewer: Fable (author Sonnet). Tester: separate agent (found boot rows blocking the seed).

What shipped: whitelist gains pos.allow_negative_inventory (value true only); service template seeds it
true; service/cafe/retail/market_stall/other seed sale.browsing_mode=strip_overflow (hospitality inherits
cafe); StateKV no longer pre-writes these keys at default so the first shop-type choice can seed them;
seeded values are republished to live state by the wizard and by the shop-type change and undo handlers.
Existing shops are never flipped: they keep their boot-written values, which the template diff treats as
owner-set (kept, not offered on a type change); the owner changes them in Settings > Stock tracking /
Settings > Sell screen. Help topic updated; ADR-0190 amendment 7 in ut-docs. #7909 not built (needs an
items table rebuild; follow-up card).

Findings: tester: seed skipped because boot wrote defaults (fixed in StateKV); reviewer D1 BLOCKER live
state stale, next SaveState reverted seeds (fixed + test); D2 ADR-0190 amendment (done); D3 shop with no
shop type keeps category_tabs (accepted); D4 raw value in preview (accepted);
round 2: change/undo handlers did not republish live state (fixed + test, undo of an unset value falls
back to the default); help/review text corrected for existing shops; an explicit default pick before the
first shop-type choice creates no row, so a later seed can overwrite it (accepted, documented).
Verification: build, vet, gofmt, full internal/pages suite, shoptemplate, guards; reverts fail their tests;
real wizard run on a fresh till by the Tester.
Verdict: APPROVE.
Pre-flight: till help updated; no new en.json keys; ADR-0190 amended; docs-shots n/a; review record this file.
