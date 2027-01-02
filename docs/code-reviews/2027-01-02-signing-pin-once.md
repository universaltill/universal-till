# Signing setup: admin only, no PIN again

**Independent review: done, 2027-01-02. Result: ship.** The reviewer did not write the code. It was reviewed together with the easy connection, on `6e3182c93` and again on `2878e107b`.

Confirmed: the pages open for a signed-in admin only. That admin types no PIN to choose fiskaltrust, save a test connection or test it. The owner PIN is still asked for None, signing on or off, remove token, recovery, start receipt, and saving or replacing a stored live connection.

Changed after the first round: leaving a signing card that was set up, or a live or proven account, for another provider also asks for the PIN. All POST routes accept forms from the till's own pages only.

Ran: the Go tests of the signing setup with real sessions, the race detector and the repository guards. Not run: the full Go suite, a real device, and a build with a signing card driver.

Owner: "on that page, you ask for owner pin, in the next page, again owner pin, why
you get this owner pin a lot", then: "this page is accessible by admin only so no pin
again". A first idea, one PIN for ten minutes, was dropped; none of it is in the code.

## Card wording

The Fiscal / TSE provider page and its Connect page open only for a signed-in admin
(or super admin). That admin types no PIN to choose the provider, save a test
connection or test it. The owner PIN is still asked each time for what stops signing
or touches a live connection.

## Rules

| Action | Signed-in admin | Other signed-in person | Sign-in switched off |
|---|---|---|---|
| Open the two pages | yes | refused | as before |
| Choose fiskaltrust, save a test connection | no PIN; PIN when a set-up card or a live account is left | refused | PIN |
| Test | no PIN | refused | no PIN, as before |
| Save a live connection, or replace a live one | PIN | refused | PIN |
| Change to None, signing on or off, remove token, recovery, start receipt | PIN | refused | PIN |
| Real sales off (settings page) | PIN, not changed | not changed | not changed |

- `requireSetupAdmin` (`internal/pages/signing_setup_admin.go`) guards both pages and
  all seven POST routes. It looks at the role, so a custom permission is not enough.
  The old permission check stays behind it. The own-page check covers all nine POST
  routes.
- The refusal says: "Only an admin can use this page. An admin must sign in on this
  till first." A manager could read the page before and an owner could not use it there
  by typing a PIN (the permission was already admin only), so nobody loses a way to
  change something; a manager loses the read-only view.
- The row in the Administration tree loads with htmx, which drops a 403 body. It is
  sent to the full page instead, so the message is seen.
- The audit names the signed-in admin; where a PIN is typed, the owner of that PIN.

## Two choices to confirm

1. **None asks for the PIN.** It stops signing, like the signing switch, which asks.
2. **Replacing a live connection with a test one asks.** It ends the live connection,
   like Remove token, which asks.

## Tests

`internal/pages/signing_setup_admin_test.go`, through the real session middleware.
Before the code seven of ten failed; the other three hold what must not change.
The manual's pictures show these pages as "not available on this till", so no pixel
changed; the surface record was refreshed.

Open: the picture record of two manual topics (`cloud-signing-connect`, `hardware-tse`)
must be made again in the Linux container, because their text changed.
