# Legal pass: shop-details / address / card-decline strings (branch feat/shop-details-address-countries)

AI review (counsel = Fable role via Skill(legal), run by Sonnet 5.5; no different-model pass yet), not legal advice. Owner OK needed before publish; the Weblate bot never approves these keys.
Scope: new strings in `git diff origin/main...HEAD -- web/locales/en.json web/help/en`. Note: no `customers.address.find_explain` or `settings.shop_details.find_*` keys exist in this branch; the "what is sent" wording lives only in help (`shop-details.md`, `customers.md`). No till string mentions translate.universaltill.com.

## Findings (risk-ranked)

| # | Sev | Finding | Action |
|---|---|---|---|
| 1 | High | `pos.toast.payment_declined_network` said "Nothing was charged" when the service was unreachable: the outcome at the processor is unknown (double-charge risk, overclaim). | Reworded: "No payment was recorded on this till... If the customer sees a charge, do not take the payment again." |
| 2 | Medium | `settings.shop_details.paid_notice`: vague purposes ("help us see where used"), absolute subject-less "Never sold" (UK GDPR Art. 13 purposes, plain language). | Reworded: names the counting purpose, which fields are contact data, "We never sell... or use them for advertising". Cloud keeping matches owner rule 2026-12-11; no region or retention claim is made (not stated in the text; unverified as a fact). |
| 3 | Medium | Attribution: GeoNames CC BY 4.0 and Unicode CLDR credits exist on About. The Royal Mail notice ("Contains Royal Mail data, copyright and database right") and Unicode copyright notice required by legal record 2026-12-12 (L1, L5), and the credit line under suggestions (L2), are in no string of this branch. | OPEN. Dev must add before GB postcode data ships. Not changed (no key to edit). |
| 4 | Medium | Help says typed address text goes directly from the till to Photon/Nominatim when not registered: third-party recipient, till IP exposed; no in-screen notice before first send. | OPEN: add a short UI note (recommended) or route only via our service. Help text is accurate, kept. |
| 5 | Low | `payment_declined_{key_missing,key_rejected,not_onboarded,not_enrolled,reader_*}`: "Nothing was charged" is right (codes mean the payment never started, `internal/pages/pos_api.go`); no secret or provider detail shown. | Kept. |
| 6 | Low | Location and staff_languages download strings: no personal data beyond help text already stating the position is not kept. | Kept. |

## Marked `review: legal` in en.meta.json (31 keys)
reader_permission_locked; payment_declined_{key_missing,key_rejected,network,reader_not_ready,reader_not_foreground,not_onboarded,not_enrolled}; status.refdata.{title,updating}; shop_details.{lookup_pick,enter_manually,from_cloud_prefilled,conflict_title,conflict_help,conflict_use_cloud,conflict_keep,required_note,error.required}; shop_details.locate_{denied,position_unavailable,timeout,offline,insecure,no_address}; staff_languages.{q_download,q_offline,download_failed}; customers.consent.{label,yes,no}. Already legal: paid_statement, paid_notice, about.credit_*, about.credits_title.

## Changed in en.json
`pos.toast.payment_declined_network`, `settings.shop_details.paid_notice` (meta description of the network key updated to match).

## Owner questions
1. Add an in-screen OpenStreetMap third-party notice? Recommend yes.
2. Hold GB postcode data until the Royal Mail and Unicode notices are shown? Recommend yes.

## Resolution (2026-12-13, coordinator order)

- About credits now carry the Unicode copyright line next to Unicode License v3 (`about.credit_names_notice`) and the Royal Mail notice (`about.credit_places_royalmail`), both `review: legal`. The Royal Mail line is shown always on this till (it cannot know which pack a shop holds); it names GB outward postcodes only.
- GB rule: the pack manifest in ut-cloud must carry GB outward codes only, never `GB_full` (ADR-0256, legal record L1). The till reads only what the cloud lists; this change adds no GB data to the binary (packs are not embedded).
- One label under the address search box (`address.send_note`, `review: legal`): "Searches Universal Till, or OpenStreetMap if it is unreachable." Label only, no long text.
- The "Updating address data" note moved from a new footer chip (refused by guard-notification-footer-chips, ADR-0193 decision 11) into the address form itself.
