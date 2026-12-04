---
id: cloud-signing-connect
title: Connect a cloud signing service
section: Setting up your shop
order: 115
public: false
summary: "Enter the account id and access token of your cloud signing service on the main till, test the connection, and send a recovery receipt if the service reports a failure. Test mode only for now."
routes: [/ui/settings/fiscal-provider/connect]
keywords: [signing, cloud, account id, access token, test connection, recovery receipt, germany, fiscal, provider]
---
# Connect a cloud signing service

This feature is **off by default** and ships for **testing only**. Germany is not live yet, so signatures made with this set-up are for testing. The page exists only on the **main till**, in a German shop, with the feature switch on, and only when a signing add-on that supports it is installed. This page describes what the till does. It does not say that your shop meets its legal duties.

## Before you start

The signing service is your shop's own account with its own contract and support. You need its **account id** (36 characters) and an **access token** from that account. Install or update the signing add-on first, then choose the service under **Settings > Fiscal / TSE provider**. Choosing a provider needs the owner's PIN and only works when nothing is open: no open shift and no sale on hold.

## Connect

1. Open **Settings > Fiscal / TSE provider** and choose **Connect the signing service** on the service's card.
2. Read what the till keeps: **only the access token, on this till only.** It is not sent to Universal Till and not kept anywhere else. If you replace the main till, enter the token again on the new one.
3. Type the account id and the access token, pick the environment (the test environment is the only one offered until the add-on reports a live one), type the **owner PIN** and press **Save**.

The token is never shown again. After saving you see "Token stored". To change only the account id, leave the token field empty: the stored token is kept. **Remove token** (owner PIN, then a question) makes this till forget it; signing then stops until you enter a token again, and sales are still finished.

A satellite till holds no token and shows no account details: it shows only a note that the signing service is set up at the main till. Only the owner can change or test the connection, and only on the main till.

## Test the connection

**Test connection** asks the add-on to reach the service with your token. The result shows one line, and for a network problem the step that failed:

- **Address could not be looked up**: check the internet connection and DNS.
- **Could not reach the service**: check the internet connection and any firewall.
- **Secure connection could not be made**: check the date and time on the till and any filter in the network.
- **No answer in time**: try again in a moment.
- **Service refused the token**: check the account id and enter the token again.
- **Answer not as expected**: check the account id and the environment.
- **Add-on not allowed to use the token**: update the add-on.

The add-on may reach the service's test address only while this service is the signing provider selected for your shop and the environment is set to the test environment. With another provider, with no provider, or with a live environment it has no permission to reach it, and the button is not shown. The add-on settings page lists this permission with a note saying it counts only while that provider is the selected one and its connection is set to sandbox (test).

The button is only there when the add-on can be tested. A test never blocks a sale and never changes anything at the service.

## Recovery receipt

If the service reports a failure state, a **Recovery** card appears. **Send recovery receipt** (owner PIN, then a question) asks the service to record one recovery receipt. It is a new record made at that moment. Sales made while the service was failing stay marked as not signed; nothing is signed afterwards. The till never sends it by itself.

## Good to know

- Nothing here sets the shop up as live. Saving a token does not switch the till to the signing service for sales; the provider choice does that.
- The till records who saved or removed the token and who asked for a recovery receipt. The token, the PIN and the service's answers are never written to the log or the audit trail.
