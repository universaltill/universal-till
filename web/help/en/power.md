---
id: power
title: Power panel (end of day, update, restart, close, turn off)
section: Setting up your shop
order: 141
public: true
summary: The Power button on the left rail, under Lock, opens End of day, says whether the till is up to date, installs a waiting update before closing, and restarts or closes the app or, on a Raspberry Pi till set up for it, turns the device off.
keywords: [power, up to date, which version, restart, shutdown, turn off, close, quit, end of day, close the day, z report, update and close, update and turn off, automatic update, standby, lock, tablet]
---

# Power panel (end of day, update, restart, close, turn off)

The **Power** button sits on the left rail directly under **Lock**, on every screen where Lock is, admin pages included. It is not shown on a self-order kiosk's customer screens, the same as Lock. Tap it to open a small panel; the sale screen stays visible behind it.

![The Power panel: End of day, the update line and the actions](img/power-panel.png)

## How to use it

1. Tap **Power**.
2. By default, the panel does not ask for a PIN. A manager can switch on a manager PIN in Settings → Staff & security → Power actions. When switched on, enter a manager's PIN to continue. A self-order kiosk, and a phone or computer that opens the till over the network, always ask for the PIN.
3. Tap what you need and confirm the named action:
   - **Restart app** closes Universal Till and opens it again; the screen comes back by itself. It restarts the app, not your data: nothing is deleted, settings stay and sales waiting to sync are kept. Settings → Display → **Restart the till** does the same.
   - **Close app** saves, stops the app cleanly and leaves it closed. On a computer, open it again from the desktop or start menu. On an Android tablet it returns to the tablet's home screen; the tablet itself stays on, so **to turn the tablet off, hold its own power button**.
   - **Turn off the device** saves, then switches the whole device off. It only appears on a Linux till, such as a Raspberry Pi, that has been set up to allow it. This is off by default: until it is switched on for the device, the panel says so and you turn the device off with its own power switch. Press the device's power button to start it again.

Only the actions this device can really do are shown. A Windows or macOS computer, and an Android tablet, never show **Turn off the device**. A till that its operating system restarts by itself whenever it stops (a Raspberry Pi kiosk) does not show **Close app**, because it would only reopen; use **Turn off the device** there if it is switched on for the device, otherwise the device's own power switch.

**Close app** is also hidden whenever the till runs as a system service (on Linux, under systemd, as the Raspberry Pi package installs it): the service manager starts it again a few seconds after it stops, so "close" would only be a slow restart. Use **Restart app** there, or **Turn off the device** if it is switched on for the device.

## End of day

The first entry in the panel is **End of day**. It opens **Reports → Day-end (EOD)**, where you run the end-of-day report and print it (see [Reports & end of day](/help/reports)). It needs no PIN in the panel: the report page asks for what it needs, exactly as when you open it from Reports.

When the till has sales since the last day close, the panel says **Today is not closed yet. Close the day first?** above that entry. It is a reminder only. You can still close or turn off the till without closing the day, for example when another till closes the day for the shop.

A cashier who may not open Reports sees a sentence instead of the button: only a manager can close the day. The manager signs in and opens the panel again.

## Is this till up to date?

Under End of day the panel always says where the update stands:

| The panel says | What to do |
|---|---|
| **The till is up to date** | Nothing. |
| **Version … is ready** | Use **Update and close** or **Update and turn off** below it. On an Android till the button is **Update now**. |
| **Getting version …** | Keep selling. The till is downloading it. Open the panel again in a few minutes. |
| **Version … is being installed** | Wait. The till restarts by itself. |
| **Version … is installed. Press Restart app** | Press **Restart app** when no sale is open. |
| **It always takes the main till's version** | This is an additional till. Update the main till; this one follows. |
| **The device's app store updates it** | Nothing here. Google Play or the App Store does it. |
| **This till cannot install it by itself** | Get the new version from the download page and install it by hand. |
| **It is not ready for this computer yet** | Nothing. The till looks again every hour and offers it when it is there. |
| **It could not look for a newer one** | Check the internet connection, then open the panel again. The till keeps selling. |
| **Test build**, or **looking for new versions is switched off** | Whoever set this till up chose that. |

If the last try to install an update failed, the panel says why, until the next try or restart.

## Update and close

![A new version is ready: Update and close](img/power-update.png)

When a newer version of Universal Till is ready for this till, the panel shows **Update and close**, and on a till that can turn its device off also **Update and turn off**. A till that can do neither shows **Update and restart**. Enter a manager PIN if the panel asks, then tap the named action. The small update window opens: tap **Update now** there.

What happens: the till installs the update, starts once on the new version, and then closes the app or turns the device off by itself. Leave the device on until it has finished; the window stays in front and says where it is ("Installing the update…", "The update is installed. Closing the app…").

If the update must be downloaded first, the window shows how much has arrived. Nobody can sell on this till until it is done. Without internet the window says so after some seconds, and the till can be used again.

If the update cannot be installed, the window says so, the till stays open on the version it had, and you can close it with **Close app** or **Turn off the device**.

**No button needed.** With automatic updates switched on (Settings → Software update; on unless you switched it off), a till that has already downloaded an update installs it by itself when you use **Close app** or **Turn off the device**: the panel says "Version … is downloaded" before you press them. Nothing is downloaded at that moment, so closing is never held up by the internet. This is how a till that is switched off every evening stays up to date; a till that is left on overnight updates in the night instead (see [Software updates](/help/updates)).

Not everywhere:

- An **additional till** is only offered the version its main till already runs. Update the main till first; the additional tills follow.
- A **Windows computer** or a **Mac with the installed app** downloads the update when you press **Update and close**, so it needs the internet at that moment; closing with a plain **Close app** does not update it.
- A till installed from an app store has no update button here; the update line says who installs it.

## When it says no

An action is refused while a sale, a self-order or table order, a payment, a shift close, an end of day or a check of the receipt-signing device is in progress. An update waits for a running refund in the same way. The reason shows in the panel and nothing is changed: finish or park the sale, wait for the payment, then try again. A wrong PIN is refused too, and your PIN field is cleared.

At the end of the day, close any open shift, run **End of day** from this panel, then use **Turn off the device** (a Pi where it is switched on; otherwise its power switch) or **Close app** (computer) and, on a tablet, hold its power button.

## For installers

**Turn off the device** works through one fixed command, `systemctl poweroff`, run through `sudo -n` by the till's service user. Both programs are taken only from `/usr/bin` or `/bin`. The till only offers the button when the system already allows that exact command without a password, and only checks when the kiosk setup's permission file `/etc/sudoers.d/unitill-power` exists. The permission is off by default, also on the automatic first-boot setup: the kiosk setup script installs it only when it is run with `--power-grant` (`sudo bash unitill-kiosk-setup.sh --power-grant`), once per device. That single permission grants nothing else. Running the setup again without the option leaves an installed permission as it is; `sudo rm -f /etc/sudoers.d/unitill-power` takes it away. Removing the till (`apt remove unitill-pos`) removes it too. Without it the panel shows **Restart app** as usual and a note that turning the device off is not switched on.
