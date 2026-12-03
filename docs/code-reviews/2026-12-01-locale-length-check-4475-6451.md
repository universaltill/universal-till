# Review: 1024x600 length check per locale (ut-docs#4475) + CLAUDE.md help wording (ut-docs#6451)

Epic ut-docs#4354. Branch `feat/4354-length-check-help-wording`. Reviewer: Claude Opus 5.5 (Dev was
Sonnet), one combined Reviewer for the batch, 2026-12-01. Tester record:
`unitill/temp/epic-language-service/test.md`.

## What shipped
- `e2e/tests-i18n-audit/lib/max-length.js` (+ 8 node unit tests): static max_length check in code
  points, against `web/i18n-meta/en.meta.json`.
- `e2e/tests-i18n-audit/length-render.spec.ts`: viewport asserted 1024x600; static + render check per
  locale (`UT_LENGTH_AUDIT_LOCALES`), qps fixture proving both detectors find a known problem.
- `scripts/ci/audit-locale-length.sh` (overlay from ut-translations or `--locale-file/--locale`
  pairs, symlinks refused); `audit-locale-render.sh` names its own spec.
- `locale-render-audit.yml`: unit-test step, de length step (hard on PRs), es/pt/tr report-only.
- `CLAUDE.md`: help bullet says translated topics are committed under `web/help/<locale>/`, Weblate
  has no help component yet (#6451).

## Security read
`pull_request` (not `_target`), no secret in the workflow, read-only permissions, inputs reach shell
via env only; scripts quote everything, validate tags by regex and refuse symlinks. Nothing new is
exposed.

## Findings
| # | Severity | Finding | Outcome |
|---|---|---|---|
| D2 | Medium (detector coverage) | Render check skips `clientWidth <= 1`, i.e. every `display:inline` holder: a key on a `<span>` inside a `<button>` is never measured, so "de 0 render findings" covers block/inline-block holders only. | **Deferred** → follow-up on ut-docs#4354 (comment 7299267517): a geometry change to a PR-blocking check cannot be verified without a browser (disk 6 GB, Playwright not runnable). The gap is now stated in the spec header so nobody reads 0 findings as full coverage. |
| D3 | Nit | `e2e/tests-i18n-audit/fixtures/**` path duplicated by `e2e/tests-i18n-audit/**`. | **Fixed** (removed). |
| D5 | Nit | Spec hard-coded `http://127.0.0.1:8091` for the translate-mode cookie. | **Fixed**: cookie uses the `baseURL` fixture from the config (as `audit-locale-render.spec.ts` does); throws if absent. |

## Verification (Reviewer, personally)
- `node --test e2e/tests-i18n-audit/lib/max-length_test.js`: 8 pass, 0 fail.
- Spec syntax after the edit: `module.stripTypeScriptTypes` + `vm.Script` parse OK (no `npm ci`).
- `actionlint .github/workflows/locale-render-audit.yml` clean; `shellcheck` on both scripts clean.
- Not run (disk 6 GB < 25 GB floor, per brief): `go build/test`, `npm ci`, Playwright (the render half,
  the qps render fixture and the de render audit). No `.go` file changed. **The render half of #4475
  stays unverified by Tester and Reviewer; the first CI run of `locale-render-audit` on the PR is its
  gate** (dev's local run: 5 passed).

Pre-flight: en.json/meta n/a (no key); help topic n/a (no shop-visible change); README n/a; ADR n/a;
follow-ups → ut-docs#4354 comment.

## Verdict
#6451 **PASS**. #4475 **PASS with conditions**: static half verified; render half must go green in the
PR's `locale-render-audit` CI run before merge; D2 follow-up open.
