# Self-check: a covered partner notice does not count (ut-docs#8773)

Date: 2026-12-24. Written by the author of the change. **Independent review: approved with the notice off; the three points to fix before it is turned on are at the end and wait for a second look.** `PartnerNoticeInBuild` stays off, so a shop sees no difference.

## Before

The report panel marked the notice as seen when 95% of it lay inside the panel. A dialog, the payment screen, the keyboard or another notice over it did not matter, and nobody had to say anything. The report then told the cloud that the reporter knew a support partner can read it.

## Now

- The notice and a box, "I have read this.", share one touch row. The report carries the notice's version only when a person ticked that box while every word was in sight.
- At the tick the page looks at points 8 px apart along each line of the text, at three heights. Anything that paints over one of them, lets taps through or not, takes the tick back. So does text cut off by the panel, the window or a system keyboard, a hidden page, a tick made by a script, the guided tour, and a text nobody could make out: too small, faded, blurred, or in the colour of its background.
- A tick that is taken back says why under the box, and a screen reader announces it.
- The tick belongs to one report. Saving, discarding, or loading a page (which the lock screen does) starts without it.
- Without the tick the report is saved and sent as before, and only Universal Till can read it.
- The box's label (`issuereport.partner_confirm_v1`) and the reason for a refused tick (`issuereport.partner_confirm_refused`) are texts of their own. A language needs all three, or it shows no notice.

## Risks, for the reviewer

- **Personal data:** a tick proves the text was in sight and that somebody ticked, not that it was read or understood.
- **The label is legal text and nobody has approved it.** The approval of 2026-12-24 covers the notice, not this sentence. It needs the Fable legal review before the notice is turned on.
- **A partner sees fewer reports**, because a reporter may leave the box alone. The panel does not say what the tick changes.
- **Not seen by the page:** something outside it, such as a system dialog or another app's window over the till.
- **A cover that only casts a shadow** is found by name (the guided tour). A new one of that kind would have to be added in `noticeUncovered`.
- For the one check, every element takes pointer events (`html.ir-cover-check`). It is put on and taken off within one synchronous call, so no tap can land in between.

## Tests

`e2e/tests/bugreport-partner-notice-covered-8773.spec.ts`, at 1024x600 and 1280x800, on a till with the notice on: a question dialog, the payment screen, the on-screen keyboard over a dragged panel, the guided tour, a small notice over a few words, no tick, a tick taken back, the lock screen, and the text and box in view as the panel opens. Also the keyboard on a phone screen. Each covering case first sends no marker, then with the cover gone and the box ticked sends it.

All failed on the old code; in the covering cases the report carried the marker. The older tests in `bugreport-partner-notice-8757.spec.ts` now tick the box.

## Before the notice is turned on

Everything listed in the record of ut-docs#8757 except its last item on ut-docs#8773, plus the approval of the label. The help topic `bug-reporting` must mention the box.

## After the independent review

- **A refused tick was silent.** It now shows "Not confirmed: the text was not fully readable. Make sure nothing covers it, then tick again." (`role="alert"`). English only here: other languages come from Weblate (ADR-0160).
- **`element.click()` counted as a person.** Chromium marks the change event after it as trusted. The click event is asked now, and for a click on the text the first one, because the browser makes the second itself. A program that drives the browser from outside, as our browser tests do, still looks like a person.
- **Unreadable text counted.** `noticeReadable` asks for lines at least 11 px high, 3 px per letter, 90% opacity, no filter or mask, and a contrast of 2:1 with the background colour. A background picture is not measured. The limits catch a hidden text; they do not replace WCAG's 4.5:1.

Tests: `e2e/tests/bugreport-partner-notice-tick-8773.spec.ts`: 14 of its 16 tests failed on the old code (the two that pass are the readable themes). With the fix, the three partner notice specs ran 43 tests: 42 passed, and one cover test (a small notice over the text, 1024x600) refused a good tick once. It passed in 28 runs after that, and its cause is not known: a reviewer should look at it.
