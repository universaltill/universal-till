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
- **B2.** By rule: email addresses, phone numbers (8 to 15 digits with `+`, or 10 to 13 starting with 0 and spaced), IBANs that pass their check digits. From the database: customer names, up to 50,000. Other spellings: `ISIK`, `GROSS`, `ΝΊΚΟΣ`, `JOSE NUNEZ`. Voucher numbers without quotes: `voucher_id: X`, `map[voucher_id:X]`, `{VoucherID:X}`, `"voucher_id":123`, `gift card X` and `voucher number X` when X has a digit. JSON encoded twice.
- **B3.** Only keys that name a number (`voucher`, `vouchers`, `voucher_id(s)`, `voucher_code(s)`, `voucher_number(s)`) are masked, and only values of one word with a digit, so `voucher_error` text stays. A name under 4 letters (`Can`) counts only with its stored capitals: `can` stays, `Can` at the start of a sentence is masked.
- **Limits:** `JUERGEN` for `Jürgen`, transliterations between scripts, a name split over two log lines, phone numbers written with dots, an IBAN with a wrong check digit, and customer names past 50,000.

## Legal text

Approved: the notice, `issuereport.partner_notice_v1`, "Universal Till and your shop's support partner, now or later, can read all of this report, including your email address." **Not approved:** the box label `issuereport.partner_confirm_v1`, "I have read this.", and the refusal line `issuereport.partner_confirm_refused`. Both need the Fable legal review before the notice is switched on.

## Tests

Failing first: `e2e/tests/bugreport-partner-notice-reach-8773.spec.ts`, `internal/issuereport/private_values_more_test.go`, new cases in `internal/logging/personal_test.go`, `internal/cloudsync/issue_report_panic_test.go`, `internal/data/customer_names_test.go`, and the customer in `internal/pages/issue_report_private_test.go`.

## Merged with main after v0.46.0 (2026-12-26)

Only the screenshot hash record conflicted. No code was changed. The partner notice stays off; this release step is about the masking and the sync loop.
Independent review: pending.
