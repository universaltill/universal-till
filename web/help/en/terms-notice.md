---
id: terms-notice
title: A change to our terms
section: Setting up your shop
order: 147
public: true
routes: [/terms-notice, /terms-sign]
summary: How the till tells you about a new version of the Merchant Terms or the Data Processing Agreement, what the dates mean, and what "I have read this" records.
keywords: [terms, merchant terms, data processing agreement, dpa, notice, new version, change, i have read this, later, 30 days, end the terms, cancel, qr code, manager, cashier]
---

# A change to our terms

When Universal Till publishes a new version of the Merchant Terms or of the Data Processing Agreement, the till tells you. The terms name the till as the place where a shop is told if it has no email address on its account.

## Who sees it, and when

- **A manager or the owner.** The till opens the notice right after you sign in, before the sale screen, if nothing is being sold. If it could not open then, it opens the first time you go to an admin page (Settings, Reports and so on). It does this at most once a day.
- **A cashier** is not shown the notice and cannot open it.
- **Never during a sale.** The notice never opens on the sale screen, on tables, orders, online orders, the journal, refunds or cash-up, and not while a basket or a payment is open. It never opens on a self-order kiosk. Selling is never stopped by a notice.

A manager can also open the notice at any time: while it has not been read, a row at the top of **Settings** links to it. It is also listed in **Notifications** (the bell) while the notification centre is switched on, and it is always at the address `/terms-notice` on the till.

## What the notice shows

1. **What changed**, in a few lines written by us for that version. If there is no text in your language, the English text is shown.
2. **Published on**: the date printed on the published document.
3. **You were first shown this notice on**: the day a manager of your shop first saw it, on any till of the shop or on my.universaltill.com. Our cloud sets this day when it hears from the till. Until then the page says that the dates are counted on this till and are not final. If your shop was shown the notice earlier on another till or on my.universaltill.com, the dates count from that earlier day. If your tills ever printed two different last days, we honour a request to end that reaches us by the later of them.
4. **Applies in full to your shop after**: 30 days after that day. A new version applies from the day it is published, but we do not rely on a change that is not in your favour before this day is over. Until the end of that day the version you accepted earlier continues for your shop in those points, and you may end the Merchant Terms, and cancel any paid plan, without charge if you do not accept the change. Write to support@universaltill.com and name your shop. If your shop has an account, you can instead cancel any paid plan and remove your tills on my.universaltill.com.
5. **The full text**: the web address, and a QR code of it. Scan the code with a phone; the till does not need to be online.

## The two buttons

- **I have read this** records that a manager of your shop read the notice, and when. It is a statement of fact, not an agreement to the change. A cashier who presses it is asked for a manager PIN.
- **Later** closes the notice. It comes back on another day. After three times the till no longer opens it by itself, with two exceptions: once in the last seven days before the version applies to your shop, and once on the first day it applies. The row at the top of Settings stays until someone has read the notice.

The dates do not depend on which button you press. The version applies, and the dates run, whether or not **I have read this** is pressed.

Once one manager has pressed **I have read this**, the other tills of the shop stop showing the notice when they next reach the cloud. The same is true if the owner reads it on my.universaltill.com.

## What is recorded

On this till: which notice and version, when it was first shown and to which user, in which language and on which till release, a fingerprint (SHA-256) of the text that was shown, when the button was pressed and by which user. The first showing and the press are each written to the till's audit log. The till sends the cloud the notice, the times, the role (always "manager": the till has no separate role for the owner), the language, the release and the fingerprint, never the person's name.

## A new version of the Merchant Terms

A new version of the Merchant Terms is shown in the same way. Accepting it is a separate step: the till asks in Settings when it next connects your shop to the cloud, and you can also accept on my.universaltill.com. You can keep selling in the meantime.

## If your shop has not accepted the terms yet

