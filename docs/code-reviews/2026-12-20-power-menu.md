# Review: Power panel, step 1 (ut-docs#8118 follow-up)

Date: 2026-12-20. Branch `feat/power-menu`, local only (not pushed, no PR). Author-written record; an independent review is still needed before merge.

Design: `docs/design/power-panel.md`. No ADR needed; core neutral (guard-core-neutral passes).

## What changed
- `internal/powerctl` (new): capability probes and the only two OS actions. `internal/pages/power_api.go`: panel fragment and three PIN-gated handlers reusing the restart's blocker, going-down flag and audit. `internal/app/app.go`: `Run` registers its own cancel as the quit hook. `mobile/mobile.go` + `MainActivity.kt`: `PowerBridge`. Rail button in `session_chip.html`, dialog in `base.html`, `web/public/power-panel.js`, CSS, `power` icon, i18n (en + meta, area `common`), help topic `power`, display.md pointer. `kiosk-setup.sh`: scoped `poweroff` sudoers drop-in. Demo deny list and board shell paths updated.

## Checked
- Go: `internal/powerctl`, `mobile`, `packaging`, `internal/uislot`, `internal/httpx`, `internal/auth`, `internal/app` pass; `internal/pages` focused tests (Power, restart, demo classification, shell paths) pass.
- e2e (auth project, own server on another port because 8092 was taken by another session): `power-panel-8118` (7 tests incl. kiosk-page hiding, refusal with a sale open, RTL) pass twice; rail specs 1346, 1423 (count 13 -> 14 updated), phone drawer, lock-over-scrim pass. `record-dialog-lock-status-reachable-6125` has two wheel-scroll failures that fail identically on an unmodified origin/main build.
- Guards run clean: i18n, i18n-meta, rtl, no-showmodal, no-native-confirm, compliance, competitor, core-neutral, help topics, e2e-fixtures-import, deadcode baseline (the Android setter is an exported slot, not a new function).

## Findings (author's own)
- Medium, by design: Close app is not offered on systemd-run tills (`Restart=always` would restart them); Pi tills get Restart and Turn off only.
- Medium, unverified: Kotlin `PowerCloseBridge` was not compiled or run (no Android build here); Linux poweroff was only run through stubs.
- Low: Turn off appears on an existing Pi only after the kiosk setup script is re-run (adds `/etc/sudoers.d/unitill-power`).
- Low: restart still re-execs without an explicit outbox flush (unchanged behaviour); unsynced sales stay local and sync after start.
- Low: desktop shell behaviour when the server child exits after Close app is unverified.
- Docs-shots: the help topic gained no screenshot and Settings pixels did not change; the new rail button moves pixels on every docs shot that shows the rail, so `Docs-Shots-Unchanged: true` is NOT claimed. A Linux `make docs-shots` regenerate is needed (never on macOS).
