# Card (other device), and no lasting banner in Germany (ut-docs#8985, ut-docs#8922)

Independent review: not done yet.

Two owner decisions of 2026-12-28. They replace the matching points of the records plain-card-button-8985 and real-sales-off-8922.

## What

- The plain Card button stays beside a connected card terminal until the shop hides it. There it is called "Card (other device)": in Pay, Split, the self-order kiosk, the method list of a refund and the payment settings. Only the choice has the other name. The method stays `card`; the receipt, the journal, the reports and the report to my. say what they said.
- An unreadable terminal state keeps the name "Card" and never blocks a sale.
- `payments.plain_card_button`: same key, new label and help text. Its default is now shown (`1`). Till 0.46.3 has no such setting and always shows the button, so nothing changes for a shop that updates.
- The banner "Not ready for real sales - practice only" and its two tooltips are gone. The TEST banner of a test shop is unchanged.
- The texts about real signing state the fact and what to do; they no longer say not to sell. They name the setting `fiscal.system_of_record`, the only name the till shows for it (Settings, All Settings).
- No gate, refusal, signing or journal code changed. A sale that was refused is still refused.

## Customer kiosk safety follow-up

The plain Card method is not offered or accepted on the self-order kiosk whenever a connected card terminal is detected, regardless of `payments.plain_card_button`. Kiosk terminal-state read errors fail closed. The staff-facing setting and tender behavior are unchanged. The kiosk uses the existing plain-card refusal message for a forged or stale request. No customer phone or table-order payment surface offers this till's local tender list; table QR orders remain pay-at-counter.

## Tests

Seen failing first: `TestPlainCard_NamedForAnotherDeviceBesideATerminal`, `TestRealSales_NoBannerWhileOff`, `TestRealSales_TextsStateFactsOnly`. The browser test `card-reader-picker-6566.spec.ts` also measures that the name, and a longer German one, fits its button at four screen sizes.

## Help pictures

All 284 taken once in the Linux container; the four `self-order-checkout` pictures show the new button and were replaced. The others show nothing new and stay.

## Not done

- No real card terminal was used.
- The new texts are English only until they are translated.

## Independent review (2026-12-28)

Codex read the whole change after 73a1e9e6 at ddedd566f. Its one finding, that a shop without a saved value would suddenly see the button, compared with an unreleased draft of 0.47.0; checked against the tag v0.46.3 and dismissed. No other finding in the payment paths. It read only: no tests were run by the reviewer, no real terminal. The kiosk rule was written by Codex and reviewed by Claude, the rest the other way round.
