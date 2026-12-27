# No plain Card button beside a connected card terminal (ut-docs#8985)

Independent review: code approved for c9da046061a3c56cf878eb03f8940872a32cbe5f, with one Low to fix before the merge (below).

#8985 at 2d1a5c208a3abc8ace4361712e07795b1a7ff574: approved by reading, on condition that the PlainCard, Journal, SaleDetail and SyncSales tests are green in 3209's CI.

## What

- The plain Card button records a sale as paid and asks no terminal. It is hidden in Pay, Split and the self-order kiosk, and refused by the server, as soon as a payment plugin has a card terminal set up (`internal/pages/plain_card.go`).
- "Set up" names no plugin: the method asks before the sale (authorize hook) and has a reader this till can use, or a granted `tcp:@setting` permission whose address is filled in.
- `payments.plain_card_button` = `1` brings the button back. Shop-wide, in the settings registry.
- Broken terminal: "Card by hand" asks whether the customer has paid this amount on the terminal; a manager's fresh PIN is the yes. The approval is bound to the tender attempt and the amount, and counts once. Refused while a card payment of the sale is unclear.
- The only mark is the audit row `card_by_hand`, written by the server in the sale's transaction. The journal reads it (`by_hand` on the payment); the receipt does not show it.
- The reader app keeps its own, stricter rule.

## Findings

| Severity | Finding | Result |
|---|---|---|
| Low | the mark `entered_by_hand` could be typed as the Split reference; the journal then named a manager who never confirmed | the mark in the free text is gone; the journal reads the audit row the server writes with the sale (`by_hand` on the payment, also sent from an additional till to the main till), and shows a typed text as "Reference: ..."; `TestPlainCard_NothingTypedLooksConfirmed`, `TestPlainCard_ByHandReachesTheMainTill` |
| Note | a plugin that keeps its terminal neither in the reader register nor in an address setting is not seen | none of ours does; one line for the plugin guide |

## Tests

`internal/pages/plain_card_8985_test.go`: with the rule switched off five of nine fail; the other four do not depend on it. Full suites: CI.

Real screen (English, connected-terminal plugin installed, no terminal running): plain Card gone from Pay and Split, one sale booked by hand, receipt without the internal mark, journal with its text.

## Not done

- No real card terminal was used.
- "Card reader" (the shop's own terminal, added in Settings) still takes a card without a PIN, as before. It asks Paid or Declined.