If your shop uses our cloud service (sync, my.universaltill.com, a paid plan) and our cloud has no acceptance on record for it, the till asks a manager or the owner to choose. The small window **Accept our terms, or use the till without the cloud** opens every time the till starts or a manager signs in, until a manager has answered. It lies over the whole till: a manager cannot go on, also not to Settings or Reports, before one of its three buttons is pressed. It has no cross to close it. Lock, Power, the status bar and this manual stay reachable. The long texts stand behind **What happens if I use the till without the cloud?**, **What happens if nobody chooses?** and **Why do we ask?**: tap one to read it. The buttons stay in sight while you scroll.

- **Accept.** Read the **Merchant Terms** and the **Data Processing Agreement** first; each name is a link, and **QR code** beside it shows a code for your phone. Tick the box, enter the name of the person who accepts, and press **Accept**. The window then says **Accepted, thank you** with the names and versions of both documents and closes by itself to the page you wanted. Only the owner, or a person who may accept for the business, should do this.
- **Use the till without the cloud.** We end the cloud service for your shop, at once or within 14 days at the latest: sync, my.universaltill.com, your shop website and online booking page if you have them, and the cloud features of a paid plan. If the page says "at once", it stops when the till reaches our cloud. You can still download your data on my.universaltill.com. We cancel a paid plan, and refund the unused part if you ask us by email. The till keeps its data and every feature of its own. You can still accept later in **Settings**, under **Tills & devices**, **Shop and sync**; the cloud service then starts again. What we have deleted by then does not come back from us.
- **I may not decide this.** For a manager who may not decide for the business. The window closes and you go on selling; tell the owner. It comes back at the next start or sign-in, and the last day stays the same.

The page names a last day, 30 days after a manager of your shop first saw it. If nobody has chosen by then, we end the cloud service in the same way. The page and a row at the top of **Settings** then say **Cloud service locked: accept the terms to unlock**. Our cloud is locked, not the till. On my.universaltill.com the owner can still see the plan and invoices, download data, remove tills, delete the shop and write to support. When somebody accepts, the cloud service starts again by itself. A paid plan that we cancelled does not: the owner starts it again on my.universaltill.com.

**Selling never stops,** before or after that day and whatever you choose. The window never lies over an open sale: finish the sale or park it, then it comes. While a sale is open, only the pages that belong to it open for a manager: the sale screen, open orders, tables, the shift page and the pages of plugins. On every other page the window shows, with **Back to the open sale**. It never opens on a self-order kiosk. After any of the three answers every page is open again, also the export of your records. A cashier is not asked: one line on the sale screen says that a manager needs to answer.

To take your records with you: **Settings**, **Data management**, **Export / report**. This needs an export plugin on the till; if you have none, write to support@universaltill.com. For a copy of what we hold in our cloud, write to the same address within 30 days after the service ends; after that we delete it, except records the law requires us to keep.

The till keeps who answered, when, in which language and which versions, and writes it to the audit log. It also keeps that a manager pressed "I may not decide this". It sends the cloud the answer or that press, the versions, the language, the role, the till release and a fingerprint of the words that were answered, never the person's name. If you answer while the till is offline, it sends the answer later. An acceptance after the service ended brings it back by itself at the next contact. If the till gives no answer to a press, the window says so and you press again. If the first press had arrived, the window then says what is recorded. If the till cannot store an answer, for example because its disk is full, it says that nothing was accepted or changed, opens, and asks again at the next start or sign-in. The owner can also accept on my.universaltill.com. "I have read this", pressed before an update of the till, does not count as an acceptance. If this till is moved to another shop or registered as a new one, that shop is asked itself.

When you set up a new till, the wizard asks the same question, and both answers finish the setup.

## A till that is offline

An offline till shows a notice it received earlier, or one that came with a till update. A notice that came with an update is shown only on a till whose shop accepted the Merchant Terms before that version was published, or on that day. Your press is kept on the till and sent when the till is next online. Until our cloud has heard from the till, your shop counts as not yet told, so the 30 days have not started to run against you.
