# Self-check: bug report log lines name no voucher, person, till or device (ut-docs#8773)

Date: 2026-12-24. Written by the author of the change. **Independent review: done 2026-12-24 with findings; the fixes are at the end and wait for a second look.**

## Change

A bug report carries the till's last 50 warning and error lines. They could hold gift voucher numbers with balances, staff login names, till names, device ids and the user name in a home-folder path. Our support staff read them, and a shop's partner would too once the partner notice is on. Three layers:

1. **At the log call.** Voucher numbers show as `…` and the last 4 characters (`logging.MaskVoucher`, `MaskPath`), balances are gone, tills are named by their internal id, and login names and device ids are not logged. `TestProblemLinesCarryNoPersonalValues` reads every WARN and ERROR call in `internal/` and `cmd/` and fails on a new one.
2. **In the Problems ring.** `logging.MaskLine` masks what it can recognise by shape, mostly errors we wrap that quote a voucher (`voucher "X" (balance 5, ...)`). The Problems list on the till and the problem list in the cloud check-in read this ring. **They get this layer and the first one only:** a name in a sentence no shape knows is not removed there.
3. **In a bug report only, when it is saved and again when it is sent.** `issuereport.MaskLogs` removes the shop's own values by exact match: staff login and display names, till and register names, device ids, and voucher numbers found in the lines. It also finds each value in its URL and quoted (`%q`) forms. The second pass covers bundles an older till saved.

`internal/logging/redact.go` is unchanged: ut-cloud holds an exact copy of it.

## Risks, for the reviewer

- **Personal data that can still get through:** a value no shape knows and that is not in the shop's database when the report is saved or sent. Examples: a renamed or deleted till or user in an old line, another shop's voucher number in an unknown sentence, a name under 3 characters, a name inside a longer word. Customer and product names are not covered: the task did not name them.
- **Role words stay.** A login called `admin`, `manager`, `cashier`, `owner`, `staff`, `supervisor`, `super_admin` or `user` is not masked, because it names a job and occurs in routes.
- **Till names match in exact case**, so that "the main till" stays readable next to a till named "Main till".
- **Masks too much at times:** a person called like an ordinary word, or a voucher number that is also a count, blanks that word. This costs support a detail, never the shop.
- **If the names cannot be read**, the report is saved on the till all the same. The upload waits up to 3 ticks (about 6 minutes) and on the 4th sends the report with one line that says the log lines were left out. No line leaves the till in a bug report without the third layer. While it waits, the report shows as pending.
- **A log line is cut at 8 KB** in a report, so the end of a very long panic stack is lost.
- **Voucher amounts in JSON** (`"balance_minor":1250`) are not masked by shape, and neither is a home folder with a space at the very end of a path (`/Users/Jane Doe: denied`): `Doe` stays.
- **A manager sees no voucher balance** on the Problems card. It shows a till's name next to its id; the text to copy for support keeps the bare id. The voucher list, searched by the last 4 characters, has the balance.
- **`till.log` on the till** still holds errors as written. A bug report does not carry that file.
- Saving a report now reads the database once more, for at most 2 seconds.

## Not in this change

- The other half of ut-docs#8773: a notice covered by something drawn over it still counts as seen. `PartnerNoticeInBuild` stays off.
- The reporter's own text, screenshots and video.

## Tests

Each new test failed first. Four old assertions in `internal/pages` expected the full voucher number or used it to prove absence; they now read the last 4 characters. New: `internal/logging` (shapes, ring, source check with planted calls), `internal/issuereport` (exact values, failed lookup, saved report), `internal/cloudsync` (an old bundle), `internal/data` (voucher lookup), `internal/pages` (a real shop database to `meta.json`).

## After the independent review

- **M1** A failed name lookup at upload sent the report with the names in it. Now it waits, then drops the lines (`reportLogs`, `RecordMaskFailure`).
- **M2** The voucher search took 2.9 to 4.4 seconds and returned nothing at its limit of 2. It now checks the words of a number against the words of the text first (0.1 s for 20,000 vouchers with 6,000 stack lines in the test), and keeps what it found when time runs out.
- **M3** Shapes added: JSON, `voucher=X`, numbers with `/`. This record now says which layers the Problems list and the check-in get.
- **M4** The Problems card shows till names. **M5** URL and `%q` forms are searched.
- **Low** Home folders with a space; the source check reads `RequestURI`, `URL.String()`, a request's `URL` and loggers kept in a field, ignores comparisons, and takes `// personal-log: allow <reason>`; tests for the hook `Init` installs and for a partial result.

Checked by breaking the code: the tests fail when a partial result is dropped, only the plain form is searched, the upload ignores a failed lookup, or `Init`'s hook returns nothing.

## Follow-up after the second review

Written after #3127 was approved, in its own pull request. **Independent review: pending.**

- **JSON:** the till now reads the value under a voucher key to its end, so every entry of `"vouchers":[{...},{...}]` and of `"voucher_ids":["..."]` is masked, also in a `%q` text, in URL-encoded JSON and in a line that is cut off. Any string directly in a list under a voucher key is masked, whatever it is. A number without quotes (`"voucher_id":123456`) and JSON that is URL-encoded twice are not.
- **Turkish names:** a stored `İbrahim` is found as `ibrahim`, `IBRAHIM` and `İBRAHİM`, and the other way round, in plain text and in URLs. This makes `i` and `ı` the same letter for the search, so two names that differ only there are both masked.
- **Tests:** `TestUploadPendingCountsMaskFailuresInARow` fails when `ClearMaskFailure` is taken out of `reportLogs`.
