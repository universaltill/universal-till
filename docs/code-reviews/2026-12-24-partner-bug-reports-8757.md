# Self-check: the report panel says who can read the report (ut-docs#8757)

Date: 2026-12-24. Written by the author of the change. **Not an independent review**: that follows on the PR, before merge.

## Change

- `bugreport_panel.html` shows, above the email field, that Universal Till and the shop's support partner can read the report. The save sends the version of that text (`partner_notice`) only when the text has been on screen in full.
- The version is stored in the report bundle and uploaded with it. A bundle without one (an older till, an old cached panel) uploads without the part and stays staff-only in the cloud.
- Help topic `bug-reporting` (English), its screenshot, and the i18n description (review: legal).

## Checked

- Go tests for bundle, upload and page; Playwright for "shown, version sent", "not shown, nothing sent" and "cut off, nothing sent".
- Found and fixed: at 1024 x 600 the first version put the partner sentence below the panel's fold, with Save above it. The text is now shorter and small enough to be whole on screen as the panel opens (measured at 1024x600, 1280x720, 1280x800 and 360x740), and a text that is cut off is never counted as shown.
- The salon and items golden pages were refreshed: the panel is in every page, and the only differences are the panel's new lines.
- Screenshots of this topic only, taken in a Linux container; no other image is touched.

## Known limits

- The text is legal text and needs the Fable legal review before a till release carries it. A change of meaning needs a new version here and in ut-cloud (`partnerNoticeVersions`).
- Other languages show the English text until their translation lands.
