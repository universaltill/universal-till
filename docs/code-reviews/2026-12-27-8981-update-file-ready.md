# Review record: an update is offered only when its file is there (ut-docs#8981)

**What happened.** v0.46.3 was published at 01:42 UTC. Its Mac file followed at
02:11, because GitHub had no Mac machine for the first try. A Mac till offered
the update in between and failed to install it. Publishing before the Mac file
is ready is on purpose (ut-docs#2917) and stays.

**Change in the till.**

- `internal/selfupdate` names the file this install would take (Mac app,
  Windows, Linux archive or package, Raspberry Pi, Android per processor), next
  to the code that downloads it. `internal/updates` offers a version only when
  that file is in the release and its upload is complete.
- Otherwise the state is `NotReady`: no chip, no offer, no download. **Check
  now**, the Power panel, first-time setup and the update button say that the
  version is not ready for this computer yet. The till looks again every hour.
- An additional till spends no attempt while the file is missing. If the
  install itself finds the file missing, it tries again after an hour. Before,
  it needed a restart.
- A release list without any file list (a small mirror), an Intel Mac and iOS
  behave as before: nothing is known about their file.

**Change in the release.** `release-runner-retry.sh` waits for the new attempt
of a published release and re-runs it again while GitHub has no machine: up to
8 attempts, with pauses of 5, 10, 20 and then 30 minutes. Any other failure
ends it at once. A release that is not published keeps its single re-run.

**Tests, red first.** `file_ready_test.go`, `release_files_test.go`,
`macapp_darwin_test.go`, `update_not_ready_test.go`, `power_update_test.go` and
the re-run script's cases r1 to r5 failed before the code. The browser test in
`power-panel-update-8701.spec.ts` was written after it.

**Limits.** A till that runs v0.46.3 or older still offers a version too early;
only the next update brings this repair. The new texts are English until
Weblate delivers the other languages.

## Follow-up (review of PR 3202)

- **A system without any file.** An Intel Mac or 32-bit Linux on ARM was told
  "not ready yet" for ever. It now has its own state, `NoFile`: the till says
  that the version is not made for this kind of computer, offers nothing, and
  looks once a day.
- **Hidden errors in `release-runner-retry.sh`.** `set -e` is off inside
  `judge`, because it is called with `|| return`. A failed decision ended the
  job as a success. It now fails the job, and so does an unknown decision.

Tests red first: `TestCheckNow_NoFileForThisSystem`, `TestOwnReleaseFiles`,
`TestUpdate_NoFileForThisSystem`, the Power panel case `no_file`, and cases i2
and i3 of the script test.

Second review, both low:

- A job list that is not JSON counted as "never published" and ended the job as
  a success. `listing_from` now fails (case i4, red first).
- The help page still promised an Intel Mac a link to the download page.
