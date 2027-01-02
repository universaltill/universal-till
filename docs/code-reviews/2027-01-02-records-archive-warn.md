# A missing tax file is said the same day; a former main till sends its own days

- **Date**: 2027-01-02
- **Work**: ut-docs#8977, ADR-0296. Nothing happens until the cloud turns the archive on for the shop.
- **Status**: self-checked by the author (an AI agent). Independent review (a second AI agent, 2 January 2027, commit `f1e7b959f`): **SHIP**. The warning is not part of a sale, opens no dialog and is shown only to people who may open Settings. A former main till sends only the days the cloud names, and a till that copied another till's data sends none. Low, for later: a "not found" answer is shown at once as a refusal; the tax message hides the older report message while it is shown. Checked in another time zone: `db`, `handover`, and the tests for this change in `cloudsync`, `pages` and `plugins`. The full `plugins` run hit its time limit on a busy computer. One `cloudsync` test failed because of a different local copy of a shared file that this change does not touch. Not checked: real devices, a small screen.

After that review, by the author and not reviewed again: a "not found" answer now counts as "not made yet" and is shown after
6 hours (test first). The chip was looked at in a browser at 1024x600 and 390x844, on the sell screen and in Settings: on a
phone outside the sell screen the sentence ran off the screen, so the chip now wraps there (`app.css`).

## What changed

1. **Why a file is missing.** When the file of a closing or the log of the signing device cannot be fetched or
   stored, the till keeps a code and since when (`internal/pages/tax_file_warning.go`). A refusal that looks like a
   missing product has its own code: 402, 403, or a 4xx whose text speaks of a subscription, a licence or an
   archive. The text itself is never kept or sent.
2. **Who sees it.** Managers and admins, in the existing chip for reports that stay on this till: what is missing and what to
   do. No new chip (the footer list may only shrink). Not in the notification centre: it is off by default, so nobody
   would see it there. The check-in sends the codes in `tax_files` when the cloud asks for them; an empty one ends the alarm.
3. **When.** A refusal at once; trouble that often ends by itself after 50 minutes; a file the service has not made yet after
   6 hours. It ends when the file is stored.
4. **A former main till** sends the days the cloud names as its own, also the day of the handover. It does so
   only with its own mark from the handover (`sync.was_main_device_id`) for this same device id. A till that got the
   main till's database has no such mark (`ApplyReplicaIdentity` removes it), so it cannot send another till's sales.

## Checked

- Red first: the codes and times, the chip, the former main till's days, the mark. Packages `cloudsync`, `plugins`, `handover`,
  `db`, `pages` (by name), `auth`, `notify`.
- Not checked: a real refusal of the signing service, a real handover between two devices, the chip on a real small device.
