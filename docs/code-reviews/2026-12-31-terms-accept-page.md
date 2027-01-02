# The till asks a shop with no acceptance to accept the terms (ADR-0289 amendment)

**Status: built, reviewed once by an independent agent on 2026-12-31 (findings below, fixed), not released.**

- The cloud's notices answer can carry one entry with `accept_required`. `/terms-notice` then shows the accept page: both
  documents with link and QR code, a box that is never ticked for the person, "Accept" and "Later". Same gate as the
  change notice: managers only, never over a sale, never blocking.
- Only an acceptance settles the question. "I have read this" from an older release does not.
- The acceptance is sent before the pull, kept until the cloud confirms it, and dropped when the cloud answers 409
  (newer agreement): the shop is asked again with the new version. The person's id never leaves the till.
- An acceptance in Settings settles the question too.
- Fixed: a till that joined another shop kept the old shop's acceptance and showed "Terms accepted" for a shop that had none.
- Fixed: the accept box in Settings, the plugin store and Connect to the cloud named only the Merchant Terms. It now names
  the Data Processing Agreement and links it.
- Known: English is shown in other languages until the translations are in.

## Independent review, 2026-12-31

Each fix has a test that failed on the old code.

- **"Send to the cloud" answered the waiting question without a tick.** An acceptance of weeks ago became one of today.
  Now only a tick for the versions on the page settles the question; a press without it opens the accept page and sends
  nothing. The connect page (link by email) follows the same rule and settles the question when ticked.
- **"Register as a new shop" sent the old shop's acceptance.** It sends none, and the till forgets it.
- **The cloud could not tell an old acceptance from a new one.** The till stores the agreement version it showed
  (`marketplace.terms_dpa_version`) and sends it with its own time (`accepted_at`). An acceptance stored by an earlier
  build has no version; the till sends none and the cloud records it as unknown.
- **An answer that arrived after a move** marked the new shop's record. The till checks its shop first.
- A page left open while the agreement got a new version accepts nothing and says so. The same for a 409 of the cloud.
- The till says `registered_by=person` when it reads the notices: the cloud asks only shops that use the cloud service.
- Texts of the legal read: the lead of the accept page, both versions in the box, "Applies in full to your shop after".

## The opening page, 2026-12-31 (Legal part 2)

The accept page described above is replaced for the ask; a change notice keeps "Later".

- `/terms-sign` opens for a manager at every opening until one of two answers is given: "Accept" or "Use the till without
  the cloud". It never interrupts a sale and stops none. A cashier reads one line on the sale screen.
- Only the cloud asks. Its switch off, no question: nothing changes on a till.
- The page's text hash, the named day, the answer, who, when, role and language are recorded and audited. The typed name and
  the user id stay on the till. The answer is sent when the till is online; the cloud's day replaces the till's own.
- A failed read lets the till open and is logged.
- The setup wizard asks the same as step 11. The wizard insists on an answer; a request to `/api/setup` without one records
  nothing. For a till just connected to a shop the second answer disconnects it.
- The till itself switches nothing off after "without the cloud". The cloud stops its service (own switch, off).

## Legal part 3 and the second review, 2026-12-31

- The text of the page is Legal's part 3, word for word, all of it open. Only the note about the typed name is behind a ?.
- One bar at the bottom holds the name, the box, "Accept", "Use the till without the cloud" and "I may not decide this". It is
  on the screen at 1280x800, 1024x600, 1920x1200 and 390x844, right to left too, and with the on-screen keyboard open.
  The two answers have the same size, weight and colour. Setup step 11 uses the same bar with "Back" as its third button.
  `terms-sign-bar.spec.ts` and `terms-setup-bar.spec.ts` failed on the old page. Reminders above the page are hidden on it.
- "I may not decide this" closes the page for the session. It is audited each time, the first press goes to the cloud with
  its time, no name. It answers nothing and moves no day.
- **Fixed (high): the terms travelled only on a check-in that succeeded.** A shop without a sync plan was never asked, and a
  stopped shop could not send its acceptance. Now also after a check-in refused with 402. When the cloud takes an acceptance
  in such a round, the till checks in once more at once, so the plan is back without anyone pressing anything.
