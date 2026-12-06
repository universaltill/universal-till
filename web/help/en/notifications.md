---
id: notifications
title: Notifications
section: Connecting & extending
order: 366
public: true
summary: "One place on the till for updates and messages. A bell in the left-hand menu shows what is unread. Nothing here ever gets in the way of a sale."
routes: [/notifications, /notifications/bell, /notifications/strip, /notifications/toast, "/notifications/{id}/row", "/notifications/{id}/detail"]
keywords: [notifications, bell, inbox, archive, update available, release notes, plugin updates, dismiss, undo, critical, acknowledge]
---

# Notifications

One place on the till for updates and messages. A bell in the left-hand menu shows what is unread. Nothing here ever gets in the way of a sale.

The notification centre is being introduced step by step. Until it is switched on for your till, the Notices page described in the Notices topic stays as it is.

## Reading notifications

1. The bell shows how many notifications are unread; "9+" means nine or more. A square red badge with a triangle means one of them is critical. With nothing unread the bell stays, in a quieter colour. A small grey dot, with no number, means there is a suggestion but nothing unread.
2. Tap the bell, or Notifications in the Menu, to open the page. Inbox holds everything you have not dismissed. Archive holds what you dismissed.
3. Each notification says what it is, who it is from (this till, Universal Till updates or Universal Till), when it arrived, and whether it is Unread.
4. The button on a notification names where it takes you, for example Open Settings. Opening it marks the notification read. If a place is not available on this till, the notification says so instead of showing a button.
5. A long message shows three lines. Show more opens the rest and marks it read.

## Tidying up

- Mark all read clears the unread count without dismissing anything. Pinned notifications keep their unread state.
- Mark read on a notification with no button clears just that one.
- Dismiss moves a notification to the Archive. For a few seconds an Undo button brings it back. Critical and pinned notifications cannot be dismissed; a manager or admin presses Acknowledge on a critical one.

## Updates

When a newer version of Universal Till is available, the Inbox shows "Update available" with the version. Its button opens the Update card in Settings; nothing is installed until you choose to. After the till has been updated, a second notification, "Updated to", points to Settings, About for what is new.

When installed plugins have updates waiting, the Inbox shows "Plugin updates available" with how many. On a till that installs plugins itself, its button opens the Plugins page, where you choose what to install. On a till that follows a main till, plugins are installed from the main till; the button opens Settings, which shows which till that is. The notification disappears once nothing is waiting. While the notification centre is on, it replaces the plugin-updates item in the status bar.

## Who can see them

Managers and admins see the bell and the page. A role sees a notification only if it also holds the permission that notification needs: update notifications need Settings, and plugin update notifications need Plugin management. A cashier does not see the bell or the page unless an admin gives the role the Notifications permission under Users, Permissions. A critical notice from Universal Till still shows a read-only strip that says a manager has been told and selling continues.

None of this ever blocks, covers or delays a sale, a payment or a refund. The till keeps working offline.
