# Card (other device), and no lasting banner in Germany (ut-docs#8985, ut-docs#8922)

Independent review: not done yet.

Two owner decisions of 2026-12-28. They replace the matching points of the records plain-card-button-8985 and real-sales-off-8922.

## What

- The plain Card button stays beside a connected card terminal until the shop hides it. There it is called "Card (other device)": in Pay, Split, the self-order kiosk, the method list of a refund and the payment settings. Only the choice has the other name. The method stays `card`; the receipt, the journal, the reports and the report to my. say what they said.
- An unreadable terminal state keeps the name "Card" and never blocks a sale.
- `payments.plain_card_button`: same key and default, new label and help text.
- The banner "Not ready for real sales - practice only" and its two tooltips are gone. The TEST banner of a test shop is unchanged.
- The texts about real signing state the fact and what to do; they no longer say not to sell. They name the setting `fiscal.system_of_record`, the only name the till shows for it (Settings, All Settings).
- No gate, refusal, signing or journal code changed. A sale that was refused is still refused.

## Tests

Seen failing first: `TestPlainCard_NamedForAnotherDeviceBesideATerminal`, `TestRealSales_NoBannerWhileOff`, `TestRealSales_TextsStateFactsOnly`. The browser test `card-reader-picker-6566.spec.ts` also measures that the name, and a longer German one, fits its button at four screen sizes.

## Help pictures

All 284 taken once in the Linux container; the four `self-order-checkout` pictures show the new button and were replaced. The others show nothing new and stay.

## Not done

- No real card terminal was used.
- The new texts are English only until they are translated.