- **Fixed: a till that cannot write** (disk full) opened the page for ever. That opening passes now, for the page and for each button.
- **Fixed: "without the cloud" left an older stored acceptance** in Settings, which a later registration would have sent. It is cleared.
- **Fixed: setup step 11 kept a second, hidden alert in the page.** It is made only when there is an error.
- Export after "without the cloud": a till with a shop identity can still download a free export plugin. A new till that chose
  "without the cloud" in setup has no identity: the store asks for the terms first; "Install from a file" works without them.

## Locked, 2026-12-31 (ADR-0289 decision 36)

- The cloud marks the ask `locked`; the till only shows it: the page's title and text, and the row in Settings. Selling is
  not touched. An older cloud does not send it, and the page stays as it was.
- A shop that answered "without the cloud" does not read "locked": it reads its own answer and where to accept.

## After Legal's read of the lock

- The words of the page, the PIN step, the locked page and Settings are the approved ones.
- "At once" is said only when the cloud says that it stops by itself (`stop_on`). The record names the hash of the sentence that was shown, and an answer given to the other sentence opens the page again.
- On right-to-left tills each English sentence runs left to right and the date stands in its place.
- Tests: `TestOpening_AtOnceOnlyWhenTheCloudSaysSo`, `TestADeclinedShopReadsThatItsCloudServiceIsOff`, `TestOnlyAnAskCanBeLocked`; Playwright `terms-sign-direction.spec.ts` and `terms-locked.spec.ts` (a till of its own whose shop is locked).

## Legal's answer on the deletion, 2026-12-31

- The locked page says "Between 30 and 65 days after" the last day (was 60): a deletion in the cloud takes up to 32 days, and
  it starts on day 31 at the earliest. One number changed, nothing else (`TestOpening_ALockedShopReadsHowToUnlock`).

## A small blocking window, 2 January 2027 (ut-docs#9081)

**Status: built and tested, not yet reviewed, not released.**

- Owner: "it should block the app completely unless they accept it or do an action". `/terms-sign` is now a small window over
  the dimmed till. For a manager every page leads there until one of the three buttons is pressed, Settings, reports, journal,
  orders and tables too, also by a typed address. Free: sign-in, lock, sign out, first setup, help, reporting a problem,
  customer and kitchen screens, Power, and every call behind a page (payment, fiscal signature, status).
- The side menu is gone behind the window, so Lock and Power are in sight at 1024x600. Leaving to the system: Power, "Close app".
- An open sale puts the question off and no longer ends the opening: afterwards the sale screen goes to the window by itself
  (the status bar's poll says so), not while a popup is open or somebody types, and 20 seconds after a paid sale at the latest.
- After an answer nobody is asked again in the same opening, also when the cloud asks again a minute later.
- A scan presses no button and leaves nothing in the name field. No answer, a slow answer, a failed write, a second press, a
  second browser window and a session that ended each have a test.
- A link to a place on a page (`/settings#settings-payments`, "Open list" of the card payments line) keeps its place.

For the Legal read. No sentence was changed or dropped. These were always in sight and now open behind a visible question:

| Sentence (key) | Now behind |
|---|---|
| `terms.sign.without_lead`, `terms.sign.without_text` / `without_text_now`, `terms.sign.export` | "What happens if I use the till without the cloud?" |
| `terms.sign.after_day` | "What happens if nobody chooses?" |
| `terms.sign.why` | "Why do we ask?" |
| the two addresses and their QR codes | "QR code" beside each document; the name is the link |

Still in sight: the title, the named day, "Read both documents first", who may choose, the tick sentence, the name, the locked
text, the address for questions. New words to read: the three questions, "Signed, thank you", "This till could not store your
answer. You can go on. We ask again at the next start or sign-in.", "No answer from the till. Press the button again."
The hash in the record now covers every text of the window, the locked text and the new questions too; it is therefore another
hash than in 0.50.3 for the same sentences.
