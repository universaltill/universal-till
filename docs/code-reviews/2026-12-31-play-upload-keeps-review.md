# A Play upload for testers never cancels a running review

Every release uploads its bundle to Google Play's internal track. The commit call
used Google's default, `CANCEL_IN_REVIEW_AND_SUBMIT`: a review that is running is
cancelled and starts again (Play Developer API v3, `edits.commit`,
`changesInReviewBehavior`). With the first public version in review since
2026-12-31, the next release would have sent it back to the start of the queue.

- The upload now sends `ERROR_IF_IN_REVIEW`. While a review runs, the
  `play-publish` run fails, says why, and changes nothing. Run it again for the
  same version after Google's decision.
- Self-test: the query is sent, and a refused commit names the review. Both failed
  on the old script. The fake server does not know Google's real error text.
- Not changed: `scripts/play-rollout`, started by hand for the public track. It
  still uses the default, because stopping a bad rollout must work during a review.

Also in this pull request: the "What's new" text of 0.49.2.
