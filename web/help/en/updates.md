---
id: updates
title: Software updates
section: Connecting & extending
order: 350
public: true
summary: The till checks for new versions and tells you when one is available; on most platforms it updates itself with one click.
keywords: [update, version, upgrade, schedule]
---

# Software updates

![Software update card](img/updates-card.png)

The till checks for new versions and tells you when one is available; on most platforms it updates itself with one click.

The quickest way to see where a till stands: tap **Power** on the left rail. The [Power panel](/help/power) always says whether the till is up to date.

## How to use it

<!-- plan-purchase -->

## Update from the till

1. Settings → Software update → Check now shows whether you are up to date.
2. When a new version is out, tap **Update now**: in the status bar at the bottom, in Settings → Software update, in the [Power panel](/help/power) or in a notification. They all open the same small window. It says which version comes and that the till restarts. Tap **Update now** there, or **Not now** to leave everything as it is.
3. While the update runs, the window stays in front and nothing behind it can be used. It shows each step and how much is downloaded: "Checking for the update…", "Downloading update… 40%", "Checking the download…", "Installing…" and "Restarting…". While it is still downloading, **Stop, update later** ends it and you can sell again at once; nothing is changed. When it installs or restarts there is no way back: do not switch the till off then. When the new version runs, the window says "Updated to version …" and closes by itself.
4. If a sale, an order, a payment, a refund, a shift close, an end of day or a check of the receipt-signing device is open, the window says so and does not start. Finish it, then tap **Try again**. If something is opened while the update downloads, for example a self-order, the window says that the update is ready and waits. You can close the window. **The update then installs by itself, and the till restarts, as soon as that is finished**: do not start the next sale before the till is back.
5. If the update cannot be installed, the window says why in one sentence. Tap **Try again**, or **Close** and keep selling on the version you have.
6. When the till has already downloaded the update (automatic updates on), the status bar says "Update v… ready, installs at 03:12". **Install now** opens the same window and installs that copy: nothing is downloaded again and no internet is needed. **Skip this window** leaves tonight's update time out; the same update installs at the next one, and the chip then says "installs tomorrow at …". A cashier sees the sentence but not the buttons. Inside the update time while a sale is open, it reads "installs when no sale is open".
   Where the till can't install an update itself, for example a portable Windows zip, the window has a button to the download page instead. On a kiosk without in-app update it's just plain text with nothing to tap. On a Linux till that updates automatically but can't write to its own install folder, the chip says the till can't install the update by itself and links to this page: reinstall the latest .deb package — that makes the folder writable again (for any other kind of install, give the till's user write access to its folder) — and the next night's update runs as usual.
7. On a Linux computer, the desktop app also restarts itself within about a minute when a system upgrade (apt) installs a new version, and if the till's page stops showing in its window, the app reloads it by itself until the till answers again.
8. A till that runs a test build (a pre-release or nightly build) isn't offered releases from here, because a release can be older than the data the test build has already written, and installing it could stop the till opening its data. **Check now** says "This till runs a test build, so new releases aren't installed from here", the update chip stays hidden, and nightly automatic updates skip it. The till keeps working as it is. To move it to a release, install a newer build by hand.
9. A new version can come out a little before its file for every kind of computer is ready, most often for the Mac. The till is then not offered the version: **Check now** says "Version … is not ready for this computer yet", the update chip stays hidden, and nothing is downloaded. The till looks again every hour and offers the update as soon as the file is there. An additional till waits in the same way before it follows its main till. If the till says that a version "is not made for this kind of computer", waiting does not help: Universal Till is not made for that computer, for example a Mac with an Intel processor.

## Update from my.

In my.universaltill.com the owner or a manager can press **Update now** on one till's page. The till looks for a newer version and installs it as soon as no sale, payment or end of day is open. It works with automatic updates switched off too. An additional till installs its main till's version. A till that gets its updates from an app store, or an Android till, is updated on the device.

## If the download is slow or stops

1. On a slow connection the window reads "Retrying (try 3)…". A download that is interrupted continues where it stopped, and one that is slow but still moving is never cut off. If nothing arrives for about two minutes, or there is no internet, the window says so and the till can be used again.
2. Before anything is installed, the till checks the finished download against the update's signed safety check file. If it doesn't match, the update isn't installed.
3. An automatic update at night keeps trying longer, about 10 minutes for each part, and does not stop you selling. It tries again the next night.
4. If it keeps failing, check that this till can reach the internet and that the network doesn't block downloads from the update servers, then try again.

<!-- /plan-purchase -->

The Google Play and App Store versions of the app are updated by the store, not by the till. Settings → Software update → **Check for updates** opens the same small window: on Google Play it has a button that opens the app's page there, where you tap Update. The App Store installs new versions by itself when automatic updates are switched on in the device's settings. What's new, below, still works.

<!-- plan-purchase -->

## Automatic updates

The till updates itself overnight unless you switch it off.

1. Settings → Software update → Update automatically is on from the start, at 03:00. Each till picks its own moment in the 30 minutes after that time, so several tills don't all restart at once. On a Raspberry Pi, Linux or a portable Mac install, the till downloads and checks a new version as soon as it sees it, even while you are selling, and installs that copy at the update time. The download doesn't need to happen again, and the install works without an internet connection.
2. It never restarts in the middle of a sale. If a basket (including a self-order or table order) still has items, it waits until the basket is empty. It waits in the same way for a payment, a refund, a shift close, an end of day and a check of the receipt-signing device. **Install now** says so and does nothing while one of them is open. If that doesn't happen within half an hour, or the till was switched off at the time, it tries again the next night. A till that is switched off every evening is updated when it is closed instead: with a downloaded update waiting, **Close app** and **Turn off the device** in the [Power panel](/help/power) install it first, and **Update and close** is there too.
3. To stop automatic updates, untick Update automatically and click Save. The till keeps that choice. On the main till, this also stops its additional tills from following it; an additional till always takes this choice from its main till, so its Settings → Software update shows the main till's version it follows instead of the box — change automatic updates on the main till. If automatic updates are off on the main till, the additional till says so and doesn't update by itself.
4. An additional till follows the main till: when the main till runs a newer version, the additional till downloads and checks exactly that version at once, even while you are selling (on a Raspberry Pi, Linux or a portable Mac install), and installs that copy at the next moment with no open sale, with no second download. Its restart still waits for the sale to end. Android additional tills, and Windows ones installed from the portable zip, show a 'needed' note instead, until they can install by themselves. The additional till also says when it won't follow by itself: update checks are switched off on that till, it can't install updates by itself, or its last try at the main till's version didn't work. Then install the main till's version on that till by hand, or press Update now for it in the main till's Settings → Tills & devices → Other tills while the two are connected. (With “Only at the nightly update time” (step 5), a failed try is also repeated by itself the next night.)
5. On the main till, Settings → Software update → When additional tills update chooses when an additional till installs the main till's version. “As soon as no sale is open (recommended)” is the default: the additional till waits a random moment of up to two minutes, so several tills don't download at once, and then installs at the first moment with no open sale. “Only at the nightly update time” holds it until the main till's update time (03:00 unless you changed it) plus the additional till's own offset of up to half an hour, and still never during a sale. The additional till's Settings → Software update shows the exact times. An additional till shows this choice but can't change it; pressing Update now for it in the main till's Settings → Tills & devices → Other tills skips the wait. An additional till always installs the main till's version and never runs ahead of it. If it already has that version, the update window says to update the main till first. With “Only at the nightly update time”, if an install fails the additional till tries again the next night, and Update now in Other tills tries at once; with the default it waits for you to install by hand or press Update now. The restart is also held while a shift is being closed.
6. On Windows the till downloads the signed installer and checks it. Then the till closes, installs the update and opens again by itself, which takes about a minute. If Windows kept the old program, the till reports that the update is still pending, and its update log says which version is on disk. An Android till downloads the update as soon as it knows about it, at any time of day and also during a sale, while the app is open, and checks it. It installs it by itself only at night, and only when you allowed that; otherwise the status bar says “Update v… ready — tap to install”, and a manager taps it once to open Android’s installer (see [On an Android till](#on-an-android-till)). A cashier sees that an update is waiting and asks a manager. If you run the Windows installer yourself, it closes Universal Till first if it is still open, so finish any sale in progress before you start it.

<!-- /plan-purchase -->

In a shop with several tills, each till updates on its own and a till can be updated from the main till; see [Multiple tills](/help/multitill).

## What's new in each version

After an update, the till tells you what changed — in plain words, in the till's language.

1. Settings → About shows the version this till runs, when it first started on this till, and "What's new": the notes for this version and the few before it, newest first, grouped into New, Improved and Fixed.
2. The first time a manager or admin opens the till after an update, a small "Updated to … — see what's new" note appears in the status bar. Tap it to read the notes, or tap × to hide it. It never gets in the way of selling and it shows only once.
3. Cashiers never see this note, and neither do customers at a self-order kiosk. A newly installed till doesn't show it either.
4. The notes are built into the till, so they work without an internet connection. If a note isn't translated into your language yet, it's shown in English.
5. Before you install an update, Settings → Software update shows a manager or admin what the new version brings: the notes for every version the update includes, newest first, in the till's language where translated and in English otherwise. These notes are downloaded only when you open that page. If they can't be loaded, the till says "Release notes unavailable" — on Windows and Mac with a link to the release page — and you can still install the update as usual.

<!-- plan-purchase -->

## On an Android till

The Android app can install updates by itself overnight on Android 12 or newer when both Android permissions are allowed, automatic updates are on, the app is running, and nothing is open. The screen may be off. It tries once each night. Additional tills follow the main till and are not installed by themselves on Android. Otherwise, a manager installs an update with one tap.

1. Tap the green update button at the bottom of the screen, the one at the top of Settings, or the one in Settings → Software update. The same small window opens. Tap **Update now**. Signed in as a manager you are not asked for a PIN.
2. On a main or single till with Android 12 or newer, the till can install the update by itself overnight when both permissions are allowed, automatic updates are on, the app is running, and no sale or order is open. The screen may be off. It makes one try each night. The first setup asks for both permissions, see [Let this till update itself at night](#let-this-till-update-itself-at-night). Additional tills follow the main till and are not installed by themselves on Android.
3. The window shows how much is downloaded (around 40 MB on most tablets). Then Android shows its own question: tap **Update** there. Google may first offer **Scan app** (Play Protect): that is usual for an app from outside the Play Store. Let it scan, then install. If you allowed [updates at night](#let-this-till-update-itself-at-night), Android usually asks nothing and the app installs the update at once.
4. The app closes and opens again on the new version. If it does not open by itself, open it. It then says "Updated to version …".
5. If you come back without installing, the window says that nothing was changed. Tap **Try again**: what is already downloaded is not downloaded again. If the window only asks whether Android still asks, look for Android's own window first.
   **Stop, update later** is there while the app downloads. The till can sell at once and nothing is installed until you tap **Update now** again, or the night update runs.
6. If Android has not yet allowed Universal Till to install apps, the window explains it. Tap **Open Android settings**, switch on "Allow from this source" (Android may call it "Install unknown apps"), then press Back. The update goes on by itself.
7. A cashier, who can't open Settings, sees "Update available … — ask a manager" in the status bar: it is only a note, with nothing to tap, so tell your manager.

### Let this till update itself at night

On Android 12 or newer, the first setup asks for this right after the language. A till that was set up before asks a manager once, away from the sale screen. **Later** always works; you find the same steps in Settings → Software update.

1. Tap **Open Android settings**.
2. Choose Universal Till and switch on "Display over other apps" (on some tablets "Appear on top").
3. Go back to the till. If it also asks for "Allow from this source", tap **Open Android settings** again and switch that on.
4. The till says "Night updates are on".

**The switch is grey?** Android does this for apps that don't come from a store.

1. Tap the grey switch once. Android says "App was denied access". Close that message.
2. Go back to the till. The steps for a grey switch are open now; if not, tap **The switch is grey?**. Tap **Open App info**.
3. Tap the three dots at the top, then "Allow restricted settings".
4. Go back to the till, tap **Open Android settings** and switch it on.

The three dots only show "Allow restricted settings" after you tapped the grey switch once.

You are asked for a manager PIN in two cases: you are signed in as a cashier and the shop asks for a PIN in the [Power panel](/help/power), or the till is in self-order mode. In self-order mode installing would also unlock the kiosk, so the PIN is required there even for a manager.

During first-time setup, the first page offers the update too: tap **Update now**, and confirm when Android asks. No PIN is needed, because there is no manager yet. If you'd rather go on, continue setup and update later from Settings.

<!-- /plan-purchase -->
