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

## Independent review fixes (2026-12-21)
Every behaviour fix was test-first (red, then green).
- Sudoers grants (`unitill-kiosk-setup.sh`): systemctl only from `/usr/bin` or `/bin`, resolved with `readlink -f`, root-owned and not group/other-writable (`trusted_systemctl`), else skipped with a warning; placed by `place_sudoers_dropin` (root:root 0440, `visudo -c`, atomic `mv -f`), non-fatal under `set -e`, EXIT trap removes temp files. `postremove.sh` and the portable uninstaller remove both drop-ins; the Undo header names them. Shell behaviour tests are Linux-only (GNU stat); run in a Linux container locally.
- Board sessions: the Power panel's routes left `shellGetPaths` / `shellPostPaths`; on an idle (narrowed) board the panel asks for sign-in first. Decision recorded in `docs/design/power-panel.md`.
- Power POSTs refuse cross-origin requests (403 `cross_origin`); the PIN is read from the POST body only (Power and `POST /api/settings/till-restart`).
- `internal/powerctl`: sudo and systemctl by absolute path from `/usr/bin` or `/bin`; no `sudo -n -l` probe unless `/etc/sudoers.d/unitill-power` exists.
- Demo till: no Power button; a failed panel load shows `power.error.generic`.
- Still open: Kotlin `PowerCloseBridge` is uncompiled locally (no Android SDK here); android-ci must prove it.

## Second Fable pass (on the fixes, 2026-12-21)
0 BLOCKING. SHOULD-FIX S1, fixed: `cat > "$TMP" << EOF || true` swallowed a failed or short write, and real `visudo -c` accepts an empty file and a rule cut right after the systemctl path (which would grant every systemctl verb). `place_sudoers_dropin` now takes the intended rule as a third argument and refuses to place a temp file that does not hold exactly that one line. Red: `TestPlaceSudoersDropin` accepted and placed an empty file, a cut rule, an extra rule and a different action (8 errors); green after. `TestSudoersExpectedRuleMatchesHeredoc` pins that each grant passes its own heredoc line. S2 checked: the `test-rest` job (ubuntu) runs `go test` over `./packaging`, so the Linux-only `TestTrustedSystemctlBehaviour` runs in CI. N7 fixed (design doc: the probe runs only when the drop-in exists). Verified on real Debian bookworm by the reviewer: `pos` may run exactly `/usr/bin/systemctl poweroff`; `reboot` and `poweroff --force` are refused.

## Grant ships OFF (2026-12-21, owner rule: awaiting decision = ship dark)
Change: `unitill-kiosk-setup.sh` installs `/etc/sudoers.d/unitill-power` only with `--power-grant` (`parse_setup_args`), never on a default or first-boot `--auto` run; the kiosk grant and all hardening are unchanged. Without the grant, `powerctl.PowerOffNotEnabled` (Linux, not root, trusted systemctl, no grant file; no sudo call) makes the Power panel show `power.off.not_enabled` instead of the button; Restart and Close are unaffected, and `POST /api/power/off` still refuses.
Red first: `TestKioskSetupPowerGrantIsOptIn` (runs the script's own parse and power block with stubs) placed the grant on a default and `--auto` run; the panel subtest failed "no reason shown"; `TestPowerOffNotEnabled_*` did not build. Green after.

Fable review of this delta: 0 BLOCKING, 2 SHOULD-FIX, both fixed.
- S1: help text still pointed Pi users at Turn off the device as always there (`power.md` summary and three lines, `display.md`): reworded to "if it is switched on for the device".
- S2: the test skipped the script between the parse and the block. It now also asserts that `POWER_GRANT=` is assigned only inside `parse_setup_args` and that the script calls `parse_setup_args "$@"`. A mutation (`[ "$AUTO" = 1 ] && POWER_GRANT=1` after the parse) turns it red.
- NITs fixed: unknown options warn on stderr (never exit); `max_length` on the new key; design doc says re-run "with `--power-grant`"; template key renamed `offNotEnabled`.
- NITs left: a permission error on `/etc/sudoers.d` hides the note (Debian/trixie has it at 0755, so the note shows there); the note is uncached while `canOff` is cached for 60 s, so for up to a minute after installing the grant neither shows.

## CI follow-ups (2026-12-21)
- `TestUnboundedRoutesMatchAppJS` flagged `POST /api/power/restart` (`/restart` keyword); declared in `timedOnPurpose` (sent with fetch(), answers before the restart starts).
- e2e `power-panel-8118.spec.ts` assumed a plain-process till. On a GitHub-hosted runner, the till inherits `INVOCATION_ID` from the runner service, so Close app is correctly hidden. Ubuntu's `/etc/sudoers.d` is 0750, so `grantExists` treats the permission error as "maybe" and probes. The runner user's passwordless sudo then really allows `systemctl poweroff`, so Turn off is correctly offered. The spec now asserts Close and Turn off only when drawn (and Turn off absent off Linux), and never presses them. This confirms review NIT 4: on a distro whose `/etc/sudoers.d` is 0750, a till without the grant shows neither the button nor the note. That fails closed and is unchanged here; Pi OS / Debian use 0755, so the note shows on the target image.
