# Self-check: the report panel says who can read the report (ut-docs#8757)

Date: 2026-12-24. Written by the author of the change. The author's own check; the independent review is at the end.

## Change

- `internal/httpx/partner_notice.go`: `PartnerNoticeInBuild`, a compiled constant, **off**. Off, the report panel shows no notice, the page is byte for byte what it was (the golden pages, help topic and pictures are unchanged), and the save drops any marker.
- On, `bugreport_panel.html` shows above the email field that Universal Till and the shop's support partner can read the report. The save sends the version of that text (`partner_notice`) only when the text was on screen in full for that report.
- The version is stored in the report bundle and uploaded with it. A bundle without one uploads without the part and stays staff-only in the cloud.

A partner reads a report only with both: this notice in a till release, and the cloud switch `partner_bug_reports_enabled`.

## Checked

- Go: the default build shows no notice and stores no marker even when the page sends one; the "on" path through `PartnerNoticeOn`, a variable that starts as the constant; a guard test that only the browser tests' own till (`e2e/partner_notice_till`) sets it.
- Playwright: the default till (no notice, no marker), and a till with the notice on (`partner-notice` project): shown and sent, cut off and not sent, whole on screen at 1024x600, 1280x720, 1280x800 and 360x740, the next report starts as not told, Persian without a translation.

## Before turning it on

- The wording is legal text and needs the Fable legal review.
- Add the paragraph about it to the help topic `bug-reporting` and retake its pictures.
- Translate it: a till in a language without the text shows nothing and sends nothing.
- A change of meaning needs a new version here and in ut-cloud (`partnerNoticeVersions`).
- It moves to the check-in's feature flags when a till receives those.

## Independent review, 2026-12-24

Read by a reviewer other than the author. Findings on this PR, all fixed here with a test that failed first (where there is code):

- **H1.** The notice and the marker would have shipped with wording Legal has not approved. Both are now behind the compiled constant, off.
- **H2.** Persian, Turkish and Arabic showed the English text and still sent the marker. The notice and the marker now need the text in exactly the till's language.
- **L3.** "Seen" lasted until the page reloaded, so a second report could claim a text that was cut off. It starts again for each report, after a save and after a discard.

The reviewer found that the tenant border, the server switch, the media routes, the audit and the migration hold.

**Not checked by the reviewer:** the review as passed to the author does not list what was left unchecked, so nothing beyond the line above may be read as reviewed. The fixes below the findings were made after that review and were not read by the reviewer.
