# The till's way to account deletion (ut-docs#6399)

**Date:** 2026-12-31. **Release it after the function is on in my.**: until then the link opens a page without it.

- About: "Delete your account" opens `https://my.universaltill.com/en-gb/account/delete` instead of the page that asks for an email.
- Settings, About card: "Delete account" on iPhone, iPad and Android. Not on the card reader (no browser) and not on a computer; About has it there.
- The link opens in the system browser, as before.
- It is not behind `accountLinkOutAllowed` (ADR-0194 §2.3). That rule keeps links that lead to checkout off the store apps; this one leads to the deletion page, which Apple 5.1.1(v) wants. **For the reviewer:** my.'s menu, with billing in it, is one tap away from that page in the browser.
- Help topic `about` says the same. English only; Weblate brings the rest.

Tests first: `TestAboutDeleteAccountURL_RealPageNoPurchasePath`, `TestSettingsPage_DeleteAccountRowInTheStoreApps`. The check that forbade `/account/delete` on About is gone: it was for a placeholder. Not tried on a device.

Legal read 10: hint and button approved; the manual has its words for the copy, the plans and a person who cannot sign in.

1 January 2027: the manual says 25 days (owner's decision, legal read 14); also the Arabic topic, which had the old words with 30. Release after ut-cloud with 25 days is live.
