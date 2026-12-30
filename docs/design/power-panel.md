# Power panel (rail button next to Lock) - step 1

Owner request 2026-12-20 (ut-docs#8118 follow-up): "restart or turning off the till should be a button like the lock; it shows shutdown and restart; restart means restart the APP, not the data." Step 2 (standby mode and using that time to update the till) is out of scope.

## What it is

A **Power** button in the session chip (`web/ui/partials/session_chip.html`), directly under Lock. It opens `#power-panel` (base.html), a compact non-modal dialog (`.show()` over `#ut-scrim`, never `showModal()`). Because the button lives in the session chip it is hidden wherever Lock is: self-order customer pages do not use `base.html` at all, a staff session keeps both (#4324). Admin pages share the same layout, so it is reachable everywhere Lock is.

The panel body is a server-rendered fragment (`GET /ui/power-panel`) listing only what this device can really do. The per-till `security.power_pin` setting is off by default for every shop type; only a manager who switches it on gets a manager PIN field. Each action is confirmed in `UT.confirm` and posts `POST /api/power/{restart,close,off}`. Enter/Go in the PIN field starts Close app when offered, through that same confirmation.

## Actions and capability checks (server-side, `internal/powerctl`)

| Action | Offered when | Mechanism |
|---|---|---|
| Restart app | `procrestart.Supported()` (re-exec on Linux/macOS, in-process restarter on Android) | the existing `procrestart.Restart` |
| Close app | Android: a native bridge is registered (MainActivity resumed, not the on-reader app). Elsewhere: the process has a quit hook and is not supervised | Android: `mobile.PowerBridge.CloseApp` stops the till (bounded 8 s), releases the kiosk pin, `finishAndRemoveTask`, ends the process. Desktop: `app.Run` cancels its own context, the same path as Ctrl-C/SIGTERM |
| Turn off the device | Linux only, and root or (`/etc/sudoers.d/unitill-power` exists and `sudo -n -l systemctl poweroff` succeeds; cached 60 s). No grant file: sudo is never asked | `sudo -n systemctl poweroff` (plain `systemctl poweroff` as root), both binaries by absolute path from `/usr/bin` or `/bin` only, never `PATH`. One constant argv, no shell, nothing from the request reaches it |

Never offered: Turn off on Android, Windows, macOS (Android only lets a device owner do it; the panel says to use the tablet's own power button). Close app is not offered under systemd (`INVOCATION_ID` set): the shipped unit has `Restart=always`, so a clean exit would be a restart three seconds later, which is a lie. On a Pi kiosk the choices are therefore Restart app and Turn off the device.

## Privilege (the Pi)

The till runs as the unprivileged `pos` user. **The poweroff grant ships OFF** (owner sign-off pending): `packaging/linux/unitill-kiosk-setup.sh` installs it only with `--power-grant` (`parse_setup_args`; never on the first-boot `--auto` run, `TestKioskSetupPowerGrantIsOptIn`), once per device, and a run without the flag leaves an existing grant alone. Without it, `powerctl.PowerOffNotEnabled` (Linux, not root, trusted systemctl, no grant file; no sudo call) makes the panel show `power.off.not_enabled` instead of the button; Restart and Close are unaffected. With the flag the script installs a second sudoers drop-in, `/etc/sudoers.d/unitill-power`, containing exactly `pos ALL=(root) NOPASSWD: <systemctl> poweroff`. Same safe write as the existing kiosk grant, both now through `place_sudoers_dropin`: dot-prefixed `mktemp` inside `/etc/sudoers.d`, a check that the temp file holds exactly the intended one-line rule (a failed or short write is never placed: `visudo -c` alone accepts an empty file or a rule cut after the systemctl path), `chown root:root`, `chmod 0440`, `visudo -c`, then `mv -f` onto the real name (same directory: an atomic rename); every step is non-fatal under `set -e` and an EXIT trap removes a leftover temp file. `<systemctl>` is never taken from `PATH`: only `/usr/bin/systemctl` or `/bin/systemctl`, resolved with `readlink -f` to one of those names, owned by uid 0 and not group/other-writable (`trusted_systemctl`); otherwise both grants are skipped with a warning. `apt remove` (postremove) deletes both drop-ins; the setup's Undo header names them. Kept separate so the window-mode grant stays four calls. polkit was considered and rejected: it needs a rules file keyed on the user and unit and is harder to verify than one sudoers line that the existing setup already uses. A till without the grant never shows the button: the till asks sudo (`sudo -n -l`) only when `/etc/sudoers.d/unitill-power` exists, and the probe must then allow exactly `systemctl poweroff`. Existing tills get the button only after the setup script is re-run with `--power-grant`; nothing is changed on any device by this branch.

## Gates (all three actions, same order as the existing restart)

1. capability, then "already going down" (shared flag with restart), then the busy blocker (sale, self-order/table order, payment, card reader, shift close, fiscal check, auto-update) before any PIN check, so a refusal never spends an attempt;
2. when the setting is on, a blank PIN is refused without calling `AuthorizeManager` (no lockout burn); wrong PIN 403; locked out 429. A correct PIN belonging only to a non-manager has its own Power refusal and counts as one failed attempt. When the setting is off, the existing signed-in staff-session rules apply;
3. after the PIN the going-down flag is set and the blocker is re-checked, which also makes basket edits refuse (`tillRestartRefusesEdit`);
4. an audit row (`till_restart`, `till_close`, `till_poweroff`) is written before the action;
5. Close responds first and stops 1.5 s later; after 15 seconds, a still-answering app is reported and Close app becomes Try again. Turn off runs the OS call synchronously so a refusal reaches the operator, and clears the flag on failure. After an accepted poweroff the flag stays set (the OS is about to stop the process); if the OS never follows through, the flag's 3-minute TTL (`tillRestartingTTL`) clears it.

## Drain

Close app drains through the existing `app.Run` shutdown (background services, async print work, plugins, SQLite close). Turn off hands the OS the request; systemd then stops the till with SIGTERM, which is that same shutdown. Restart keeps today's behaviour (plugins stopped, re-exec; SQLite WAL is crash-safe). No new drain code was written. A sync-outbox flush before the action is not added: unsynced sales stay in the local database and sync after the next start.

## Routes

`GET /ui/power-panel`, `POST /api/power/restart|close|off`. All four are on the demo deny list, so a demo till does not draw the Power button at all (and a failed panel load shows `power.error.generic` instead of an empty panel). The POSTs refuse a cross-origin request (`sameOriginRequest`, 403 `cross_origin`) and read the PIN from the POST body only (`r.PostForm`; a query-string PIN is ignored, as on `POST /api/settings/till-restart`).

None of the four is in the board-session shell paths (`shellGetPaths` / `shellPostPaths`, `internal/auth/middleware.go`). Decision (review 2026-12-21): an idle order board or kitchen display is narrowed so it keeps updating unattended; the Power panel is a person's tap, not the shell's own traffic, so on a narrowed board it revokes the narrow session and the PIN pad asks for sign-in before any manager-PIN prompt appears (a 401 to the panel's POST reloads to the PIN pad). An active, signed-in board session is unaffected. Pinned by `TestPowerPanelIsNotBoardScoped`. Settings -> Display "Restart the till" and `POST /api/settings/till-restart` are untouched.

## Core neutrality

Nothing here names a country, vendor or plugin. No ADR is needed: it composes ADR-0003-style offline rules, the existing restart (ut-docs#8118) and the existing sudoers precedent (ut-docs#883).
