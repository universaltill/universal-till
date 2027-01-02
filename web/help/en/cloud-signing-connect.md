---
id: cloud-signing-connect
title: Connect a cloud signing service
section: Setting up your shop
order: 115
public: false
summary: "Enter the CashBox id and access token of your cloud signing service on the main till, test the connection, and send a recovery receipt if the service reports a failure. Test mode only for now."
routes: [/ui/settings/fiscal-provider/connect, /ui/settings/fiscal-provider/cashboxes]
keywords: [signing, cloud, cashbox id, account id, access token, test connection, recovery receipt, germany, fiscal, provider]
---
# Connect a cloud signing service

This feature is **off by default** and ships for **testing only**. Germany is not live yet, so signatures made with this set-up are for testing. The page exists only on the **main till**, in a German shop, with the feature switch on, and only when a signing add-on that supports it is installed. This page describes what the till does. It does not say that your shop meets its legal duties.

## The easy way: tap your CashBox

If Universal Till has linked your fiskaltrust account to your shop, you type nothing. An admin signs in on the **main till**. No shift or sale may be open.

1. Open **Menu > Administration > Fiscal / TSE provider** and tap **fiskaltrust**.
2. Tap the **CashBox** of this till. Its name and outlet are the ones in your fiskaltrust account.
3. Wait for the tick and **Connected**. The till fetched the key itself, tested the connection and keeps the key on this till only. No screen shows it.

If it says **Not connected yet**, read the line below it and press **Try again**. To use another CashBox, tap **fiskaltrust** again and tap the other one. To fetch a new key for the same CashBox, tap the same one again.

You can also choose the CashBox in Manage shop (my.). The main till then connects by itself and shows "fiskaltrust was connected from Manage shop." once. If a shift or a sale is open, the till refuses and Manage shop says why: close it, then tap again there. A change that you make at the till counts more than a choice that was still waiting in Manage shop.

This way is for the test environment only, and it is off until we switch it on for your shop. If **fiskaltrust** does not open a list, use the steps below. They are also behind the link **Enter by hand**.

## What you need

You need your shop's own account with the signing service (its own contract and support), the **CashBox id** and an **access token** from that account. An **admin must be signed in** on the till: for anybody else these pages do not open, and the till says so. The till keeps only the token, on this till only.

## Connect step by step

### Step 1 – Know what is kept and where

The till keeps **only the access token, on this till only.** The till is built not to send it to Universal Till, not to write it to logs or support bundles, and not to copy it to other tills. If you replace the main till, enter the token again on the new one.

### Step 2 – Copy the CashBox id

Sign in to the signing service portal and open your CashBox (under Configuration > CashBoxes). Copy the **CashBox id**: it is 36 characters long.

### Step 3 – Copy the access token

The **access token** belongs to the same CashBox in the portal. Copy it and treat it like a password: do not share it. If you cannot find it, ask the signing service's support where their portal shows it.

### Step 4 – Install the signing add-on

Install or update the signing add-on for your service.

### Step 5 – Close everything that is open

Close the shift and finish or void any sale on hold. Choosing a provider only works when nothing is open.

### Step 6 – Open the provider page

Open **Menu > Administration > Fiscal / TSE provider**.

### Step 7 – Choose the service

On the **fiskaltrust** card, press **Choose**. If the card already says it is the current provider, skip this step.

### Step 8 – Open the connect page

On the same card, press **Connect the signing service**.

### Step 9 – Paste the CashBox id

Paste the id into **CashBox id**.

### Step 10 – Paste the access token

Paste the token into **Access token**.

### Step 11 – Keep the test environment

Leave **Environment** on **Test environment**. It is the only one offered until the add-on reports a live one.

### Step 12 – Save

Press **Save**. The till asks for the **Owner PIN** only for a live environment: when you choose it, and when you change an account that is already live. You see "Token stored" next to **Access token**.

### Step 13 – Test the connection

Press **Test connection**. The result shows under **Result**; see the list further down if it did not pass. If there is no **Test connection** button, the add-on cannot be tested yet.

## After connecting

The token is never shown again. To change only the CashBox id, leave the token field empty: the stored token is kept. **Remove token** (owner PIN, then a question) makes this till forget it; signing then stops until you enter a token again, and sales are still finished. In a shop that already takes real sales with the live account, removing the token, or saving another CashBox id or environment, also stops real sales until both steps below are done again.

A satellite till holds no token and shows no account details: it shows only a note that the signing service is set up at the main till. Only a signed-in admin can change or test the connection, and only on the main till.

## Two steps before real sales

The till takes real sales with a live account only after two steps, both made with the live account that is stored on this till. The **Result** card shows them.

1. **Start receipt accepted.** With a live account, the card **Send the start receipt** appears after a passed test. First compare the shop's name, address, tax number and, if it has one, VAT number in the signing service's portal: exports take them from there, not from the till. Tick the box, type the owner PIN, press **Send the start receipt** and confirm. It is sent once and starts the live service. A test or a sale never sends it. If no answer arrives, press again: the till first asks whether the service has already started, and does not start it twice. In the test environment the add-on starts the queue by itself.
2. **A sale came back signed.** Ring up one ordinary sale paid in cash, without a tip and without a gift voucher. A shop that already records real sales can make no other sale before this one. The step is done when the service returns a complete signature for it.

