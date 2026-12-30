# universal-till rules

## Where to look
- Full standards → `ut-docs/reference/coding-standards.md`
- ADRs → `ut-docs/adr/`
- CI → `.github/workflows/ci.yml`
- User help → `web/help/`
- Review records → `docs/code-reviews/`
- Prior detail/reference → `docs/claude-md-reference.md`

This is the offline-first POS host (Go, SQLite, HTMX). Accepted ADRs bind until superseded. Validate all external input.

## Rules to know before coding
- Checkout must complete fully offline. Offline/sync/install state uses nonblocking chips/banners; never block the kiosk flow with a modal. Status, lock, and exit-to-OS remain reachable except on self-order customer pages; staff mode keeps them reachable. A hidden full-screen UI must not hide kiosk exit.
- Never use `showModal()` on till surfaces except self-order kiosk dialogs; use `.show()` over `#ut-scrim`. Never use native `window.confirm`; confirm with `UT.confirm(..., {opener})` or `hx-confirm`, and act only on true.
- Money uses `internal/money.Money` integer minor units; convert only at DB/DTO boundaries. Basis-point rates are `int64`.
- Use translation keys for all user-facing strings and only English locale keys in code PRs; other translations come from Weblate. RTL uses logical CSS properties.
- Plugins are Ed25519-verified before execution. Never run unverified plugins. Channel plugins are never installed/loaded on tills. Preserve released host-function contracts. One active layout preset only; fail closed on errors.
- Files that register `/self-order` or `/api/self-order/*` routes use `KioskEngine`, never the cashier `Engine`.
- A new migration takes exactly the next number after main; a merged one is never edited.
- Before committing: `gofmt -l .`, `go build ./...`, `go test ./...`, `golangci-lint run ./...`, `shellcheck scripts/ci/*.sh` and the guards of the `build` job in `ci.yml`.
- If repo-wide search looks polluted by stale agent worktrees, run `make prune-worktrees`.
- No secrets in logs or committed files. Keep accepted plugin trust, WASM, offline-first and server-rendered HTMX decisions.
- Before a feature is done, update affected docs/help and README; ship the user-manual topic with the feature. Record code review, then merge from a feature branch.

## CI-enforced rules
- Raw SQL location → `scripts/ci/guard-data-access.sh`
- Migrations append-only and ordered → `TestShippedMigrationsUnchanged`, `scripts/ci/guard-migration-order.sh`
- catimport version bump → `scripts/ci/guard-catimport-version.sh`
- Cloud mirror PR link → `scripts/ci/guard-cloud-mirror-link.sh`
- Card data excluded from schema → `scripts/ci/guard-card-data-schema.sh`
- Modal/confirm and kiosk isolation → `scripts/ci/guard-no-showmodal.sh`, `scripts/ci/guard-no-native-confirm.sh`, `scripts/ci/guard-kiosk-engine.sh`, `TestHxConfirm_EveryOpenerNamesItsVerb`, `TestUTConfirm_EveryCallerNamesItsVerb`
- English-only keys, metadata, Android keys, RTL CSS → `scripts/ci/guard-i18n.sh`, `scripts/ci/guard-i18n-meta.sh`, `scripts/ci/guard-android-i18n.sh`, `scripts/ci/guard-rtl-logical-css.sh`
- Never claim certification outcomes → `scripts/ci/guard-compliance-claims.sh`
- Never name themes for competitors or imply imitation → `scripts/ci/guard-competitor-naming.sh`
- Allowlisted company addresses only → `scripts/ci/guard-mail-addresses.sh`
- Public docs never link private repos → `scripts/ci/guard-private-repo-links.mjs`
- Country/vendor/vertical integration logic stays out of core → `scripts/ci/guard-core-neutral.sh`
- Fixed test dates → `scripts/ci/guard-fixed-dates.sh`
- Help and required CI checks → `.github/workflows/ci.yml`
- Released host-function contracts → `hostfunctions_test.go`, `scripts/ci/guard-host-functions.sh`
- Help route/topic/breadcrumb/term rules → `guard-help-topics.sh`, `guard-help-drift.sh`, `guard-help-breadcrumbs.sh`, `guard-help-terms.sh`

More detail, exceptions, and historical context → `docs/claude-md-reference.md`.
