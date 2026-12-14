# Review — ios-ci gates the simulators on the PR's own diff (ut-docs#8169)

- **Branch:** `ci/8169-ios-ci-diff-base`
- **Reviewer:** independent review subagent, a different model from the author (Opus 5.5; built by Sonnet), routine `:41`, 2026-12-13. Tester: a separate Opus subagent with a mutation run.
- **Verdict:** approve after fixes; all findings fixed in the branch.

## What shipped
- `scripts/ci/ios-ci-gate.sh <event_name>` (env `UT_BEFORE`) prints `true`/`false`:
  - `pull_request`: diffs the checked-out merge commit against its first parent
    (`HEAD^1..HEAD`, checkout `fetch-depth: 2`), which is what the PR changes on current main.
  - `push`: diffs against `event.before`.
  - `workflow_dispatch` (new trigger) always runs the simulators.
  - Anything it can't prove unrelated runs them: a non-merge HEAD, a missing parent, an
    empty, all-zero or unfetchable `before`, a failing `git diff`, or an unknown event.
- The `changes` job and the `&ios_steps` in-job gate both call the script. Only `true` or
  `false` is accepted as output. The step fails on anything else instead of writing `match=`.
- The concurrency group now includes `github.event_name`, so a dispatch on main and a
  pending push run can't drop each other.
- `scripts/ci/ios-ci-gate_test.sh` runs in ci.yml's build job. It builds a throwaway repo
  that reproduces the stale-base case and asserts the old formula matches while the gate
  says `false`. It also covers every fail-safe, push against a real bare `origin` (including a
  fetched before SHA), and pins the workflow wiring.

## Root cause (corrects the card)
On universal-till#2973 (run 49117745846) `base.sha` was ccc0e85, which was exactly the
merge-base, not a stale tip. The bug was diffing **any** base against the merge commit: the
merge commit also holds everything main gained since the PR branched (224 commits there,
including `scripts/ci/ios-changed-files.sh` itself). Using `git merge-base` but still diffing
against `github.sha` would not have fixed it.

## Findings
1. **medium — fixed.** `decide "$(git diff …)"` ignored a failing `git diff`. `set -e`
   doesn't catch a failed command substitution used as an argument, so the empty list gave
   `false` and the simulators were skipped. The output is now captured first, and a failure
   runs the simulators. Tested with a `git` shim that fails `diff`.
2. **medium — fixed.** `echo "match=$(bash …gate…)"` hid the gate's exit status, so a usage
   error or a missing script gave `match=` and skipped every macOS job while the run showed
   green. The output is now assigned and checked with `case`, and the step fails on anything
   else. The wiring test pins this.
3. **low — fixed.** A `workflow_dispatch` on main shared the push concurrency group, so a
   later push could drop the pending dispatch. The group now keys on the event.
4. **test gaps (Tester mutation run) — fixed.** The non-merge HEAD case used an iOS commit,
   so it passed by coincidence; it now uses a non-iOS commit. Push-path diff failure is now
   covered. Other nits fixed: the shallow clone moved inside the trap dir, and its
   detached-HEAD advice is silenced.

## Verified beyond unit tests
- Real incident replay: b193af1 merged onto 1276189 and cloned with `--depth 2`. The gate
  says `false` and lists the PR's 11 files; the old formula sees 928 files and matches. A
  merge that adds an `ios/` commit says `true`.
- A real `set -euo pipefail` step: a usage error fails the step, a diff failure gives
  `match=true`, and garbage output gives `::error::`.
- shellcheck 0.11.0 reports 0 issues. `guard-ci-tests-sandboxed`,
  `ios-testflight-workflow_test`, and every guard in the build job pass. actionlint's 3
  findings already exist on main.

## Risk noted
This branch touches ios-ci files, so its own simulators run. If main's iPad launch shot is
already blank (the card's second question), this PR's simulator job goes red for a reason
that was already there. Neither simulator job is a required check. The merge's push run on
main gives the card its "real run on main". A blank shot gets a fix or a card naming the
cause.

## Follow-ups
- The same base.sha-vs-merge pattern is in `android-ci.yml:63`, the `e2e.yml` webkit-phone
  gate and the `ci.yml` libc-fork proof. All of them fail toward running, so they waste
  runner time but never skip coverage. They are added as a line on epic #3046.

Pre-flight: help topic n/a (CI only); docs-shots n/a; reference page n/a (no ut-docs page documents the ios-ci gate; the workflow header comments are updated); README n/a; en.json/en.meta n/a; follow-ups → epic #3046 line.
