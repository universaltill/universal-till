---
id: recovery
title: Recovery screen
section: Running the business
order: 255
public: true
summary: What you see if the till fails to start, and what each action on that screen does.
keywords: [recovery, error, won't start, crash, safe mode, corrupt, log, log file, troubleshooting, does not start, does not open, stuck, frozen]
---

# Recovery screen

If the till fails to start (most often a software update that didn't
finish cleanly, or the storage device running out of space), it shows a
recovery screen instead of a blank or frozen screen — this screen can't
carry its own "?" link back to this manual, since the till itself isn't
running normally yet, so find this topic from the manual's own search or
topic list instead.

Your data is never touched by a failed start on its own — today the
recovery screen only ever reads (the read-only safe-mode view below); it
never writes anything.

## What the screen shows

- A small status label, a calm explanation of what happened, and a **reference
  code** — read this out if you call support.
- When the failure happened during a database update specifically, or the app is older than the data, a
  **safe mode** section appears with a link to see (and export) **today's
  sales**, read-only, while the underlying problem is being fixed — so you
  can still tell a customer their total or print today's figures even
  while the till itself won't fully start. The safe-mode link only appears on
  the till itself; if you open this screen from another computer, it says so
  instead.

## A checked copy before every database update

Before the till applies a pending database update, it makes a copy of its
data and checks that the copy opens and holds the same records. Up to three recent
copies stay (the newest copy for each earlier database version is kept
first) in the `snapshots` folder next to the till's database; they are
not the backups listed under Backups. If the device does not have enough
free space for that copy (about two and a half times the size of the
database), the update is not applied, nothing is changed, and the screen
says the till is out of storage space. Free up space on the device, then
restart the till.

## The update runs on a copy

The till never changes its saved data with an update it has not tried first.
It runs the update on a copy and checks the copy: the data opens cleanly and
every sale, payment and tax amount (in total and for each day) matches. Only
then does the copy take the place of the saved data, and the previous file is
kept in the `quarantine` folder next to the database. If the copy does not
check out, the till builds a fresh database and carries every table over by
column name, with sales and tax rows copied unchanged, checks that the same way
and switches only when it matches. If that fails too, nothing is changed and
the recovery page shows its reference code. You do not have to do anything in
either case.

## If it says the app is older than your data

This happens when a newer version of Universal Till has already used this
till's data (for example after installing an older or test build over it),
so this copy can't open it. **Your data is safe and nothing has been lost.**
Install the latest version of Universal Till on this device, the same way you
installed it before. If an automatic update did not finish, the till's log
names the version that was being installed; install that version (or the
latest) again. The till starts normally once it's installed. There is
nothing to press on this message, because starting again with the same older
copy can't change the result. Safe mode (above) still lets you see today's
sales on the till itself in the meantime. Leave the till's files as they are:
nothing needs removing to fix this.

## What the recovery page shows

The page shows a small status label (for example **Update paused**,
**Storage full** or **Newer data found**), one calm sentence and a
**reference code**. There is no Retry button: starting again with the same
copy and the same data can only give the same result. The technical detail is
not shown here: it is written to the till's log (see below). Quote the reference code when you
contact support. Depending on the cause, the fix may be a further software
update, or restoring the till's last automatic backup (see the Backups topic);
support will tell you which. Your saved data is not changed while this page is
showing.

## Where the till's log is

The till writes a technical log that support may ask for:

- **Windows:** `%LOCALAPPDATA%\UniversalTill\logs` — paste that into the File Explorer address bar.
- **Mac:** `~/Library/Application Support/UniversalTill/logs`
- **Linux desktop:** `~/.local/share/universal-till/logs`
- **Linux till installed as a service:** `/opt/unitill/data/logs`

`till.log` is the newest file, `till.log.1` to `till.log.4` are older ones, and `desktop.log` is the app window's own log. Passwords and tokens are removed before anything is written, and the folder never grows past about 25 MB. While the till is running, a manager can also find the folder under Settings → Diagnostic mode → **Log files**, with buttons to copy its path and a diagnostics summary to send to support. The Android app does not write these files. When the till shows this screen, the log's first line for that start names the version, program path and data folder, so support can tell which build ran.

## If the app opens a "could not start" window

On a Windows, Mac or Linux computer, the app can open a window titled
"Universal Till could not start" instead of the till. It appears when the
till program stopped right after it was opened, so there is nothing to show
yet. It is not the recovery screen above: that one needs the till program to
be running. The window also shows the folder with the log files and, in
small text, a technical detail for support.
The window is in your computer's language when the till is available in
it, otherwise in English. On a Windows computer without WebView2 (see the
next section) the same message opens in your default web browser instead.

1. Close the window and open Universal Till again.
2. If it still does not start, reinstall Universal Till from the latest
   installer. Reinstalling keeps your sales, items and settings.
3. If you need help, send support the `desktop.log` and `till.log` files
   from the folder the window shows (see "Where the till's log is" above).

## On Windows: the till opens in your web browser instead of its own window

The till's window on Windows is drawn by a Windows component called
WebView2. If WebView2 can't start — most often right after Windows updated
it in the background while an old copy was still running — the till no
longer closes straight away. It opens in your default web browser
instead, at the same address, and works normally there. Restart the
computer when convenient; the till's own window comes back after the
restart. If it doesn't, send support the `desktop.log` file from the log
folder above: it records why the window couldn't open.

## On an Android till: starting takes long, or the till could not start

The first start after an update can take a few minutes, because the till
updates its data first. The screen then says "Starting the till" and, while
the data is updated, which step it is at. Leave the device switched on and
wait: there is no need to close the app. If the step has not changed for half
an hour, contact support before you switch the device off.

If the till cannot start, the screen says "The till could not start" with a
**Try again** button and a short line for support. Tap **Try again**, or leave
the app and open it again: it tries again by itself. If it keeps failing, send
support a photo of that line.

## On an Android till: a single page fails to load

This is different from the recovery screen above, which is about the
**whole till** failing to start. Here the till is running fine, but one
page briefly couldn't load — the network blipped mid-navigation, or the
till's own service was still coming up. A grey bar reading "This page
couldn't load" appears at the bottom of the screen with a **Back to
till** button; tap it to return to the sale screen. The screen above the
bar may briefly show a technical message in English regardless of your
till's language — that's normal, just use the button below it. If it
keeps happening, contact support with which screen you were trying to
open.
