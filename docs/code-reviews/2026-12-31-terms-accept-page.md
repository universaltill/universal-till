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
