---
id: german-fiscal-setup
title: Germany - your own fiskaltrust account
section: Setting up your shop
order: 116
public: false
summary: "What a German shop sets up itself to use the cloud signing route: its own fiskaltrust account and CashBox, the CashBox id and access token entered at the main till only, what happens when signing fails, and the shop's own duties. Test mode until production mode is switched on for your shop."
keywords: [germany, fiskaltrust, cashbox, access token, signing, fiscal, tse, kassensichv, verfahrensdokumentation, recovery, not signed, shadow, test]
---
# Germany: your own fiskaltrust account

This page explains the German route that signs sales through a **fiskaltrust cloud CashBox**. It describes what the till does and what your shop does. It does not say that your shop meets its legal duties, and nothing in the till replaces your tax adviser.

## Test mode until production mode is on

Germany is in **shadow / test** mode. Signatures made now are for testing and are not relied on as your real signing. A shop moves to **production mode** only when it is switched on for that shop (it is off by default, set by Universal Till staff, and recorded), after your own provider set-up has been tested against the production environment. Until then, German fiscal screens show a test label. Do not take real sales in Germany on this till while it is in test mode. Only Universal Till staff can switch production on or off. The till must have been online once after that. Without it, real sales cannot be turned on, and a till that has them on refuses sales and says why. A restored till also needs to be online once.

Real sales also need the full business name and address (**Settings**, **Invoices**): the till prints both on every receipt.

While real sales are off, every page of the till shows **Not ready for real sales - practice only**. Turning real sales off again needs the owner's PIN, and the till records who did it.

The first real sale with a new CashBox must be one real purchase, paid in **cash**, at the main till. The till records it only when it comes back signed. If it does not, give the cash back, check the connection and take the sale again. After that all payment types are open. The same happens again after you connect another CashBox or replace the main till.

## What you bring

- **Your own fiskaltrust operator account.** The account, its contract and its support are yours. Universal Till is not the operator and does not set up or hold your TSE.
- An **outlet, a CashBox and a TSE** in that account (or set up for you by a dealer of your choice).
- The **CashBox id** and an **access token** from that account.

Universal Till does not charge for the connection. Any fiskaltrust fees are between you and fiskaltrust.

## Where the token goes

Enter the CashBox id and the access token **at the main till only**, on the connect screen (see [Connect a cloud signing service](/help/cloud-signing-connect)). The token is kept on that till only. The till is built not to send it to Universal Till, not to write it to logs or support bundles, and not to copy it to other tills. We do not ask for it. Do not put it in an email, a screenshot or a bug report. It is not kept in our cloud and not shown on a satellite till.

## What Test connection does

**Test connection** asks the signing add-on to reach your CashBox with your token and shows one line with the result. It never blocks a sale and never changes anything at fiskaltrust. A pass in the test environment says nothing about production: run it again against production before your shop is switched on.

## When signing fails

- If fiskaltrust answers that it cannot sign the sale at all, the till refuses the payment and no sale is made. The one exception is a refund that a payment provider has already sent back: it goes through and is marked as not signed.
- If fiskaltrust cannot be reached, answers too slowly or is in a failed state, the sale is **still completed**, and its receipt carries a notice that it was not signed.
- That sale is marked **not signed** in the till's journal and in the data the till hands to export add-ons. It is never shown as signed on the receipt.
- The till never asks again for a signature for that sale, and does not retry in the background.
- Sales made while the till has no internet are kept in the till only. They are not in your fiskaltrust records or in an export you get from fiskaltrust. **Menu > Administration > Unsigned sales** lists them, and lists the times when fiskaltrust could not be used; you can download both. Ask your tax adviser how you must keep that record. The cloud route needs a working internet connection at the till.
- From the first sale that could not be signed, a banner on the sell screen of the main till tells staff to fix the connection; once fiskaltrust works again an owner uses **Send recovery receipt** (the Recover action) (see [Connect a cloud signing service](/help/cloud-signing-connect)). That sends fiskaltrust's zero receipt, which ends failed mode at fiskaltrust. It does not sign, change or re-date any earlier sale, and it reports nothing to the tax office. The till never sends it by itself. Who pressed it and the answer are recorded.

Keep your own record: when each outage began and ended and its cause, and any outage record fiskaltrust gives you.

## Your own duties

These are the **shop's** duties, not ours. Confirm each with your **tax adviser (Steuerberater)**:

- **Notify the tax office** of your till and your TSE **electronically, within one month after you acquire it and again within one month after you decommission it, one report per business location** (see Mein ELSTER). The till files nothing.
- Write and keep your **Verfahrensdokumentation** (procedure documentation) describing how you use the till.
- **Keep records and exports** for the statutory period: under AO section 147 up to ten years (eight for accounting vouchers, six for the rest), counted from the end of the calendar year, and longer while a tax assessment is still open. Ask your tax adviser which period applies to which file. Hand receipts to customers as required.

Some questions are still open and need your adviser: what your outage record must contain, whether you may keep selling while signing is down, the exact wording of the unsigned-sale notice, and the completeness of the export for unsigned sales. Universal Till does not answer them for you.

## Where to get the account

Create your account, CashBox and TSE in the [fiskaltrust portal](https://portal.fiskaltrust.de/). The matching help page in Manage shop at my.universaltill.com explains the steps. The token is never entered there.
