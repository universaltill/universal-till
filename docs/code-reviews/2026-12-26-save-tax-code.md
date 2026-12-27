# save_tax_code from my. (ut-docs#2646)

Branch `feat/vat-online-setup`, on top of "the takeaway rate is really charged"
and the items' tax code. The cloud side is behind `my_tax_codes_enabled` (off).

- The message creates or changes one tax code: name, dine-in rate, takeaway
  rate, on/off. It runs the same checks as the Tax codes screen, with the
  shop's country rule for the rates.
- A takeaway rate in the message is charged. Anything else follows the rule of
  the screen: the charged rate moves only if saved and charged were in step.
- `takeaway_charged_seen_bp` is the rate the person saw charged. Another one by
  now refuses the message. A repeated message (a lost answer) is accepted.
- `keep_charged_takeaway` writes the charged rate to the code.
- Only the main till applies it.
- Save, charged rate and audit row share one transaction. The row
  `cloud_tax_code_saved` has name, dine-in and charged takeaway rate before and
  after.
- Items: `cloud_items_tax_code_set` has every changed item's old code and the
  name and rates of each code in it. An item named twice counts once; one that
  has the code already is not written.

**Risks**

- This changes the VAT of the next sales. Past sales keep their stored rate.
- 0 % takeaway is refused while a rate switch is installed.
- No personal data. The actor on the till is `system`; who asked for it is in
  the cloud's audit event with the same message.

**Tests:** `cloudsync_tax_codes_test.go`, `cloudsync_item_tax_code_test.go`, on
the real chain (tax plugin and scan handler). The full pages package was not
run on the Mac.

Independent review: approved at 99fa40303afc2b1dece0119848ea5f18a6c3e8c6, 2026-12-27; help pictures still to be made.

**After review:** a new dine-in rate and `keep_charged_takeaway` in one message are refused by the cloud and the till: with no own takeaway rate charged, "keep" would have followed the new rate. `takeaway_charged_seen_bp` stays optional on the till; the cloud refuses a rate change without it.
