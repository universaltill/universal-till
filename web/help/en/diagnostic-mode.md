---
id: diagnostic-mode
title: Diagnostic mode and logs
section: Running the business
order: 256
public: true
summary: What diagnostic mode is, how support gives you an activation code, how to turn it on and off, and how to get the till's log on a desktop, a Raspberry Pi, an Android device or an iPhone/iPad.
keywords: [diagnostic mode, diagnostics, activation code, support, log, log file, till.log, copy log, android, ios, troubleshooting]
---

# Diagnostic mode and logs

Diagnostic mode lets Universal Till support see what a till is doing when something goes wrong that they cannot reproduce. It is off unless you turn it on, and it is always visible while it is on.

## What diagnostic mode is

While it is on, the till sends structured technical events to support: which plugin answered what kind of question, where a tax rate came from, table and order status changes, and app and plugin versions. It never sends receipts, prices, product names or notes. A small pulse icon with a dot stays in the menu bar on every screen the whole time, so nobody can miss that it is on.

## How support gives you a code

You never turn diagnostic mode on by yourself, and support cannot turn it on without you. When support needs it, a member of the support team issues a one-time **activation code** for your shop and sends it to you. The code works for one till only, can be used once and lapses after a day if nobody uses it; if it lapses, ask support for a new one. Issuing a code is recorded on support's side.

## How to turn it on

1. On the till that has the problem, sign in as a manager or owner.
2. Open **Settings** and the **Diagnostic mode** card (it is under **More settings**).
3. Type the activation code and press **Turn on diagnostic mode**.

The card then shows when it started and a session reference. Quote that reference if you call support. Diagnostic mode stays on across restarts and updates.

## How to turn it off

Press **Turn off diagnostic mode** on the same card. It works offline and takes effect immediately. Before it stops, the till tells you how many events have not been uploaded yet; they are discarded, not sent. Support can also end the session from their side, and the card then says so. Turning it on or off is recorded in the audit log.

## Getting the till's log

Under the card, **Log files** depends on the device:

- **Desktop and Raspberry Pi:** the till writes `till.log` (newest) and `till.log.1` to `till.log.4` (older) to a folder shown on the card, at most 25 MB in total. Press **Copy folder path**, open the folder in your file manager and send support the files. See [Recovery screen](/help/recovery) for where the folder is on each system.
- **Android and iOS:** these apps write no log file. The card instead shows **Recent events**: the last warnings and errors since the app started, kept in memory, newest 200 at most. Each line has only a time, a level, the part of the till involved and a short problem type such as `timeout` or `disk_full`. Press **Copy recent events** and paste it into your message to support. It never contains receipts, prices, product names or customer details. Closing the app clears it. While diagnostic mode is on, support also receives these events by upload, so you usually do not need to send anything.

On every device, **Show diagnostics summary** and **Copy diagnostics** give the short summary (app version, data folder, cloud address, registration state) that support asks for first.
