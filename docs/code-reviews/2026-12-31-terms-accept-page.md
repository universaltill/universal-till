# The till asks a shop with no acceptance to accept the terms (ADR-0289 amendment)

**Status: built, not reviewed by a second person or agent, not released.**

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
