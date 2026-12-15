# Review: Ubuntu apt sources on a runner image that ships none (ut-docs#8089)

Branch `fix/8089-ubuntu-apt-sources` (universal-till). Built by Sonnet (Dev),
designed by Opus (BA + Architect), tested and reviewed independently by Opus
(a different model from the author).

## Change
- `scripts/ci/ensure-ubuntu-apt-sources.sh` (new): on an Ubuntu host whose apt
  sources name no Ubuntu archive (GitHub image ubuntu-26.04 20261207.23.1
  shipped only packages.microsoft.com, so `apt-get install nsis` failed), it
  writes `sources.list.d/ubuntu.sources` (deb822: archive/security, or ports for
  non-x86, `Signed-By` the distro keyring). A missing keyring or codename exits
  1; it never writes `trusted=yes` or relaxes verification. Prints a
  `::warning::` when it repairs. No-op on a healthy or non-Ubuntu host.
- `scripts/ci/guard-apt-ubuntu-sources.sh` (new): fails a workflow job on a
  non-macOS/Windows runner whose `run:` uses `apt(-get) update|install` or
  `playwright install --with-deps` before the ensure script in the same job.
  Exception: same-line `apt-sources:allow <reason>`.
- Both have hermetic `_test.sh` suites (mktemp only), wired with the guard into
  ci.yml's `build` job ("Ubuntu apt sources (ut-docs#8089)").
- Every apt / `--with-deps` step on a Linux runner now runs
  `sudo bash scripts/ci/ensure-ubuntu-apt-sources.sh` first: ci.yml (build nsis,
  desktop-shell x2, e2e, armv7-seccomp), e2e.yml (x2), locale-render-audit.yml,
  docs-shots-determinism.yml, docs-shots-locale-drift.yml, msstore-submit.yml,
  publish-installer.yml, release.yml (linux-shells, goreleaser x2,
  windows-installer).

## Findings and triage
| id | sev | finding | outcome |
|---|---|---|---|
| H1 | high | On every **healthy** GitHub image the script misread the sources as broken: runner-images `configure-apt-sources.sh` rewrites every archive/security URI to `mirror+file:/etc/apt/apt-mirrors.txt` (checked against its current source), so no archive host appears in `sources.list`/`ubuntu.sources`. On 24.04/26.04 the script would then **overwrite** `/etc/apt/sources.list.d/ubuntu.sources` (dropping the Azure mirror failover for plain archive.ubuntu.com) and print `::warning::` on every run; on 22.04 it added a second set of sources. The dev tests had no mirror+file fixture. | Fixed: `has_ubuntu_source` also follows `mirror+file:<path>` entries and accepts them when that list names an Ubuntu host. Three tests added (deb822 and one-line mirror+file of Ubuntu hosts left untouched with no warning; mirror+file of a missing list still repaired); the first two failed before the fix ("adding http://archive.ubuntu.com/ubuntu for resolute"), pass after. |
| L1 | low | `grep -vE '^#' f \| grep -Eq HOSTS` under `pipefail`: `grep -q` exiting early can SIGPIPE the first grep and turn a match into a miss on a large file. | Fixed: a single `grep -Eq "^[^#]*HOSTS" f` (also ignores a trailing `#` comment). |
| L2 | low | Guard only sees `run:` text: apt run inside a called script (`e2e/scripts/docs-shots.sh` via `make docs-shots`, `packaging/windows/install-osslsigncode.sh`) is invisible to it. | Accepted: every current caller runs the ensure step earlier in the same job (checked); noted as the guard's documented scope. |
| L3 | low | Guard treats a matrix `runs-on` as Linux; a future matrix mixing Windows would be asked to run `sudo bash …` there. | Accepted: no such job today; the step would need `if: runner.os == 'Linux'`, which the guard does not read — fix the guard when such a job appears. |
| N1 | nit | `ensure` test: when the first case fails, case 2's `cat` of the missing file aborts the suite under `set -e` (still exits non-zero, later cases skipped). | Left. |
| N2 | nit | Guard counts any line containing `ensure-ubuntu-apt-sources.sh` (e.g. an `echo`) as the ensure call. | Left. |

Workflow edits checked one by one: each call follows the job's checkout;
relative paths match the step's `working-directory` (`tests/e2e` →
`../../scripts`, `e2e` → `../scripts`); every patched job runs on
`ubuntu-*` (release `linux-shells` matrix is ubuntu-22.04 / -arm only); the
one-line `run:` conversions keep the same command; steps with `if:` keep it
and the ensure call sits inside them. Release jobs check out the tag, which
will carry the script once this merges. `sudo` only runs a repo script the
job already trusts; the generated file is 0644 and moved into place atomically.

## Verification
- `ensure-ubuntu-apt-sources_test.sh` (17 cases) and
  `guard-apt-ubuntu-sources_test.sh` (15 cases) pass; guard on the real tree:
  ok (24 workflow files); `shellcheck scripts/ci/*.sh` (0.11.0) clean;
  `guard-ci-tests-sandboxed.sh`, `guard-pipefail-grep-q.sh`,
  `guard-retired-runner-images.sh`, `guard-mail-addresses.sh`,
  `guard-private-repo-links.mjs` pass; sibling workflow-reading suites
  (release-job-timeouts, windows-signing, retired-runner-images, ci-runner-retry,
  ci-heavy-tests, release-runner-retry) pass; all workflows `yaml.safe_load`.
- False-pass check (file copied aside, broken, restored, `diff` identical):
  dropping `Signed-By`, forcing `has_ubuntu_source` true, removing the keyring
  check, never appending a guard finding, and ignoring step order each made
  the suites fail.
- Driven run: a mktemp `/etc/apt` copy holding only a packages.microsoft.com
  `.sources` and os-release `ID=ubuntu VERSION_CODENAME=resolute`; the script
  wrote `ubuntu.sources`, `apt-get --print-uris update` parsed it, and a real
  `apt-get update` (sourceparts/lists/cache all in the temp dir, nothing under
  /etc written) fetched resolute, -updates, -backports and -security with the
  signatures verified by the real keyring; `apt-cache policy nsis` then showed
  candidate 3.10-2ubuntu2 from resolute/universe. Against a copy of this
  host's real (healthy) `/etc/apt`: no-op.
- Not verified: a run on the broken GitHub image itself (CI will show it), and
  actionlint (not installed). No Go change, so no `go test`.

Pre-flight: help topic n/a (CI only, no till behaviour); `make docs-shots` n/a;
`en.json`/`en.meta.json` n/a (no strings); `docs/reference/` n/a; README n/a
(CI guards are not listed there); follow-ups none (L2/L3 accepted above).

Verdict: approve after H1/L1 fixes.
