# The tax code of items from my. (ut-docs#2646)

Branch `feat/vat-online-setup`, on top of the takeaway rate fix
(`2026-12-26-takeaway-rate-charged.md`).

- `set_items_tax_code` gives 1 to 5000 items one tax code in one transaction.
  An unknown or switched off code changes nothing. Items that no longer exist
  are counted in the answer, the others change.
- Only the main till applies it.
- The catalogue snapshot carries `tax_code_id` per item (`""` = none).
- The check-in report `tax_codes` lists the codes with the saved and the charged
  takeaway rate, and the number of active items.

**Risk:** a wrong code changes the VAT charged. It counts from the next line
added to a basket; past sales keep their stored rate. Each change is in the
audit log with its item ids.

**Tests:** through the real till with the tax plugin: another code changes the
tax charged; 350 items in one message; refusals; an additional till; the report;
the snapshot. The run with a real cloud is not done yet.

Reviewers: ad619dbce31664caa approved the code after d2557e2def21076f067b5cc13639a16bf0bb9c20 up to 99fa40303afc2b1dece0119848ea5f18a6c3e8c6 and read the one later commit up to ef4f7ae48853e46d81f6f123ffdea60bdfc4df73. a417dd10f0d999d01 reviewed the base d2557e2def21076f067b5cc13639a16bf0bb9c20 (its blocking findings are fixed in 99fa4030) and d95cacd62af82ddaf0b19fec07ce54b08f873705 (confirm button label).

**Open:** help pictures for en/tax-codes before the release. The ADR-0151 amendment 96cb6827ed78aac247cb14ddc405e2429c738fdd is Proposed and not accepted yet. LOW: setting the codes of items has no check against what the person saw.
