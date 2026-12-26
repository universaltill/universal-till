# Self-check: partner notice switch conditions and log masking, third round (ut-docs#8773)

Date: 2026-12-24. Written by the author of the change, after the review of #3138 and #3149. **Independent review: pending.** `PartnerNoticeInBuild` stays off.

## Partner notice

- **A1 to A3, the box out of reach for a moment.** A tick on a text whose lines are at least half inside the panel's own area (under its head on a phone) first scrolls the text and box fully in, then checks. A text more than half out of sight is refused as before and scrolled in. After a saved report the next one starts with the text in sight. On a phone at 360x640 the box can be reached while less than half the text is: there the first tap scrolls the text in and the second counts, which the test checks at every scroll position. The 4.5rem scroll margin keeps focus and scrolling clear of the phone's sticky head.
- **A4, the server.** The stored version is the server's own, for the language the report is saved in, and only when the page sent that same version. **It is the client's statement:** any program that posts `partner_notice=1` gets it stored. The till cannot prove a tick. The marker means "the till's own panel was able to show the text and the client says it was ticked".
- **A5, covers and changed text.** Now refused: a cover drawn by `::before` or `::after`, by a border, by an outline, or in a shadow root; a background picture behind the text; line-through; text shadow; letters as dots; clip-path; any element inside the text (zero-size, hidden, recoloured parts); a text that differs from the one the server sent.
- **Limits that stay:** a cover painted only by an outline of an element too small to be hit, `mix-blend-mode` or other compositing tricks, a cover in another window or from the system, a font that draws other letters, and a person who ticks without reading. All need a script on the page or a person who does not read, and the check is not meant to stop either.
- **A6.** A test locale with the notice and the refusal text but no box label shows no notice. It passed on the old code too; it was missing as a test.

## Masking

- **B1.** No regular expression is built from a stored value any more. Names are found by reading the line and the value the same way: URL and `%q` escapes decoded, accents dropped, `ß` as `ss`, Turkish `i`/`ı`/`İ` as one letter, final sigma as sigma, in lower case. A broken character is one more letter. `MaskLogs` and the lookup hook recover from a panic, and the sync loop runs each job and each round under its own recover.
- **B2.** By rule: email addresses, phone numbers and IBANs. From the database: customer names, phone numbers and email addresses, up to 50,000 customers. Other spellings: `ISIK`, `GROSS`, `ΝΊΚΟΣ`, `JOSE NUNEZ`. Voucher numbers without quotes: `voucher_id: X`, `map[voucher_id:X]`, `{VoucherID:X}`, `"voucher_id":123`, `gift card X` and `voucher number X` when X has a digit. JSON encoded twice.
- **B3.** Only keys that name a number (`voucher`, `vouchers`, `voucher_id(s)`, `voucher_code(s)`, `voucher_number(s)`) are masked, and only values of one word with a digit, so `voucher_error` text stays. A name under 4 letters (`Can`) counts only with its stored capitals: `can` stays, `Can` at the start of a sentence is masked.
- **Limits:** see the last section.

## Legal text

Approved: the notice, `issuereport.partner_notice_v1`, "Universal Till and your shop's support partner, now or later, can read all of this report, including your email address." **Not approved:** the box label `issuereport.partner_confirm_v1`, "I have read this.", and the refusal line `issuereport.partner_confirm_refused`. Both need the Fable legal review before the notice is switched on.

## Tests

Failing first: `e2e/tests/bugreport-partner-notice-reach-8773.spec.ts`, `internal/issuereport/private_values_more_test.go`, new cases in `internal/logging/personal_test.go`, `internal/cloudsync/issue_report_panic_test.go`, `internal/data/customer_names_test.go`, and the customer in `internal/pages/issue_report_private_test.go`.

## Merged with main after v0.46.0 (2026-12-26)

Only the screenshot hash record conflicted. No code was changed. The partner notice stays off; this release step is about the masking and the sync loop.
## Rebuilt after the independent review (2026-12-26)

The first version looked for shapes in the raw line. Now there is one reading of a line (`internal/logging/readview.go`), used by the shape rules and by the search for the shop's own
values: URL, backslash and HTML escapes undone up to three deep, invisible characters dropped, digits of other scripts as 0 to 9. Each byte leads back to its place in the line.

- **Phone numbers** (`contacts.go`): by shape, after a key such as `phone`, and the shop's stored numbers by their digits with any separators, with or without the country code or the 0.
  Not taken: a UUID, a date, a barcode after its key, a short count after a plus sign, and a number in one piece directly after `order`, `receipt`, `table` or `item`. A short number directly after a spaced phone number is masked with it: nothing tells it apart.
- **Email addresses** with letters of any script, and the stored ones also without a full domain. **IBANs** in lower case and with dashes.
- **Names**: spaces, dashes and underscores count as one space; all apostrophes as one; Arabic and Persian yeh and kaf as one letter each. In Chinese, Japanese, Korean and Thai a name
  is found inside running text, from two characters.
- **Useful text stays**: a job word as a customer's name (`Admin`) is ignored, and a one-word customer name (`Bill`, `Test`) counts only with its capital or all in capitals.
- **Sync loop**: the parts before and after a round have their own recover too (`syncRound`).
- **The logger**: masking runs wherever a warning is written, so it has its own recover. A line it cannot mask is left out of the kept lines with a fixed text; the till goes on.

**Limits.** Not masked: a first name or surname alone, `Doe, Jane`, `JaneDoe`, a one-word customer name in lower case, a staff name of one or two letters, `JUERGEN` for `Jürgen`, a name in
another script than stored, a name split over two log lines, an unknown phone number of fewer than nine digits without a key, an IBAN with a wrong check digit, and customers past 50,000
except by shape. A phone number the shop has not stored, in one piece directly after `order`, `receipt`, `table` or `item`, is read as that record's number. A number of ten digits that starts
with 0 and has no such word before it is masked as a phone number, also when it is a barcode.

Tests: `contacts_test.go`, `private_forms_test.go`, `private_contacts_test.go`, `issue_report_panic_test.go`, `customer_names_test.go`.

Independent review: pending.
