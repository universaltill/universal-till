# German sample food is 7 % eaten in (ut-docs#8988)

Independent review: approved by ad3a97d81f805be1e at bdb367bb, by reading; the part "After that read" is read separately. Decision: ADR-0275, amendment of 27 December 2026 (Proposed).

## What changed

- `seeddata/demo_country_tax.sql`: in Germany the sample sandwich moves to the reduced code, 7 % eaten in and to take away.
  The sample latte stays 19 % eaten in and 7 % to take away; other drinks 19 %. The law and its start date are cited in the file.
- A sample item moves only while it still has its seeded name (`seeded_name`). One the shop renamed is the shop's own: it
  never moves, and the Tax codes page does not count it.

## What does not change

- No shop's own item or rate. Sample items move only at setup, when sample data is loaded, or when a manager confirms it
  on the Tax codes page; nothing runs at start-up. Past sales keep their rate.
- Other countries keep the seeded links.
- Importers and presets carry the rates of the file or of the shop; none assumes 19 % for food.

## Checked

Failing first: `itm052 = {dineIn:1900 takeaway:700}, want {dineIn:700 takeaway:700}`, and no `seeded_name` column.
After: the starter tax code and sample data tests of `internal/data` pass. CI runs the rest.
CI then found one older test that counted 37 German sample items to move; it is 38 with the sandwich, and the test says so now.

## Not in this change

Help texts that state tax rates (`web/help/*/tax-codes.md`, step 7) wait for the legal read. They are still true, but do not mention food eaten in.

## After that read

- A sample item the shop renamed is still never moved, but the Tax codes page now names it and asks to check its tax code.
  The line goes when the shop gives it another code, keeps it as its own or switches it off. Failing first.
- Not taken over: a second row for a sandwich on the standard code (only when the shop already has a tax code with the sample
  café code's name). It would also move a sandwich the shop had put on 19 % itself.
- Open: a test that removes the sample data after the move while an option uses the café code. That rule comes with 0.47.0,
  so the test goes in when this branch is on it.
- The new line is labelled `legal`: its German waits for the legal read.
