# Power panel (rail button next to Lock) - step 1

Owner request 2026-12-20 (ut-docs#8118 follow-up): "restart or turning off the till should be a button like the lock; it shows shutdown and restart; restart means restart the APP, not the data." Step 2 (standby mode and using that time to update the till) is out of scope.

## What it is

A **Power** button in the session chip (`web/ui/partials/session_chip.html`), directly under Lock. It opens `#power-panel` (base.html), a compact non-modal dialog (`.show()` over `#ut-scrim`, never `showModal()`). Because the button lives in the session chip it is hidden wherever Lock is: self-order customer pages do not use `base.html` at all, a staff session keeps both (#4324). Admin pages share the same layout, so it is reachable everywhere Lock is.

The panel body is a server-rendered fragment (`GET /ui/power-panel`) listing only what this device can really do. One manager PIN field (an ordinary input, so the on-screen keyboard attaches like every other field) serves all actions; each action is confirmed in `UT.confirm` and posts `POST /api/power/{restart,close,off}`.

## Actions and capability checks (server-side, `internal/powerctl`)

| Action | Offered when | Mechanism |
|---|---|---|
| Restart app | `procrestart.Supported()` (re-exec on Linux/macOS, in-process restarter on Android) | the existing `procrestart.Restart` |
| Close app | Android: a native bridge is registered (MainActivity resumed, not the on-reader app). Elsewhere: the process has a quit hook and is not supervised | Android: `mobile.PowerBridge.CloseApp` stops the till (bounded 8 s), releases the kiosk pin, `finishAndRemoveTask`, ends the process. Desktop: `app.Run` cancels its own context, the same path as Ctrl-C/SIGTERM |
| Turn off the device | Linux only, and root or `sudo -n -l systemctl poweroff` succeeds (cached 60 s) | `sudo -n systemctl poweroff` (plain `systemctl poweroff` as root). One constant argv, no shell, nothing from the request reaches it |

Never offered: Turn off on Android, Windows, macOS (Android only lets a device owner do it; the panel says to use the tablet's own power button). Close app is not offered under systemd (`INVOCATION_ID` set): the shipped unit has `Restart=always`, so a clean exit would be a restart three seconds later, which is a lie. On a Pi kiosk the choices are therefore Restart app and Turn off the device.

## Privilege (the Pi)

The till runs as the unprivileged `pos` user. `packaging/linux/unitill-kiosk-setup.sh` now installs a second sudoers drop-in, `/etc/sudoers.d/unitill-power`, containing exactly `pos ALL=(root) NOPASSWD: <systemctl> poweroff`. Same safe write as the existing kiosk grant (dot-prefixed temp, `visudo -c`, then `install`), kept separate so the window-mode grant stays four calls. polkit was considered and rejected: it needs a rules file keyed on the user and unit and is harder to verify than one sudoers line that the existing setup already uses. A till without the grant never shows the button (the `sudo -n -l` probe fails). Existing tills get the button only after the setup script is re-run; nothing is changed on any device by this branch.

## Gates (all three actions, same order as the existing restart)

1. capability, then "already going down" (shared flag with restart), then the busy blocker (sale, self-order/table order, payment, card reader, shift close, fiscal check, auto-update) before the PIN, so a refusal never spends an attempt;
2. a blank PIN is refused without calling `AuthorizeManager` (no lockout burn); wrong PIN 403; locked out 429;
3. after the PIN the going-down flag is set and the blocker is re-checked, which also makes basket edits refuse (`tillRestartRefusesEdit`);
4. an audit row (`till_restart`, `till_close`, `till_poweroff`) is written before the action;
5. Close responds first and stops 1.5 s later; Turn off runs the OS call synchronously so a refusal reaches the operator, and clears the flag on failure.

## Drain

Close app drains through the existing `app.Run` shutdown (background services, async print work, plugins, SQLite close). Turn off hands the OS the request; systemd then stops the till with SIGTERM, which is that same shutdown. Restart keeps today's behaviour (plugins stopped, re-exec; SQLite WAL is crash-safe). No new drain code was written. A sync-outbox flush before the action is not added: unsynced sales stay in the local database and sync after the next start.

## Routes

`GET /ui/power-panel`, `POST /api/power/restart|close|off`. All four are on the demo deny list and in the board-session shell paths (the manager PIN is the gate). Settings -> Display "Restart the till" and `POST /api/settings/till-restart` are untouched.

## Core neutrality

Nothing here names a country, vendor or plugin. No ADR is needed: it composes ADR-0003-style offline rules, the existing restart (ut-docs#8118) and the existing sudoers precedent (ut-docs#883).
