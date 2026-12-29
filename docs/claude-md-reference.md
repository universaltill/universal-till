# Full text of the rules before 2026-12-29

`CLAUDE.md` is the short version that is loaded every time. The rules below still apply where the short version says nothing; where the two differ, `CLAUDE.md` wins.

# universal-till — rules for working in this repo

The offline-first **POS host** (Go, SQLite, HTMX). Full standards: `ut-docs`
→ `reference/coding-standards.md`. Rules only here — the *why* is in the
linked ut-docs issue; full pre-2026-09-23 wording: `git log -p CLAUDE.md`.

## Data access — repository pattern (`scripts/ci/guard-data-access.sh`)
- Within `internal/`, raw SQL lives only in `internal/data` (repositories)
  and `internal/db` (migrations). One-off `main.go` seed/smoke tooling under
  `scripts/` and `e2e/` (e.g. `scripts/e2e_seed`, `e2e/seed_faq`) is
  test-support, not domain code. Passing `*sql.DB`/`*sql.Tx` through the
  domain is fine; the query text is not — add a repo method.
- Migrations (`internal/db/migrations/`) are **append-only, always** — frozen
  the moment they merge (ADR-0100). Statement edits fail
  `TestShippedMigrationsUnchanged` and would brick installed tills;
  comment-only edits are fine. Add a new `NNN_*.sql` and pin its checksum in
  `internal/db/shipped_migrations_test.go` (the failure message prints it).
  A new, renamed or dropped table also updates `reimport_manifest.go`
  (ADR-0257).
- A PR adds exactly the next numbers after its base's highest, without a
  hole (`scripts/ci/guard-migration-order.sh`): a till skips every file at or
  below its highest applied number, and the nightly builds from main. A PR
  holding a later number stays red until the lower ones are merged.

