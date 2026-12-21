---
id: power
title: Power panel (restart, close, turn off)
section: Setting up your shop
order: 141
public: true
summary: The Power button on the left rail, under Lock, restarts or closes the app and, on a Raspberry Pi till set up for it, turns the device off, each with a manager PIN.
keywords: [power, restart, shutdown, turn off, close, quit, end of day, standby, lock, tablet]
---

# Power panel (restart, close, turn off)

The **Power** button sits on the left rail directly under **Lock**, on every screen where Lock is, admin pages included. It is not shown on a self-order kiosk's customer screens, the same as Lock. Tap it to open a small panel; the sale screen stays visible behind it.

## How to use it

1. Tap **Power**.
2. Type a manager PIN. A cashier can open the panel, but only a manager's PIN lets an action go ahead.
3. Tap what you need and confirm:
   - **Restart app** closes Universal Till and opens it again; the screen comes back by itself. It restarts the app, not your data: nothing is deleted, settings stay and sales waiting to sync are kept. Settings → Display → **Restart the till** does the same.
   - **Close app** saves, stops the app cleanly and leaves it closed. On a computer, open it again from the desktop or start menu. On an Android tablet it returns to the tablet's home screen; the tablet itself stays on, so **to turn the tablet off, hold its own power button**.
   - **Turn off the device** saves, then switches the whole device off. It only appears on a Linux till, such as a Raspberry Pi, that has been set up to allow it. This is off by default: until it is switched on for the device, the panel says so and you turn the device off with its own power switch. Press the device's power button to start it again.

Only the actions this device can really do are shown. A Windows or macOS computer, and an Android tablet, never show **Turn off the device**. A till that its operating system restarts by itself whenever it stops (a Raspberry Pi kiosk) does not show **Close app**, because it would only reopen; use **Turn off the device** there if it is switched on for the device, otherwise the device's own power switch.

**Close app** is also hidden whenever the till runs as a system service (on Linux, under systemd, as the Raspberry Pi package installs it): the service manager starts it again a few seconds after it stops, so "close" would only be a slow restart. Use **Restart app** there, or **Turn off the device** if it is switched on for the device.

## When it says no

An action is refused while a sale, a self-order or table order, a payment, a shift close or a check of the receipt-signing device is in progress. The reason shows in the panel and nothing is changed: finish or park the sale, wait for the payment, then try again. A wrong PIN is refused too, and your PIN field is cleared.

At the end of the day, close any open shift first, then use **Turn off the device** (a Pi where it is switched on; otherwise its power switch) or **Close app** (computer) and, on a tablet, hold its power button.

## For installers

**Turn off the device** works through one fixed command, `systemctl poweroff`, run through `sudo -n` by the till's service user. Both programs are taken only from `/usr/bin` or `/bin`. The till only offers the button when the system already allows that exact command without a password, and only checks when the kiosk setup's permission file `/etc/sudoers.d/unitill-power` exists. The permission is off by default, also on the automatic first-boot setup: the kiosk setup script installs it only when it is run with `--power-grant` (`sudo bash unitill-kiosk-setup.sh --power-grant`), once per device. That single permission grants nothing else. Running the setup again without the option leaves an installed permission as it is; `sudo rm -f /etc/sudoers.d/unitill-power` takes it away. Removing the till (`apt remove unitill-pos`) removes it too. Without it the panel shows **Restart app** as usual and a note that turning the device off is not switched on.
