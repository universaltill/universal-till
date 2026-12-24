# Self-check: bug report log lines name no voucher, person, till or device (ut-docs#8773)

Date: 2026-12-24. Written by the author of the change. **Independent review: pending.**

## Change

A bug report carries the till's last 50 warning and error lines. They could hold gift voucher numbers with balances, staff login names, till names, device ids and the user name in a home-folder path. Our support staff read them, and a shop's partner would too once the partner notice is on. Three layers:

1. **At the log call.** Voucher numbers show as `…` and the last 4 characters (`logging.MaskVoucher`, `MaskPath`), balances are gone, tills are named by their internal id, and login names and device ids are not logged. `TestProblemLinesCarryNoPersonalValues` reads every WARN and ERROR call in `internal/` and `cmd/` and fails on a new one.
2. **In the Problems ring.** `logging.MaskLine` masks what it can recognise by shape, mostly errors we wrap that quote a voucher (`voucher "X" (balance 5, ...)`). The heartbeat's problem list reads the same ring, so it is masked as well.
3. **When the report is saved, and again when it is sent.** `issuereport.MaskLogs` removes the shop's own values by exact match: staff login and display names, till and register names, device ids, and voucher numbers found in the lines. The second pass covers bundles an older till saved.

`internal/logging/redact.go` is unchanged: ut-cloud holds an exact copy of it.

## Risks, for the reviewer

- **Personal data that can still get through:** a value no shape knows and that is not in the shop's database when the report is saved or sent. Examples: a renamed or deleted till or user in an old line, another shop's voucher number in an unknown sentence, a name under 3 characters, a name inside a longer word. Customer and product names are not covered: the task did not name them.
- **Role words stay.** A login called `admin`, `manager`, `cashier`, `owner`, `staff`, `supervisor`, `super_admin` or `user` is not masked, because it names a job and occurs in routes.
- **Till names match in exact case**, so that "the main till" stays readable next to a till named "Main till".
- **Masks too much at times:** a person called like an ordinary word, or a voucher number that is also a count, blanks that word. This costs support a detail, never the shop.
- **If the database cannot be read**, the report is still made, with layers 1 and 2 only. The upload tries again.
- **A manager sees less** on the Problems card: a till's id in place of its name, and no voucher balance. The voucher list, searched by the last 4 characters, has the balance.
- **`till.log` on the till** still holds errors as written. A bug report does not carry that file.
- Saving a report now reads the database once more, for at most 2 seconds.

## Not in this change

- The other half of ut-docs#8773: a notice covered by something drawn over it still counts as seen. `PartnerNoticeInBuild` stays off.
- The reporter's own text, screenshots and video.

## Tests

Each new test failed first. Four old assertions in `internal/pages` expected the full voucher number or used it to prove absence; they now read the last 4 characters. New: `internal/logging` (shapes, ring, source check with planted calls), `internal/issuereport` (exact values, failed lookup, saved report), `internal/cloudsync` (an old bundle), `internal/data` (voucher lookup), `internal/pages` (a real shop database to `meta.json`).