## Shared catimport module (ADR-0164, `scripts/ci/guard-catimport-version.sh`)
- A PR changing `catimport/` Go source, `go.mod` or `go.sum` bumps
  `catimport/VERSION` (patch fix, minor new name); `catimport-tag.yml` tags
  `catimport/vX.Y.Z` on merge — never push that tag by hand (#5882).

## Cloud mirrors (ut-docs#7869, `scripts/ci/guard-cloud-mirror-link.sh`)
- A PR changing a file in `scripts/ci/cloud-mirror-files.txt` links its
  ut-cloud PR in the description (`ut-cloud#N`, `universaltill/ut-cloud#N` or
  the PR URL) or carries a line `cloud-mirror:none <reason>`; ut-cloud pins the
  list (a new mirror: add the path here first). Workflow
  `cloud-mirror-link.yml` re-runs on description edits.

## Card data (ADR-0127, `scripts/ci/guard-card-data-schema.sh`)
- Card data lives only in the PSP's vault: no migration names a card
  number, BIN/IIN, CVV/CVC, track data or PIN block (last4, brand, expiry,
  PSP token ids are fine). Reviewed exception: same-line
  `-- card-data:allow <reason>`; frozen migrations go in
  `scripts/ci/card-data-schema-allowlist.txt` with a reason (#3372).

## Offline-first
- Checkout is never blocked by the network; a full sale completes offline.
- Offline/sync/install state → status chips/banners, never modal blockers in
  the kiosk flow.
- Status, lock and exit-to-OS stay reachable on every surface, admin
  included — except on a self-order kiosk's own customer pages, where they
  must be unreachable (the axis is the device's kiosk mode, not
  admin-vs-sale); a staff session on that till keeps them (#4324). A
  full-screen dialog over the nav rail must keep a compact affordance for
  all three. Kiosk exit can't live only in the web UI it hides. (#1999,
  #1513; coding-standards §10.)
- No `showModal()` on till surfaces, whatever the dialog's size: it makes
  the status bar inert. Use `.show()` in a fixed frame over the shared
  `#ut-scrim`; only self-order kiosk dialogs may stay modal
  (`scripts/ci/guard-no-showmodal.sh`, reviewed exception
  `showmodal:allow <reason>`; ut-docs#2097).
- No native `window.confirm` on till surfaces: ask with `UT.confirm(q,
  {opener}) → Promise<boolean>` (`web/public/till-confirm.js`) or
  `hx-confirm`; act only on `true`. Fallbacks for a missing
  `till-confirm.js`/`#ut-confirm` carry same-line `native-confirm:allow
  <reason>` (`scripts/ci/guard-no-native-confirm.sh`; ut-docs#6116).
  Every `hx-confirm` opener names its verb on the same tag:
  `data-confirm-ok="{{ T "key" }}"` (optional `data-confirm-dismiss`);
  `TestHxConfirm_EveryOpenerNamesItsVerb` (ut-docs#6117).
  Every JS `UT.confirm(` caller passes a non-empty `ok` in its options
  (`TestUTConfirm_EveryCallerNamesItsVerb`, escape `confirm-verb:allow
  <reason>`; ut-docs#6148).

## Self-order kiosk isolation (`scripts/ci/guard-kiosk-engine.sh`)
- The kiosk basket is `common.Deps.KioskEngine`, separate from the cashier's
  `Engine` (ADR-0020, #449). `/self-order` and `/api/self-order/*` are
  auth-exempt, so a file registering those routes must never reference
  `Engine` in code — any `<var>.Engine`, whatever the receiver's name;
  comment-only lines are exempt. Reviewed exception:
  `// kiosk-engine-guard:allow <reason>`.

## Money
- Amounts are `internal/money.Money` (integer minor units). Convert only at
  DB/DTO boundaries with `money.FromMinor(x)` / `m.Minor()`. Basis-point
  rates stay `int64`.

## API, formats, i18n
- Responses `{ "data": …, "error": null }`; JSON snake_case; ISO-8601 dates.
- No hardcoded user-facing strings: templates use `{{ T "key" }}`, and every
  key exists in `web/locales/en.json` (the only required locale; code PRs
  add English only, other languages come from Weblate, ADR-0160 §2) —
  `scripts/ci/guard-i18n.sh`. Go-side menu labels are `nav.*` keys.
- Every `en.json` key has metadata in `web/i18n-meta/en.meta.json`:
  `description` and `review` (`legal`|`standard`) required, `placeholders`
  (one meaning per verb), optional `max_length`/`plural`/`area`; namespaces
  map to areas in `areas.json`. A placeholder change on an existing key
  needs a new key; legal namespaces need `review: legal` or a reviewed
  `"review_exception"`. Pre-existing keys sit in the shrink-only
  `i18n-baseline/key-meta-baseline.txt` — describe one, delete its line
  (`scripts/ci/guard-i18n-meta.sh`, ADR-0160, #4362).
- Android `values/strings.xml` keys need an entry in
  `android/i18n/strings.meta.json` (a subset of `en.meta.json`'s fields: `description`, `review`,
  `placeholders`, `max_length`;
  `scripts/ci/guard-android-i18n.sh`, ut-docs#7501).
- Inline `<script>` text is user-facing too: use a page-local
  `var T = { key: "{{ T "some.key" }}" }` (see
  `web/ui/partials/bugreport_panel.html`). The guard also scans
  `web/public/**/*.js` (not `vendor/`). Reviewed legacy exception:
  same-line `// i18n:ignore` (#205, #453).
- RTL: `dir` comes from the locale (`httpx.IsRTL`); use logical CSS
  properties (`margin-inline-start`, `text-align: start`), never left/right
  (`scripts/ci/guard-rtl-logical-css.sh`; shrink-only
  `rtl-css-baseline.txt`; reviewed exception `rtl:allow <reason>`; #4375).
- Other languages come only from Weblate (`ut-translations`, ADR-0160):
  never add or edit a translation in a code PR; a wrong string is fixed in
  Weblate. e2e and the de render audit read German from ut-translations
  (`scripts/ci/build-locale-overlay.sh`).
- Validate all external input (users, plugins, devices).

## Compliance wording (ADR-0040, `scripts/ci/guard-compliance-claims.sh`)
- Never claim a certification outcome ("GoBD-compliant",
  "revisionssicher"/audit-proof, "certified by the Finanzamt", or that we file
  the §146a Abs. 4 AO notification). Describe what the software does. Full
  allow/forbid list: ut-docs#667. Scans `web/locales/*.json`, `web/help/**`,
  `web/ui/**`. Reviewed exception: `compliance-claim:allow`.

## Competitor naming (ADR-0106, `scripts/ci/guard-competitor-naming.sh`)
- Never name a layout/theme plugin after a competitor or describe the
  product as imitating one ("SumUp-style", "like Zettle"). Name presets for
  what they do. Scans `web/locales/*.json`, `web/help/**`, `web/ui/**`,
  `plugins/**/plugin.json` (+ their `locales/`). Reviewed exception
  (help/UI only): same-line `naming-rule:allow`.

## Mail addresses (ut-docs#4229, `scripts/ci/guard-mail-addresses.sh`)
- Only allow-listed `@universaltill.com` addresses (real M365 aliases, send-only
  senders, test data) in tracked files; the list is inline in the guard,
  byte-identical in four repos — see ut-docs `reference/mail-addresses.md`.
  Reviewed exception: same-line `mail-address:allow <reason>`.

## Public docs never link private repos (ut-docs#7841, `scripts/ci/guard-private-repo-links.mjs`)
- This repo is public: no tracked doc/page/string links a `github.com/universaltill/<repo>` that is not on the guard's inline public allow-list (ut-docs, ut-cloud, ut-infra … are private — a visitor gets a 404). Name the record as plain text (`ADR-0047`, `ut-docs#3046`, ut-docs `reference/x.md`); never copy private docs in. A repo joins the list only after `--verify` shows it PUBLIC; the script and its test are byte-identical in ut-translations (ut-docs `reference/public-repo-links.md`). Per-repo excludes (with reason) in `scripts/ci/private-repo-links.config.json` (`docs/code-reviews/` is excluded — new records still write plain text); reviewed exception: same-line `private-repo-link:allow <reason>`.

## Core neutrality (#2848, ADR-0121 §11; `scripts/ci/guard-core-neutral.sh`)
- Country, vendor, vertical and integration code ships in its ut-plugin-* repo; core Go never tests a curated list of country codes, vendor names or plugin IDs (#2888).
- Shrink-only allow-list `scripts/ci/core-neutral-allowlist.txt` (each entry cites its move card); reviewed exception: same-line `// core-neutral:allow <reason>`.

## Plugins
- Installed plugins are Ed25519-verified before they run
  (`internal/plugins/manifest_verifier.go`). Never run an unverified plugin.
- A `layout` entry's config may set `"role": "preset"` (ADR-0106; any other
  role value is refused): only one preset can be active — refused at
  `PersistManifest`, `/enable` (409) and `Rollback`, mirroring the
  fiscal-sign exclusive group; fail closed on DB error.

- A manifest whose `hosts` lacks `till` (type `channel`, ADR-0169, #4759) is
  listed, never installed or loaded on a till: `Manifest.RefuseOnTill` in
  `PersistManifest`, both installers and `WasmRuntime.Sync`. The `channel`
  block stays in `manifest.go` (ut-cloud's signing mirror reads it there).

- A function a plugin may import (module `ut`) is listed in
  `internal/plugins/hostfunctions.json` with its shape and the first release
  that has it; the marketplace and the plugins' CI work out the needed till
  version from it. A new function, or one with a changed shape, gets the
  planned release; released entries never change
  (`hostfunctions_test.go`; the release run checks it with
  `scripts/ci/guard-host-functions.sh`; ut-docs#8865).

## Test fixtures (ut-docs#5467, `scripts/ci/guard-fixed-dates.sh`)
- A fixed date within 60 days of today in a `*_test.go` / `*.spec.ts`
  line fails CI: derive it from `time.Now()`, move it out of range, or mark a
  value no real-clock check reads with same-line `fixed-date:ok <reason>`.

## Agent worktree hygiene
- `.claude/worktrees/` accumulates stale agent worktrees that pollute
  repo-wide greps (#1567). Run `make prune-worktrees` periodically or when a
  search looks off — it only removes worktrees that are merged into
  `origin/main`, clean, and older than 3 days.

## Before committing
- `gofmt -l .` (no output), `go build ./...`, `go test ./...`,
  `golangci-lint run ./...` (0 issues; only the `unused` linter is enabled;
  `cmd/unitill-desktop` excluded — #1581), `shellcheck scripts/ci/*.sh` (0
  issues; a needed suppression is a targeted `# shellcheck disable=SCxxxx`
  with the reason on the line above — no prose on the directive line, never a
  blanket suppression), and **every guard in
  `.github/workflows/ci.yml`'s `build` job** (read the job for the current
  list).
- A guard's `_test.sh` that plants or rewrites files runs in a throwaway copy
  (`source scripts/ci/guard-test-sandbox.sh; enter_guard_test_sandbox
  <paths>`), never the real tree — `guard-ci-tests-sandboxed.sh` (#4311).
- `android-ci.yml` runs on every PR (no `paths:` filter — it was unreliable;
  it skips SDK/NDK setup internally via `git diff` unless `android/**` or
  `mobile/**` changed): Gradle build against the generated `.aar` plus
  `scripts/ci/guard-gobind-skip.sh` (#1658, #1735).
- Separate path-scoped gating workflows — never make them required checks
  (most PRs get no run):
  - `adr-taxonomy-guard` job in `ci.yml` for `CanonicalTypes` changes:
    `guard-adr-plugin-taxonomy.sh` + `guard-adr-taxonomy-drift.sh` check
    ut-docs ADRs (needs `DOCS_READ_TOKEN`; skips with a warning without it).
    Merge the ut-docs ADR-0002 PR first. Historical counts in an ADR:
    `<!-- taxonomy-count:historical -->` (#2134, #2159).
  - `webkit-phone` job in `e2e.yml`: runs `playwright.webkit.config.ts`
    (phone-named specs and the `*-zoom-<n>.spec.ts` ADR-0122 zoom contract
    specs, ut-docs#7451, in WebKit) when a PR touches `web/**`/`e2e/**`/`e2e.yml`, always
    on push to main; skips green otherwise via in-job git diff, never a
    required check (ut-docs#3734).
  - `docs-shots-determinism.yml` for docs-shots harness changes (paths in
    its `on:` block; + weekly cron, `workflow_dispatch`): two runs must
    produce byte-identical PNGs and `manifest.json` (#2184).
  - `fixed-date-window.yml` (daily cron + `workflow_dispatch`, no PR
    trigger, never gates): runs `guard-fixed-dates.sh` on `main` so a
    fixture date entering the 60-day window is flagged before an unrelated
    PR turns red (#5467).
  - `docs-shots-locale-drift.yml` (weekly cron + `workflow_dispatch`, no
    PR trigger, never gates): regenerates docs-shots on `main` and keeps one
    `docs-shots-drift` issue listing screenshots stale through
    `web/locales/**`-only changes; never commits (#4582).
  - `desktop-darwin.yml` for `cmd/unitill-desktop/**` / `web/locales/**`:
    builds and vets the macOS shell (cgo/Objective-C) on `macos-15`, which
    otherwise compiled only at release time (ut-docs#5021); also `go test`s
    every package with darwin-only files (paths `internal/selfupdate/**`,
    `internal/lantls/**`, `internal/diskspace/**`, `**/*_darwin{,_test}.go`;
    of `internal/db` only `lock_unix.go` triggers it; ut-docs#5279).
  - `locale-render-audit.yml` for i18n wiring / `e2e/tests-i18n-audit/**`:
    renders pages in German and fails on untranslated English; fails for
    real on PRs (push: report only, ADR-0160; PR defers keys new in the PR and
    pre-existing keys the de pack merely lags on, #2805/#5583); exceptions in `e2e/tests-i18n-audit/allowlist.json`;
    `UT_LOCALE_AUDIT_STRICT=1` (`scripts/ci/audit-locale-render.sh`) makes a
    missing pack checkout a hard failure, not a skip (#2300).
- Feature branch; review record in `docs/code-reviews/<date>-<topic>.md`;
  then merge. No secrets in logs or committed files.

## Decisions & documentation (ut-docs `adr/`, ADR-0007)
- ADRs are binding; changing course needs a superseding ADR first.
  Significant choices get an ADR before code; non-trivial features start
  from a short spec in ut-docs.
- Standing decisions: in-process WASM plugins (wazero), processes only for
  hardware plugins (ADR-0001); fixed 22-type taxonomy (ADR-0002, amended by
  ADR-0010, ADR-0088 B); offline-first, vendored assets (ADR-0003);
  server-rendered HTMX, no SPA (ADR-0008).
- Behaviour changes update the affected doc (`docs/reference/`, guides,
  `architecture/plugin-architecture.md`) in the same session.
- **The user manual ships with the feature** (#324): update the `web/help/`
  topic (prose, steps, `make docs-shots` screenshots) in the same branch. A
  new page needs a topic claiming its `routes:` and a `?` link; a section
  inside a claimed page uses `{{ helpLink "topic-id" }}`.
  `guard-help-topics.sh` checks route coverage and topic consistency;
  `guard-help-drift.sh` only warns when a translation drifts from English
  (English-only help topics merge; translated topics are committed under
  `web/help/<locale>/` — Weblate has no help component yet,
  `ut-docs/reference/translation.md`).
  `guard-help-breadcrumbs.sh`: a translated `Settings → X` breadcrumb must use
  the locale's own label for that section; shrink-only baseline
  `scripts/ci/i18n-baseline/help-breadcrumb-baseline.txt` (#4696). It also
  fails any `→` in a help topic of an `httpx.IsRTL` locale: write `←`
  (ut-docs#5644).
  `guard-help-terms.sh`: a translated topic uses the locale UI's own word for
  a role or thing (de: "Manager", never "Führungskraft"); entries in
  `scripts/ci/help-terms.txt`; exception `help-term:allow <reason>` (#5243).
- Keep `README.md` current in the same session whenever a change makes it
  stale.
