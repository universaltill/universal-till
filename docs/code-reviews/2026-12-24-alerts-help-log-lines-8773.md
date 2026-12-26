# Self-check: the alerts help topic says what the log lines leave out (ut-docs#8773)

Date: 2026-12-24. Written by the author of the change. **Independent review: pending.** Builds on universal-till#3127.

- `web/help/en/alerts.md` said the copied text holds "every original log line". Since #3127 the till masks personal values in those lines. Two sentences now say so.
- Text only: no screen changed, so the pictures stay and only the topic's record in `manifest.json` is new.
- The German, Turkish, Persian and Arabic topics still have the old sentence. Translations are not changed in a code PR.

Risk: the sentence promises masking "where it recognises them", because a value no rule knows can still get through (listed in the record of #3127).
