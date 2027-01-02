# Changelog

Release notes for the till. Versions come from the release tag
(`RELEASING.md`); entries under **Unreleased** ship in the next release.

## Unreleased

### Added

- **Take a photo of a variant (ut-docs#9078).** Each variant now has **Take a
  Photo** and **Choose File** beside its picture, as the item has. Before, the
  camera icon opened the gallery. A large photo is made smaller before it is
  sent, so a photo from a tablet's camera is no longer refused for its size.
  The same now holds for every file chosen for an item.

### Changed

- **The question about our terms is a small window now (ut-docs#9081).** It
  lies over the whole till for a manager or the owner until one of its three
  buttons is pressed: also over Settings, reports, orders and tables. It lists
  both documents with their versions; the long texts open inside it. After
  **Accept** it says "Accepted, thank you" and goes on to the page that was
  asked for, also to a list such as the card payments that need a look. An
  open sale is finished or parked first; until then the rest of the till is
  closed to a manager. A cashier sells on as before, and Lock and Power stay
  reachable. What the cloud is told names the words that were answered.

### Fixed

- **The item editor never shows another item's variants (ut-docs#9079).** After
  a save and a quick switch to another item, the first item's rows could stay
  under the second item's name. A change that fails after the switch is now
  reported with the item's name.
- **"Take a Photo" opens the camera on Android again.** For an item or a
  category it opened the gallery, on every Android till from 0.36.0 to 0.50.2.
  If a camera cannot open or is not allowed, the till now says so.
- **The app no longer asks for the microphone.** Voice notes in problem reports
  were removed earlier, but the Android and iPhone apps still named the
  microphone among their permissions. They do not any more.
- **No white strips around the till on iPhone and iPad.** Behind the clock and
  under the page the app showed the device's own background. The strips now
  have the colour of the page, in Light and in Dark Mode.
- **About opens its links on Android, iPhone and iPad.** Privacy, terms,
  licences and "Delete your account" were shown there without a link. On
  Android the addresses stay readable below, for a till without a browser.
- **Choosing a file on iPhone and iPad never opens the video camera.** Restoring
  a backup now goes straight to the files. Where a photo makes sense, the menu
  offers to take a photo. Any file can still be chosen.
- **An update is offered only when its file for this till is there (ut-docs#8981).**
  A new version comes out before its Mac file is ready. A Mac till offered it
  anyway, failed to install it and did not say why. Every till (Mac, Windows,
  Linux, Raspberry Pi, Android) now looks for its own file first. While it is
  missing, the till says that the version is not ready for this computer yet
  and looks again every hour. An additional till waits in the same way and no
  longer needs a restart to try again. On a kind of computer that no version is
  made for, such as an Intel Mac, the till says that instead.
- **A backup restored in the phone app keeps its own decimals (ut-docs#8878).**
  Older versions wrote some currencies with two decimals that now have none
  (such as the Rwandan franc) or three (such as the Kuwaiti dinar). The phone app
  restarts inside itself after a restore, and in versions 0.45.1 to 0.46.2 it
  could read the restored amounts the way the replaced data was read: a hundred
  times too large, or ten times too small. Every start now reads this from the
  restored data. A till that finds this has already happened reports it as a
  problem and changes no amount by itself: contact support.
- **The first card payment is no longer cut off (ut-docs#8546).** When a manager
  allowed a payment plugin's internet permission after the plugin had started,
  its first payment was stopped after 2 seconds and shown as "may have been
  charged". The longer time now applies as soon as the permission is given.
- **Two payment plugins on one till (ut-docs#8546).** The till refused to install
  a second payment plugin with its own setup card. It installs now, and **Find
  readers** asks which provider to search.
- **A refused card says that nothing was charged (ut-docs#8546).** The till says
  so only when the payment plugin reports that nothing was charged.
- **Plugins fit the till (ut-docs#8865).** The till now tells the marketplace its
  version, so the marketplace can offer an older till the newest plugin version
  it can run. The till never replaces an installed plugin with an older version
  on its own, unless the installed one was withdrawn.
- **A plugin version this till can't run is not installed (ut-docs#8952).** Before
  the till switches to another plugin version, it checks that it has every till
  function the version needs. If one is missing, the version you have keeps
  running and the till says that it needs an update. Before, the new version was
  installed and its card payments failed.
- **Close app closes the window (ut-docs#8871).** On the Mac app, the Windows
  app and the portable Linux version, **Close app** stopped the till but left its
  dead window open. The window now closes with the till. If the till program
  stops by itself, the window says so and tells you to open it again.

### Added

- **The floor plan in my. (ut-docs#3386).** The main till now reports its tables and
  where they stand, so Manage shop can show the plan. The code printed for a
  table and its open orders are not part of it.
- **Edit the floor plan from my. (ut-docs#3386).** The main till takes a table
  added, moved, changed, deactivated or activated in Manage shop. If the same
  table was changed on the till in the meantime, the till keeps its own version
  and says so in my. No edit changes a table's QR code.
- **End of day and updates on the Power panel (ut-docs#8701, ADR-0290).** The
  panel always shows **End of day** and one line about updates. **Update and
  close** / **Update and turn off** (manager PIN) downloads the new version
  while selling goes on, installs it only when the till is idle, starts it once
  and then closes. A new sale, **Close app** or a restart stops the download; a
  failed update leaves the till as it was. One idle rule now covers every
  update: it also waits for a refund, an end of day and a check of the signing
  device.
- **Paper for a refused card refund (ut-docs#8595).** When the card provider
  refuses a refund and sends its own slip, the till prints it once for the
  customer, headed "REFUND NOT MADE". Nothing prints when the result is not
  known, or when the plugin sends no slip.
- **The till says when a card payment needs a manager (ut-docs#8841).** While
  Payments needing attention has something to settle, a line at the top of every
  page says how many, with a button to the list. Only people who may open
  the list see it. It cannot be dismissed and goes when the list is empty.
- **The till asks the card provider what happened to an unclear payment
  (ut-docs#6577).** For a payment plugin that declares `payment.<key>.status`:
  a payment the till lost track of is looked up instead of charged again, a
  restart closes payments the provider says were never charged (paid ones are
  listed for a manager, never sent back by themselves), and **Payments needing attention** has **Ask the provider**. While the
  customer pays, the till says whether the card machine has the payment. An
  unclear answer changes nothing. Plugins without the hook behave as before.
  **With SumUp, update the SumUp plugin to 1.14.5 or later first.** An older one
  can leave an unclear payment without an answer. The till then keeps the sale
  locked and says what to do: New sale, look at the payment at the provider, and
  update the payment plugin.
- **An unclear card payment always has a way out (ut-docs#6577).** When the sale
  is cleared, the payment appears under **Payments needing attention** at once,
  not after the next restart, also when the plugin is off or not connected. A
  second **Pay** after the plugin was switched off no longer records the sale as
  paid.
- **New sale asks to cancel a card payment left behind (ut-docs#6577).** The till
  asks the plugin to cancel a payment that may still be waiting. Not every plugin
  can stop the card machine then: with SumUp the customer may still be able to
  pay, so the till says to look at the machine and cancel there. **Pay** sends a
  lost Cancel again. Once the provider says a payment was
  cancelled or declined, the next **Pay** is a new payment.
- **Release tills carry our publisher key (ut-docs#8428).** Every release
  build now compiles in Universal Till's own plugin-publisher public key
  beside the marketplace key, and a release without it fails. With it a till
  can tell our own plugins from others: Tap to Pay setup, a plugin's cloud
  records and urgent payment fixes that install by themselves (ADR-0287) need
  it. Source builds are unchanged.
- **Urgent fixes of our own payment plugins install by themselves (ADR-0287).**
  Only versions Universal Till marked as urgent, only while no sale, order,
  payment or refund is open, and only when the version asks for no new
  permission, tender, hook, host, setting or data migration; otherwise the
  status bar and **Plugins** say that an urgent update waits. A switch is
  stopped at 15 s and the earlier version is put back; a waiting request
  shows "The payment plugin is updating" after 2 s. A stopped switch, or one
  that failed three times, waits for a manager. A switch that does not end is
  reported after 30 s ("The payment plugin update is stuck. Restart the
  till."). Additional tills switch any
  payment plugin version only while idle, with the same limits. A version that does not start is replaced by the earlier one,
  and a manager's rollback is kept. Nothing installs until the marketplace
  lists such a version, this build carries the first-party publisher key and
  the release carries our publisher signature.

- **Online bookings can reach the till (ut-docs#8637, ut-docs#3162).** Groundwork for
  the online booking page; it does nothing until a plugin made for it is
  installed and the cloud service has the feature switched on. A Universal
  Till plugin with the `cloud:records` permission can send a declared set of
  its data (for example free times and staff names) to the shop's cloud
  account, and the main till hands a new online booking from the cloud to that
  plugin. Data is sent only while the feature is on in the plugin's settings
  and the shop's plan includes it. Switching it off makes the till ask the
  cloud to delete what was sent, again and again until the cloud answers. A
  plugin that is busy or updating is asked again, for at least 2 hours, before
  the till reports a failure. Selling never waits for any of this: offline,
  the data stays in a queue, and the cloud sync chip in the status bar turns
  amber with "Some updates are waiting to reach the cloud" when something was
  refused or has waited more than 10 minutes. Migrations 173 and 174.

- **The till can tell a manager about a new version of our terms (ADR-0289).**
  When Universal Till publishes a new version of the Merchant Terms or of the
  Data Processing Agreement, the till opens a notice page for a manager right
  after sign-in, or at the first admin page they open: what changed, the date
  it applies from, the last day to end the terms without charge (30 days from the day the shop was
  first shown the notice), and the address of the full text with a QR code.
  **I have read this** records who, when and which version on the till and
  sends the cloud the notice, the times and the role. Never during a sale,
  never for a cashier, never in the demo or on a self-order kiosk, at most once
  a day, and it stops
  opening by itself after three times **Later**, except once in the last seven
  days before the version applies to the shop and once on the first day it
  applies. While a notice is unread, a row at the top of Settings links to it;
  it is also a row in Notifications when the notification centre is on. The
  first showing is recorded and audited too (user, role, language, release and
  a SHA-256 of the text shown). The day a shop was told is set by the cloud's
  clock, so a till clock that is behind cannot shorten the 30 days. Nothing is
  shown yet: the cloud's switch is off and this release carries no notice of
  its own.
- **A plugin can learn that nothing was sent.** A plugin that adds
  `report_not_sent` to an `http_request` gets its own code when no connection was
  ever made (the name did not resolve, connection refused, no route). A refund
  tried while the shop is offline can then be a plain refusal, not an open
  question. Everything not proven stays the general error, and older plugins see
  no change.
- **Every currency with no decimals or two decimals can be chosen.**
  **Settings > Currency** and the first-run setup now list every such currency
  of ISO 4217 (about 150, from the list published 2026-09-17), with a search
  field; the thirteen that were there stay first. The Rwandan franc has its
  own entry (`FRw 1,500`); every other new currency is written with its code
  (`KES 1,500.00`). The list is one data file inside the till
  (`internal/httpx/currencies.json`). Three-decimal currencies are not offered
  yet. A currency without a list of notes and coins closes a shift on the
  counted total alone. A currency code the till does not offer is now refused
  when saved (it used to be stored and written with two decimals).
  A till that already has sales under a currency code it was given by hand
  (for example `RWF`, written with two decimals until now) keeps those two
  decimals after the update (shop-wide `store.currency_decimals_in_force`).
  Saving the same currency again on such a shop is refused; a settings read
  fault never changes the decimals in force, and a till that cannot read the
  record at start does not start. The search also finds a currency by
  country name.
- **A shop can write its currency with its own symbol.** **Settings >
  Currency** has a new field, **Your own currency symbol**, with a choice of
  before or after the amount (`KSh 1,500.00`, `1,500.00 KSh`). It replaces the
  till's symbol or code on screens and receipts under the display modes
  automatic and symbol; the mode code still shows the code, and a printer
  that cannot print the symbol prints the code. Up to 8 letters, combining
  marks, currency signs, `.` or `/`; digits, spaces and markup are refused.
  Stored shop-wide as `store.currency_own_symbol` (`CODE:before:TEXT` or
  `CODE:after:TEXT`), so it never applies to another currency; choosing
  another currency in Settings removes it.
- **Currencies with three decimals can be chosen.** The Bahraini, Jordanian,
  Kuwaiti, Libyan and Tunisian dinar and the Omani rial are in
  **Settings > Currency** and the first-run setup (`KWD 1.250`; 1000 minor
  units to the dinar). Prices, totals, tax, change, receipts and the stored
  sale are checked end to end with three decimals. A payment method that
  comes from a payment plugin is refused on such a till before any plugin is
  asked (`pos.toast.payment_plugin_three_decimals`): a plugin gets minor units
  and the code only, and none can yet declare that it handles three decimals.
  Cash and the till's own methods work. A till that already has sales under
  one of these codes (written with two decimals until now) keeps two decimals,
  by the same rule as the currencies without decimals. Not built: rounding a
  cash total to the smallest coin.
  In the first-run setup the currencies are touch buttons, not a drop-down
  list: the chosen currency's button is shown and the search shows the
  matching ones.
- **Refunds for card providers that name the payment in the URL (ut-docs#8587).**
  A relay payment plugin may declare `relay_refund.ref` as `/params/<name>`; the
  till then checks the path parameter against the sale's own payment. Other
  plugins are unchanged.
- **A payment plugin is told what is already refunded (ut-docs#8595).** Each
  entry of `original_payments` on a refund carries `refunded_amount`, what this
  till has booked as refunded on that payment. It is left out when the till does
  not know it per payment. Older plugins ignore it.
- **A card refund without a clear answer is closed only by saying what happened
  (ut-docs#8587).** **Mark as handled** is gone from refunds under **Payments
  needing attention**. A manager enters the total the payment provider shows as
  refunded for the sale, and the till compares it with its own records, also
  those of other tills. If this refund is missing, the till records the return
  once, with signature, stock and receipt, and does not ask the provider again.
  If nothing is missing, the refund is closed and the sale can be refunded again;
  the next refund tells the payment plugin (`closed_refunds`), so it asks the
  provider first. A sale paid with
  several cards has one field per payment. If the totals do not answer it, or the
  provider shows less than is recorded, nothing changes. A refund
  closed with the old button is listed again, and its sale takes no other refund,
  also not in cash, until a manager answers, for 90 days after it was closed; the
  refund screen lists what blocks the sale and links to the manager's list. The
  till records nothing while it has no contact with the shop's other tills,
  unless the manager looked there. A wrong answer can be changed there, with an
  audit entry; a recorded return is never taken back. When a plugin sends nothing because of an earlier refund
  (`refund_not_sent`), the refund screen says not to give cash until a manager
  has checked with the provider, instead of "try again or choose another
  method". Needs the plugin versions that read `closed_refunds`: an older
  plugin does not check a total that was too low.
- **The shop chooses how long the card machine waits (ut-docs#8740).**
  **Settings > Payments > Wait for the customer on the card machine**: 2, 3 or
  4 minutes (shop-wide setting `payments.card_wait_minutes`, default 4,
  manager PIN, also changeable from the shop account). It applies only to a
  payment method whose plugin declares its own wait
  (`authorize_wait_seconds`); the till grants the chosen minutes plus 45 s for
  the plugin to cancel and read the result, never more than the plugin
  declared, and writes the same value into the call it sets the deadline for.
  Other card payments and tap to pay are unchanged. 3 and 4 minutes need a
  card machine plugin that declares them (version 0.4.3 or later).
- **Unsigned sales list and export (owner decision 2026-12-11).** Managers get
  **Menu > Administration > Unsigned sales**: every sale completed while the
  signer was unreachable or signing was switched off, with a date filter, a CSV
  and a JSON download (`unsigned_sales.v1`), an outage log (start, end, count)
  and an audit row for each download. Nothing is signed later and no stored
  sale changes. An optional send of the same list is behind
  `UNSIGNED_SALES_SEND_ENABLED` (off by default; settings
  `fiscal.unsigned_send.mode` off/manual/auto and
  `fiscal.unsigned_send.destination`, empty by default, so nothing is sent).
  The recipient and format are not agreed yet: do not turn it on in a shop
  until they are confirmed in writing.
- **The main till re-checks PIN uniqueness from a sealed PIN (ut-docs#7417).**
  New shop-wide switch `users.apply_pin_recheck` (off by default, changed on
  the main till only, no Settings screen yet). On, an additional till with a
  pinned link to the main till seals a new PIN to the main till's directive
  key and sends it next to the hash; the main till refuses a PIN another
  active user already holds (`409 pin_taken`, "That PIN is already in use")
  even when the additional till's copy of the users is stale. New
  `GET /api/sync/directive-key` serves the key (created on first request).
  An older till, an unpinned link or the switch off sends the hash only, as
  before. The main till's own PIN changes and cloud PIN directives now share
  one lock with the check.
- **Item picture galleries on the till (ut-docs#7101).** An item (and a
  variant) with several pictures now shows them all: a read-only gallery under
  the picture on the catalog Item image tab, a **Photos** button on a variant
  with pictures of its own, and a viewer that opens from a photo button on the item's tile or the basket line's photo
  on the sale screen (cashiers can look, nobody edits there). Swipe, arrows,
  arrow keys, a counter, **Open larger**. The first picture arrives with the
  item; the others download in the background (1024 px JPEG), within a disk
  budget of the smaller of 512 MB and a tenth of the free space, least recently
  viewed removed first, paused below a disk or memory floor, shown by a
  status-bar chip for managers and under Settings > Diagnostics > Pictures.
  A joined till shows the same pictures. Migration 141 adds
  `gallery_file_state`.
- **Sign people out on other tills when their PIN or role changes
  (ut-docs#2758).** New switch under Settings > Sign-out on user changes
  (off by default). On, the main till nudges its other tills after any user,
  PIN or role change, and an additional till signs out a user whose PIN, role
  or active state changed (or who was removed) on the pull that applies it.
  An offline till converges on its next sync. PINs and hashes are never logged.

- **One tree for Tills & devices, and old entries you can remove
  (ut-docs#7173).** Settings > Tills & devices is now one list of sections:
  This till, Shop and sync (your shop account, plan and **Reconnect this till
  to a shop**), Other tills, Old entries, Add a till, Card readers, Kiosk and
  Notices. The five-tab Tills page, its **Manage tills** button, the Registers
  link and the Settings tab are gone; every old address (`/tills`,
  `?tab=...`, `#registration`, `#subscription`) still opens the matching
  section. This till has one Save for its name and register, and the device
  ID and key fingerprint sit under **Technical details**. Tills your account
  lists but that were never added on this till (for example the leftovers
  when a phone joins again under a new name) are listed as **Old entries**
  with a plain-words banner and a **Remove old entry** button. Removing asks
  for the manager PIN in a box under the button, not in a dialog. A till
  that might be the same phone is offered as **replace**. Removing an entry
  from your shop account itself arrives in a later update; until then the
  entry says so.

- **A till folder copied onto other hardware moves its numbers ahead
  (ut-docs#6907).** A main till whose whole data folder (secrets included)
  is copied to other hardware (a folder or SD card copy) now notices the new
  machine at its first start and moves receipt and Z numbers ahead once, as
  after a restore; the original keeps counting. A whole-disk clone to another
  PC keeps the machine id and is not noticed, and the official Docker image
  has no machine id, so it is not checked. A copied joined till shows
  **Join the main till again**. Only a hashed machine id is stored. Set
  `UT_HOST_ID` to your own id, different on every machine and set on the
  original before copying (a pin copied with the folder hides the copy), or
  `off` to skip the check.

- **Every till registers itself and reports its changes (ut-docs#6559,
  ADR-0200).** Once setup is finished, the till registers itself with the
  Universal Till cloud in the background (never during a sale, retried with
  capped backoff while offline) and refreshes its record on every start. It
  also reports which software version or plugin changed and when (a small
  local queue, 200 events at most, sent with the next check-in; there is no
  shutdown signal). The setup wizard's last screen and Settings → Privacy
  tell the owner exactly what is sent, show whether the till is registered
  and when the cloud last answered, and have a **Send usage facts** switch
  (the control moved from "Till registration → Cloud record" so the notice's
  "Settings > Privacy, switch off Send usage facts" is literally true; the
  check-in now also sends the build's release channel, which the notice
  always listed). The "Register this till" opt-in, the Register
  now button and the terms box in the wizard are gone. A source build, a
  demo, a test till (`UT_NEVER_REGISTER=1`, set by every CI and e2e
  launcher) and a shop in a refused country never register.

- **Camera barcode scan on iPhone and iPad (ut-docs#696).** The sale
  screen's camera-scan button now shows on every device. Where the browser
  has no native barcode reader (WebKit, so every iPhone/iPad, and some
  Android WebViews) a decoder bundled with the till reads the code on the
  device; nothing is fetched from the internet and no frame leaves the
  device.
- **UK age-restricted sales support (ut-docs#3340).** A catalog item can be
  flagged "Age restricted (ID check at the till)". The till gates tendering
  a sale on the cashier recording an ID-check outcome (accepted/refused)
  for any unverified restricted line, via a non-modal sheet; the outcome is
  recorded with the sale. The self-order kiosk fails closed (no completion,
  "pay at the counter") on any restricted item, and staff take over via the
  existing kiosk PIN-login path. No jurisdiction-specific age or date is
  hardcoded — only the generic flag and prompt mechanism ship in core.
- **Users and PINs from my. (ut-docs#2810, ADR-0115 §2 amendment).** The
  main till applies the cloud directives `save_user`, `set_user_pin` and
  `deactivate_user` (contract: ut-docs `reference/till-user-directives.md`).
  A PIN arrives only HPKE-sealed (RFC 9180, X25519 / HKDF-SHA256 /
  AES-128-GCM) to a new main-till directive key,
  `<data dir>/secrets/directive-x25519.key`, created at the main till's first
  cloud check-in and reported as `directive_key` on every check-in. Satellite
  tills never create or report one and leave these directives to the main
  till. The main till's config report now also carries `users` (never PIN
  hashes or sessions).
- ut-cloud: `claims.DirectiveMinTillVersion` for `save_user`,
  `set_user_pin` and `deactivate_user` is the release that ships this entry
  (the first release after **v0.28.0**, which was cut just before this
  merged; v0.28.0 does not contain it).
- **Install channel for store builds (ut-docs#6388, ADR-0194).** Each build knows whether it is a sideload, Google Play, App Store or direct build; on Play and App Store there is no plan purchase surface (the routes answer 404), no self-update check and no marketplace paid badge, and an unknown channel fails closed to the App Store rules.
- **Claim code as text on store builds (ut-docs#6401).** On Google Play and App Store builds the claim card shows the code as plain text with instructions for another device, with no link or QR; help and release notes drop the plan-purchase text there, and `guard-store-strings.sh` keeps checkout URLs, prices and buy wording out of them.
- **About screen with legal links (ut-docs#6402).** A new About screen, open to every signed-in role on every channel, links to the privacy notice, the terms, a generated open-source licences page (CI fails when it is stale) and account deletion.
- **Store-build review fixes (ut-docs#6388, #6401, #6402).** On Google Play and App Store builds the Support partner topic shows no link or QR, the Software update topic no longer explains sideloading and is not linked from Settings, and the setup wizard's update routes answer 404. The About screen's privacy link opens the app privacy notice, the licences open inside the till with a back link, and web addresses are shown as text on a kiosk. The licences page now also lists the Go runtime and the front-end code shipped with the till. `guard-store-strings.sh` also catches schemeless checkout addresses, prices, "Upgrade now" style wording, templates, scripts and translations; a Play Android build must carry `-PinstallChannel=play`.
- **Card slip text in the cloud sales journal and the sales copy (ut-docs#8722, ADR-0276 Amendment 2026-12-24).** The card slip a payment plugin printed (`payments.receipt_text`) now travels on the payment in the cloud sales journal (`payments[].receipt_text`, still dark behind `sales_journal_cloud_enabled`) and in the LAN sales copy to additional tills (pos-lan-sales-mirror 1.3.0; migration 179 adds `mirror_payments.receipt_text`), so a promoted till reprints a copied card sale with its slip. A slip holding a full card number, or a masked number showing leading digits, is withheld (the sale still travels without it, and the till logs the sale id, never the text); the rule and its test cases are shared with the cloud (`internal/cardslip`). Structured card fields (masked number, approval code, terminal and trace ids, references) still never leave the till, and the live sale detail on my. stays without the slip. A sale without a slip uploads exactly as before (no re-upload). Release after the cloud accepts the field.

### Changed

- **Shop details has the same address form as a customer address.** The shop's
  country is now a list you search by name, in Settings → Shop details. The
  till asks before it changes the country, because tax rules, receipts and
  plugins follow it. While a signing device is confirmed, only the owner can
  change it. In both address forms, countries that start with the typed text
  come first, and text that is no country is refused with a message.
- **Addresses go from the country down to the street.** Country, region, town
  and postcode come first, and each narrows the next: the region is a list,
  and the town box opens with the biggest towns of that region. Places have
  their local name and are found by the English one too. Free text is always
  accepted. All of this comes from data on the till, so it works offline.
- **Backups and the till's files.** A downloaded backup contains the shop's
  data. A new machine restored from it must be connected to the cloud in
  Settings. The till's files are readable only by its own
  account: a script of your own that copies backups must run as that account.

- **Local dates follow `TZ` on a system without time zone files.** The till now
  carries the time zone data itself. Where `TZ` is set but the system has no
  zone files (for example the till's own Docker image), local dates used UTC
  until now; from this update they follow `TZ`, so the business day moves once,
  at the update. Other systems see no change.
- **Table QR codes now open the cloud — reprint the ones you printed
  (ut-docs#4338, ADR-0159).** The QR on the Tables page opens your shop's
  ordering page in the cloud, so it needs the Shop plan or above and a till
  connected to the cloud. The till no longer serves table ordering on the
  shop network: **every table QR printed before this update stops working
  and must be reprinted**, and another device's browser can no longer open
  the self-order kiosk unless its network is allowed with
  `UT_UI_ALLOW_CIDRS`.

### Fixed

- **Android: a long first start no longer ends in an error (ut-docs#8855).**
  Updating the data after an update does not count against the 30 seconds the
  app waits for the till. Meanwhile the screen says that the till is starting
  and which step it is at, not an empty page. If a start does fail there is a
  **Try again** button, and opening the app again tries again too; before, the
  old error stayed until the app was stopped by force.
- **A Turkish fiscal device answer that is not a firm "no" keeps a sale or refund open.** A refusal counts only
  when the device's bridge marks it final (`"final": true`, the device did nothing); any other refusal, an empty or
  odd answer, or a timeout is unclear and goes to a manager, whatever language the device's message is in. A plugin version that needs a newer till is no longer downloaded again on every sync by a joined
  till, and a plugin whose minimum till version is not a version is refused.
- **Plugin pages have more time on Android, and a slow button no
  longer says it failed (ut-docs#8351).** Plugins run slower there, so a
  plugin's page and its buttons may take 5 s instead of 2 s. Payments, tax,
  receipt signing and every other plugin call keep their limits, and a slow
  page never takes the place kept free for a sale. On every till, a button or
  form that runs out of time now says that the till can't tell whether it was
  saved, with a **Reload** button. It used to say "That didn't go through",
  which could lead to the same booking being entered twice.
- **A card refund without a clear answer stays open on this till.** The till
  counts a refund as refused only when the payment plugin names a definite
  reason (a card, setup or request reason from the published list). A network
  error, a timeout, a crash, an unreadable answer or any other reason keeps the
  refund open: repeating it uses the same id, and any other refund of the sale
  waits. A manager sees it at once under **Payments needing attention** and can
  mark it as handled, without a restart. On the sale side, a payment plugin that
  crashed no longer counts as "declined", and a sale waiting on an unclear
  payment is freed only by a result for that payment. A payment the provider
  calls already refunded or disputed has its own text: do not pay it again. A
  refusal after an earlier unconfirmed refund says to check with the provider
  before cash is paid. With
  several tills, another till of the shop does not know about the open refund. With
  the plugin switched off, repeating an unclear payment or refund is no longer
  recorded as paid or refunded.
- **A changed reference can no longer charge a customer twice.** While a card payment of a sale is unclear, paying
  again with another reference is refused without asking the card machine, and a split sale stays locked until every
  unclear payment in it is settled, even when another part of it is refused or the till cannot record the new try.
- **A settings change the till could not read is tried again, and a save
  cannot undo it.** When a settings re-derive is skipped because the read
  failed, the till now retries it by itself (2 s, doubling to 30 s) until
  one read succeeds, and stops when the till shuts down. Until then a
  Settings save answers "Settings are being refreshed. Try again in a
  moment." and writes nothing: a state save
  rewrites every setting from memory and would have written the old values
  back over the ones that arrived from the main till or the cloud. The
  currency start check also stops waiting as soon as its context ends.

- **A plugin made for a newer till is refused, with a clear message
  (ut-docs#3288).** The till now compares a plugin's `min_pos_version` with its
  own version when a plugin is installed, updated or imported from a file. It
  used to compare with a fixed number, so the check never worked. The installed
  version stays. Development builds are not limited, and `1.0.0`, the
  placeholder in the early plugins, still means "any till".
- **A failed settings read no longer resets the till's settings.** The
  settings re-derive that runs after a pull from the main till, a cloud
  directive or a forwarded save used an unchecked read: when the read failed
  (a locked or faulty database, a cancelled request) every setting fell to its
  default until the next healthy re-derive, so a till in Rwandan francs showed
  1500 francs as "£15.00". A failed read now changes nothing.
- **A till that cannot read how its currency is written says so on screen.**
  At start it now waits about 10 seconds for its settings (it was 1 second),
  then shows the boot-failure screen with its own message and a retry,
  instead of ending with a log line only.

- **Turkish fiscal device: a refused refund now says why.** The plugin (0.1.2)
  answered every failed sale and refund without a reason. It now sends a code: refused
  by the device, no connection, not set up, or "not known" when the
  device was asked and gave no clear answer.
- **A long card payment no longer runs into another timer (ut-docs#8740).**
  All three happened with the earlier 2 minute wait too.
  - Self-order kiosk: the idle reset is paused while the checkout request is
    open and starts again after every outcome. The window says it is waiting
    for the card machine and offers no Cancel or exit meanwhile. Before, the
    kiosk reset after 60 s and the approved payment was reversed with no sale.
  - Idle auto-lock: a session does not lock while its own payment request is
    running, a split payment included; the window starts again when it ends.
    Nothing else keeps a session open longer than before.
  - Lost connection while paying: the screen keeps checking while the till
    answers that the payment still runs, up to 330 s (ADR-0277, amended). A
    till that does not answer is still given up after 60 s. When the browser
    itself resends the payment request after a drop, the screen now starts
    this check too; before, it took the till's refusal of the copy as the
    answer and stopped watching the payment.
  - Self-order kiosk, lost answer: each checkout now has a request id like the
    cashier's. When the browser resends a checkout after a drop, the till never
    pays the copy: it waits for the first payment and shows that order. Before,
    a customer who had paid saw an untranslated "basket is empty", a copy after
    a decline started a second card request, and a late copy could pay the next
    customer's basket.
  - Self-order kiosk, a connection that hangs without closing: the window ends
    after 360 s with "Do not pay again" and the kiosk resets as usual. Before,
    it waited for ever.
  - Self-order kiosk, a checkout that reaches the till late never runs: each
    one names the basket it was made for and must start within 30 s of the
    tap; one whose connection has already closed does not start either. An
    order on a connection that drops after the start keeps its own number.
  - Self-order kiosk: every checkout answer carries the till's time, so the
    page's deadlines follow a clock step; the page itself is never cached. A
    checkout with a malformed request id is refused. In pay-at-counter mode an
    order that did not start says "please try again", not "ask at the
    counter". A kiosk page without a request id (loaded before this release)
    still checks out without the deadline and basket checks; the id becomes
    required in the release after this one (ut-docs#8808).
  - Self-order kiosk, two screens on one basket: the second one says "This
    order is being completed on another screen right now", not "do not pay
    again".
  - Self-order kiosk, pay at the counter: an order with no answer, or one the
    till no longer has, now says "Please ask at the counter before you order
    again". Before, the window showed nothing or stayed open.

- **Create payee asked with a red button (ut-docs#7314).** In Reports >
  Tips, the confirm for **Create payee and use** now has the normal button
  colour; red stays for actions that remove something.

- **First-run "Start selling" did nothing (ut-docs#6929, Microsoft Store
  certification 10.1.2.10).** The admin PIN step used browser validation on
  fields hidden in a later step, so a PIN that was not 4 to 8 digits blocked
  the final button silently. The PIN step now states the rule, refuses a bad
  or mismatched PIN with a message next to the field, and "Start selling"
  always either finishes or jumps back to the step that needs fixing. A failed
  save shows the wizard's own message (and is logged) instead of a bare "setup
  failed" page, errors clear when you move on, Enter works as Next, the button
  shows "Setting up…" while saving, and Next / Start selling stay on screen on
  small and scaled displays.

- **Lock, status and exit-to-OS stay reachable from the full-screen
  Inventory and catalogue dialogs (ut-docs#6125).** The item editor, Import,
  Tax codes and the stock dialog now sit beside the nav rail and above the
  status bar, and carry a compact Lock and exit-to-OS in their title line at
  every width. Import and Tax codes scroll as one box with their head pinned.

- **Card refunds no longer stop working after about 1,000 card sales
  (ut-docs#6438).** A card plugin's approved answer may now carry
  `transaction_ref` (the provider's charge id). The till stores it on the
  sale's payment row and hands it back to the plugin on the refund as
  `original_payments`, so a refund finds the original payment from the sale
  itself: on any till, after a plugin reinstall, with no per-sale plugin
  storage (which the host caps at 1,024 keys). Needs Stripe / SumUp plugin
  1.4.0 or newer for the full effect; plugins never auto-update, so update
  each till by hand. A card sale the till never linked must be refunded in
  the provider's dashboard. The settle event also gains
  `authorize_request_id` and `transaction_ref`. The SDK fake host now enforces
  the 1,024-key cap like the real host.
- **Import and Tax codes dialogs scroll on touch screens (ut-docs#6553).**
  On the tablet and the phone the Import catalog and Tax codes dialogs could
  not be scrolled, so the lower part (the import steps, the New tax code
  form) was out of reach, and their content sat against the screen edge. The
  dialogs now scroll, have normal margins, keep the Catalog back button in
  view while you scroll, and the last field stays above the on-screen
  keyboard.

- **Promoting a till counts its own late sales once (ut-docs#5777, #5807).**
  When an additional till is promoted to main till, its own sales that the
  old main till recorded only after its last day close are now counted in
  the promoted till's next Z report, exactly once. The till learns when the
  main till recorded each of its sales from the sales copy, both the regular
  feed and a full re-sync. Upgrade the main till first: a till that re-syncs
  its copy from a main till older than this release, or copies from one
  older than the release that introduced the sales copy's arrival times,
  keeps no recording time for those sales, and after a promote they still
  appear in no Z. A gift-voucher sold in such a sale still shows only in the
  old main till's voucher totals.
- **Opening another order no longer loses an "add by hand" counter order
  (ut-docs#3586).** A pay-at-the-counter order with no items the till could
  price (only lines listed to add by hand) counted as an empty basket. If the
  cashier then opened another order, that order was not held first: it was
  replaced, with no held entry and no sale. Tapping **Hold** on it also showed
  the "basket is empty" error. Both now treat it as a real order: opening
  another order holds it first under its own name, and **Hold** parks it.
- **Marketplace installs check plugin settings like the importer does
  (ut-docs#3514).** A marketplace-installed plugin whose manifest has a
  malformed setting-bound permission (`net:@setting:`/`tcp:@setting:`, or
  one naming a setting it doesn't declare) or an unknown setting type (a
  typo of `secret`, which would have stored that value unsealed) is now
  refused at install with the same message the importer gives, instead of
  installing and silently granting nothing. Installed plugins are not
  re-checked.

- **A Linux till that can't update itself now says so (ut-docs#2733).** With
  automatic updates on (the default) and an update waiting, a till whose
  install folder it can't write — a .deb install whose ownership broke —
  skipped the nightly update silently, forever, while Settings still said
  "Update automatically". The status-bar update chip now says the till
  can't install the update by itself and links to Help → Software updates
  (reinstall the latest .deb); Settings → Software update → Check now shows
  the same. A chip, never a dialog; additional tills keep their own
  follow chip.

- **A queued tax plugin no longer retries forever once one is already on the
  till (ut-docs#3511).** A fiscal plugin queued during setup, before a tax
  plugin for the country arrived by file or with a restored backup, kept
  being retried in the background and kept its Settings reminder up. The
  retry now sees the local plugin, drops the queued one without touching the
  catalog, and never installs a second fiscal plugin; if that local check
  itself fails, the entry simply stays queued for the next attempt.

- **A 0% shop default tax rate is charged 0% (ut-docs#3392).** A shop whose
  default tax rate is set to 0% (the US and "Other" presets, or any shop
  that chose 0%) was charged 20% on every item with no tax code of its own,
  because the sale engine treated a 0% default as "not configured".
  **Behaviour change:** after this release those items are charged the
  shop's 0% default. Shops with a non-zero default rate are unaffected, and
  so are items on a tax code. Completed sales are unchanged.
- **A completed sale can no longer be reopened (ut-docs#3368).**
  `POST /api/pos/sale/status` used to accept any target status for any
  sale, so a completed sale could be set back to `open`/`parked` and drop
  out of every report and Z total. A completed sale can now only be
  `voided`; `refunded` (counted by no report — real refunds are return
  sales) and `completed` (only tender completes a sale) are refused as
  targets; `voided` is final. A refused change answers 409 with nothing
  changed and no audit row. Voiding through this API now needs the
  `refund` permission, or a manager's PIN in `override_pin` (the audit row
  then names the approver and the refused operator). No till screen calls
  this route.
- **A 0% tax code is charged 0% (ut-docs#3250).** An item on a tax code
  whose rate is 0% (zero-rated food, an exempt line) was charged the shop's
  default rate, because the sale engine treated a 0% rate the same as "no
  tax code". Now only an item with no tax code, or one whose tax code no
  longer exists, falls back to the default rate. **Behaviour change:** a
  till with items on a 0% tax code was in practice charging the default VAT
  on them; after this release those items are charged 0%, which is what the
  tax code says. A sale parked before the update is re-rated at 0% when it
  is resumed. Completed sales are unchanged.