A passed connection test alone is not enough. Steps done in the test environment are shown, but they do not count for real sales. A new token for the same CashBox keeps both steps. Another CashBox, another environment, another provider, another country or a new main till starts them again.

**When the internet or the service fails later**, the till goes on selling. Each such receipt says that it was not signed, and the till records the sale as not signed. Fix the cause without delay.

Only a clear answer from the service stops real sales: it refuses the token when you press **Test connection**, or it answers a recovery receipt with "the queue is out of service". Real sales then stop until a test passes again. An owner can allow unsigned sales for a limited time.

## If the test does not pass

Pressing **Test connection** asks the add-on to reach the service with your token. The result shows one line, and for a network problem the step that failed:

- **Address could not be looked up**: check the internet connection and DNS.
- **Could not reach the service**: check the internet connection and any firewall.
- **Secure connection could not be made**: check the date and time on the till and any filter in the network.
- **No answer in time**: try again in a moment.
- **Service refused the token**: check the CashBox id and enter the token again.
- **Answer not as expected**: check the CashBox id and the environment.
- **Signing service reachable, but the queue is not started**: the token was accepted, but the add-on reports that the signing queue is out of service (not started). If the add-on gives a reason, its code is shown in small text. Sales stay unsigned until the queue is started; check the CashBox in the signing service portal, then test again. The Result card also shows the queue state. "Started. No sale signed yet." is not an error: the start receipt was sent and the first signed sale confirms it. "Ready" means the queue is started.
- **Add-on not allowed to use the token**: update the add-on.
- **Not the provider chosen for this shop**: choose the service (Step 7), then test again.
- **Service answered with an error**: try again later.

The add-on may reach the service's test address only while this service is the signing provider selected for your shop and the environment is set to the test environment. With another provider, with no provider, or with a live environment it has no permission to reach it, and the button is not shown. The add-on settings page lists this permission with a note saying it counts only while that provider is the selected one and its connection is set to sandbox (test).

The button is only there when the add-on can be tested. In a shop that does not take real sales yet, a test never blocks a sale. You can repeat it as often as you like; each test and its result (passed or the failed step) is recorded in the audit trail.

## Recovery receipt

A **Recovery** card appears once a sale could not be signed or the service reported a failure state, and stays until a recovery receipt was accepted. **Send recovery receipt** (owner PIN, then a question) asks the service to record one recovery receipt. It is a new record made at that moment; it ends failed mode at the service and reports nothing to any tax office. Sales made while the service was failing stay marked as not signed; the till never asks again for a signature for them. The till never sends it by itself and never retries signing in the background; you can repeat the recovery by hand.

## When a sale could not be signed

If the service answers that it cannot sign the sale at all, the till refuses the payment and no sale is made (the one exception is a refund that a payment provider has already sent back: it goes through and is marked as not signed). Otherwise (the service cannot be reached, answers too slowly, is in a failed state, or you switched signing off) the sale still finishes. Its receipt carries the line "TSE not accessible. This receipt was not signed.", the sale is marked as not signed in the audit trail and in the data handed to export add-ons, and the till never asks again for a signature for that sale. While signing has failed, the main till's sell screen shows a banner (only while this signing service is the chosen provider) that stays until a recovery receipt was accepted: it asks you to fix the connection without delay, and once the service works again an owner (owner PIN) sends the recovery receipt here. A sale made while this till is offline is not queued for later signing either; the cloud service needs a working internet connection at the till.

## When a tax file is missing

With an add-on that can fetch the signing service's own files, the main till fetches them by itself: the file of each day closing and the log of the signing device. If a file cannot be fetched or stored, managers and admins see **Tax file missing** in the status bar with what to do. Selling goes on, and the till keeps trying by itself. At its next contact with the cloud it also reports the reason to Universal Till. The message goes away when the file is stored.

A refusal is shown at once. A connection problem is shown only when it lasts about an hour, and a file the service has not made yet only after about 6 hours.

## Pausing and resuming signing

On **Menu > Administration > Fiscal / TSE provider** the **Signing** card shows whether signing is on. If the service fails three times in a row, the till pauses signing by itself so every sale does not wait for the service: sales finish without a signature, exactly as in the section above, and the card says "Paused automatically". The till then checks the service every 30 seconds and resumes by itself when it answers. An owner can also switch signing off and back on by hand with the owner PIN; switching it on also ends an automatic pause at once. While signing is off or paused, nothing is signed later.

## Good to know

- Nothing here switches the shop to real sales. The two steps above are needed for it, but do not switch it on. Saving a token does not switch the till to the signing service for sales; the provider choice does that.
- The till records who saved or removed the token and who asked for a recovery receipt. The token and the PIN are never written to the log or the audit trail; a test or recovery records only whether it passed and, if not, the failed step.
- After a successful test, the page may list tills that have no entry in the fiscal register yet. Registering each till and its TSE with your tax office is your own duty and the till does not do it; see the "Reminder for tills without an entry" section in the Fiscal register help topic.
