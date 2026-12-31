# Review: store steps without the owner's approval

Scope: commit 72bad942b (five store workflows, `promote-preflight.sh` and its test). Independent read, not by the author. The decision itself was not reviewed. Verdict: approve, with the fixes below.

## What was checked

- The preflight drops only the reviewer check. A missing environment, admin bypass, no custom branch policy and anything but exactly `main` are still refused.
- No trigger, input default, permission or opening switch changed.
- What a release starts by itself: the TestFlight upload (internal testing), the Google Play internal upload (while `PLAY_PUBLISH_ENABLED` is `true`) and the Microsoft check with `verify_only=true`, which skips the submit job. The first two waited for an approval before and now run to the end.
- No job reaches a public store track without a dispatch. Google Play production and App Store review also stay shut: `play.opened` and `apple.opened` do not exist. Microsoft is open, so `promote-release` with `dry_run=false` submits to the public Store right after its verify (`commit` defaults to `true` there).

## Fixed in this review

1. `RELEASING.md` still told the reader to wait for an approval, and that a waiting run can be cancelled before it reaches the Store. There is no such pause now.
2. The header of `play-publish.yml` still said that every production action waits for the owner.
3. The promote summary would have reported "waiting for the owner's approval" for a Play run that is only running.
4. Comments and step names about "after the approval" in `msstore-submit.yml` and `promote-release.yml`.

## Left, older than this change

- `promote-stores.sh` looks for the TestFlight run on the tag and starts it again from the tag, but releases start it from `main` and the environment admits `main` only. A real promote will therefore report iOS as failed or timed out, whatever TestFlight did. The Microsoft job runs beside it and is not affected.
- Some test names still mention an approval wait; what they check is right.
