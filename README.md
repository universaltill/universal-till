# Universal Till

> Ultra-light, offline-first point of sale system. Free forever. Run anywhere.

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)
[![Go Version](https://img.shields.io/badge/Go-1.21+-00ADD8?logo=go)](https://golang.org)
[![Translation status](https://translate.universaltill.com/widget/universal-till/svg-badge.svg)](https://translate.universaltill.com/engage/universal-till/)
[![PRs Welcome](https://img.shields.io/badge/PRs-welcome-brightgreen.svg)](CONTRIBUTING.md)
[![Discord](https://img.shields.io/badge/Discord-Join%20Us-7289da?logo=discord)](https://discord.gg/universaltill)

---

## 🌍 Help translate Universal Till

Your language, your shop. Anyone can help translate the till in a browser, with no code and no Git:
**[translate.universaltill.com](https://translate.universaltill.com/engage/universal-till/)** — sign in, pick a language, fix or add wording. Native speakers are very welcome, especially for French, Chinese, Malay, Spanish, Portuguese, Turkish, Arabic and Persian. Suggestions are reviewed before they reach tills.

<a href="https://translate.universaltill.com/engage/universal-till/"><img src="https://translate.universaltill.com/widget/universal-till/svg-badge.svg" alt="Translation status"></a>

Pick your language and help finish it:

| Language | Status |
|---|---|
| Deutsch | <a href="https://translate.universaltill.com/engage/universal-till/-/de/"><img src="https://translate.universaltill.com/widget/universal-till/-/de/svg-badge.svg" alt="Deutsch translation status"></a> |
| Español | <a href="https://translate.universaltill.com/engage/universal-till/-/es/"><img src="https://translate.universaltill.com/widget/universal-till/-/es/svg-badge.svg" alt="Español translation status"></a> |
| Português | <a href="https://translate.universaltill.com/engage/universal-till/-/pt/"><img src="https://translate.universaltill.com/widget/universal-till/-/pt/svg-badge.svg" alt="Português translation status"></a> |
| Français | <a href="https://translate.universaltill.com/engage/universal-till/-/fr/"><img src="https://translate.universaltill.com/widget/universal-till/-/fr/svg-badge.svg" alt="Français translation status"></a> |
| Türkçe | <a href="https://translate.universaltill.com/engage/universal-till/-/tr/"><img src="https://translate.universaltill.com/widget/universal-till/-/tr/svg-badge.svg" alt="Türkçe translation status"></a> |
| العربية | <a href="https://translate.universaltill.com/engage/universal-till/-/ar/"><img src="https://translate.universaltill.com/widget/universal-till/-/ar/svg-badge.svg" alt="العربية translation status"></a> |
| فارسی | <a href="https://translate.universaltill.com/engage/universal-till/-/fa/"><img src="https://translate.universaltill.com/widget/universal-till/-/fa/svg-badge.svg" alt="فارسی translation status"></a> |
| 简体中文 | <a href="https://translate.universaltill.com/engage/universal-till/-/zh_Hans/"><img src="https://translate.universaltill.com/widget/universal-till/-/zh_Hans/svg-badge.svg" alt="简体中文 translation status"></a> |
| Bahasa Melayu | <a href="https://translate.universaltill.com/engage/universal-till/-/ms/"><img src="https://translate.universaltill.com/widget/universal-till/-/ms/svg-badge.svg" alt="Bahasa Melayu translation status"></a> |

Your language is not listed? Say so on the [translation page](https://translate.universaltill.com/engage/universal-till/) and we will add it.

---

## 🚀 What is Universal Till?

**Universal Till** is a modern, free, and open-source point of sale (POS) system designed to run on **any hardware** — from Raspberry Pis to old tablets to professional POS terminals.

### Why Universal Till?

- ✅ **100% Free Core** - No monthly fees, ever
- ✅ **Offline-First** - Works without internet, syncs when available
- ✅ **Run Anywhere** - Raspberry Pi, Android tablets, iPhone and iPad (in testing), old hardware, or dedicated POS terminals
- ✅ **Plugin Ecosystem** - Extend functionality with free or paid plugins
- ✅ **No Lock-In** - Export your data anytime, switch systems freely
- ✅ **Open Source** - MIT licensed, fork and modify as you wish
- ✅ **Fast & Lightweight** - Written in Go for blazing performance on cheap hardware
- ✅ **Multi-Platform** - Android and iOS phone/tablet apps (iOS in internal testing), web interface, or dedicated terminal

---

## 📸 Screenshots

Real screens from v0.21.4, running on the demo catalogue (no real shop data).

| Sell screen | Taking payment |
|---|---|
| ![Sell screen: basket on the left, category tabs and quick buttons with product photos on the right](docs/images/till-sell.webp) | ![Tender panel with Cash and Card over the sell screen, with "customers also buy" suggestions under the basket](docs/images/till-pay.webp) |
| **Reports** | **Your language, right-to-left too** |
| ![Reports: revenue, sales count, average sale and tax tiles above a top-items list](docs/images/till-reports.webp) | ![The same sell screen in Persian, mirrored right-to-left](docs/images/till-sell-fa.webp) |

Owners manage the shop from any browser at
[my.universaltill.com](https://my.universaltill.com). More screens are on
[universaltill.com](https://universaltill.com/en-gb#tour).

---

## 🎯 Perfect For

- 🛒 Retail stores (clothing, electronics, convenience, etc.)
- ☕ Coffee shops and cafes
- 🍕 Restaurants and food trucks
- 🌮 Pop-up shops and market stalls
- 💊 Pharmacies and health stores
- 📚 Bookstores and specialty shops
- 🌍 Businesses in emerging markets
- 🔐 Privacy-conscious businesses
- 💰 Anyone tired of expensive POS subscriptions

---

## 🌟 Key Features

### Core POS (Free Forever)
- Fast checkout and sales processing
- Inventory management
- Customer management
- Receipt printing (thermal and regular)
- Order status tracking (new → preparing → ready → collected, one-tap for kitchen staff; on linked tills every till sees and updates the whole shop's orders, with silent local fallback when the main till is unreachable)
- Customer order tracking via QR (Shop plan and up: the self-order kiosk confirmation shows a QR, for orders paid at the kiosk and pay-at-counter orders alike; the customer follows their order's status — and nothing else — live on their own phone over the shop's network, a pay-at-counter order showing "waiting for payment" until it is paid; paid on a different till than the kiosk, the link can't follow it yet — ut-docs#4238; counter sales carry the same QR on the printed and on-screen receipt, switchable in the receipt designer — ut-docs#908)
- Kitchen station routing (send each category — or a single item — to its own kitchen printer, kitchen display screen, or both; discover network printers already on the LAN instead of typing an address by hand)
- Kitchen display (a per-station live order screen for a second monitor on the till — same one-tap status buttons and live refresh as the Orders page; the LAN-paired standalone display device is a follow-up)
- Table floor plan and assignment (draw your dining room, name each table, drag it into place; assign an order to a table from the basket or move a held order to a different free table, and the plan's free/open-order status lights up live)
- Open orders (every held sale in one list — name, table, item count, total and how long it has been waiting; holding a recalled sale again keeps it as the same order, under the same name, rather than creating a new one. On linked tills an order held on any till shows on every other till and can be picked up there, with silent local fallback when the main till is unreachable)
- Category management (create, rename, reorder and deactivate the categories that group your catalog — the sale-screen tabs, the catalog item editor's Category field, and what kitchen-station routing sorts by; each category also carries a tile/tab colour, the modifier groups every item in it inherits at sale time — with a per-item skip — and its kitchen-station routing, which an item can override from its own editor)
- Barcode scanning (USB/Bluetooth scanner, or a device camera — no dedicated hardware required)
- In-POS Bluetooth pairing (a manager scans for, pairs, trusts and forgets a Bluetooth scanner or scale from a Settings-side panel — no OS settings or SSH). Two backends behind one page (ADR-0080): BlueZ over D-Bus on Linux/Raspberry Pi, where the .deb ships the scoped grant the till service needs (ADR-0078), and Android's own BluetoothAdapter on a tablet till. On Android the page also offers to switch the radio on and to grant the Bluetooth permission. Unpairing is the one operation Android gives apps no supported route to, so it succeeds on some versions and otherwise hands the operator to Android's own Bluetooth settings — never reporting a device as forgotten while it is still paired.
- Multi-currency support
- Tax calculation (configurable by region)
- Employee management
- Basic reporting and analytics
- Offline queue (syncs when online)

### Hardware Support
- USB barcode scanners
- Bluetooth HID barcode scanners and scales (paired from inside the POS on Linux/Raspberry Pi and on Android tablet tills)
- Thermal receipt printers (ESC/POS)
- Cash drawers
- Customer displays
- Payment terminals (via plugins)
- Turkish certified cash registers (YN ÖKC) as a "pay on the device"
  tender — the device takes the money and prints the legal receipt, the
  till keeps its receipt number on every sale (`plugins/tax-tr`, with a
  simulator under `scripts/okc-sim` for development before a device is in
  hand; maker drivers land as their integrator packs arrive)
- Digital scales
- Any standard keyboard/mouse/touchscreen

### Optional Cloud Services
*(paid plans — see [Pricing](#-pricing) for which plan each starts from; the core till never needs them. Tills in one shop sync over the shop's own network on every plan.)*
- Encrypted off-site backup and restore, hosted in the EU (Local Plus and up). The main
  till copies its newest daily backup to the cloud in the background, encrypted on the
  till with a per-shop key the till generates and keeps outside the database; a
  Key-Vault-wrapped copy in the cloud is the owner's choice (on or off, switchable;
  released only through the owner's approval on my.), and the owner can print or
  save the key as a `UTK1-` recovery string (`internal/offsitebackup`, ADR-0199). Restoring onto a
  replacement till needs the shop owner's approval on my. (Settings → Backups → Cloud
  backups; manager PIN on the till)
- Manage from a browser (my.) and a cloud-held catalogue every till follows (basic on Local Plus, full from Shop)
- Mobile tills syncing over the internet (Pro and up)
- Managed fiscal device where a market requires one (e.g. German TSE; Shop and up)
- Remote support sessions (Shop and up) — a technician sees your screen, with your
  permission, and fixes it with you
- Diagnostic mode — with a one-time code from support, the till streams
  structured technical events (never receipts, prices, names or notes)
  until you turn it off in Settings; a rail indicator stays visible the
  whole time
- Multi-location management and consolidated reporting (Multi-location plan)

### Plugin Marketplace
Available now: Stripe / QR Pay / demo card payments, themes, a "No Sale" register-drawer plugin, an AI
assistant (self-hosted by default; a shop may opt into a hosted provider
with its own key — ADR-0085), a webhook/ERP connector, and a help/FAQ
plugin. One-click
install from the in-app store
(`ut-cloud`), Ed25519-signature verified before anything runs.

Picking Germany or Spain in the first-boot setup wizard auto-installs that
country's free language pack in the background — for every merchant,
subscribed or not — through this same verified install path, offline-tolerant
(it just retries once the network's back). No marketplace hunting required;
declining/removing it is one tap in Settings. The wizard's language step also
lists every catalog language pack alongside the bundled locales — pick one
and it downloads and installs on the spot through the same verified path
(falling back to the same background retry if the network drops mid-way).

Picking Germany also adds an optional business-details step (legal name,
owner, tax number, address — never bank details) that kicks off managed
receipt-signing (TSE) setup through Universal Till Cloud for subscribed
shops, with the same offline-tolerant retry posture; progress and any
problem surface in Settings, and the wizard states plainly that Universal
Till holds the device's admin credential (PUK) on the merchant's behalf,
requestable at any time (ADR-0045/ADR-0053).

One narrow exception installs a *tax* plugin by itself
([ADR-0172](https://github.com/universaltill/ut-docs/blob/main/adr/0172-a-new-till-auto-installs-its-countrys-tax-rate-plugin.md),
which amends ADR-0025 decision 4): when setup finishes (a till that joined a
my. shop or one set up with the wizard alone), the till installs the shop
country's tax plugin if there is exactly one that is free, first-party
(`official`), names the country in its `markets`, signs nothing (no
`fiscal.*` hook or capability) and asks for no network and no permission
beyond `events:receive`, `sales:read` and `storage` (checked again on the
Ed25519-verified manifest). It goes through the normal marketplace install,
is first loaded in an unregistered sandbox with one dry `tax.rate.ask`
before it is persisted, never blocks setup or checkout, shows a status chip
(setup landing page, Settings), and is not reinstalled once uninstalled.

Unlike the free language packs above, any other country *fiscal* plugin (e.g.
[ut-plugin-tax-de](https://github.com/universaltill/ut-plugin-tax-de) —
§12 UStG dine-in/takeaway VAT-rate switching plus TSE signing/DSFinV-K
export) is never auto-installed: the same business-identity step only
*prompts* to install it when the marketplace actually has a matching
listing (by its `markets`), and only installs on an explicit tap
([ADR-0025](https://github.com/universaltill/ut-docs/blob/main/adr/0025-country-tax-and-fiscal-compliance.md)
decision 4) — offline-first means a required fiscal plugin can never be a
silent hard dependency. Declining costs nothing: the till still runs
(sales, receipts, config-layer tax rates) with just fiscal export
unavailable until installed.

Categories the taxonomy supports and welcomes contributions for: more
payment processors (Square, PayPal, regional providers), marketplaces
(eBay, Amazon, Shopify), delivery services (Uber Eats, DoorDash,
Deliveroo), accounting systems (QuickBooks, Xero, Wave), ERP integration
(Odoo, ERPNext), and industry-specific features.

---

## 🚀 Quick Start

### Option 1: Install a release (no toolchain needed)

**Raspberry Pi / Debian / Ubuntu** — the recommended shop install
(creates the `pos` service user, installs a systemd service, survives
upgrades, keeps shop data and item photos in `/opt/unitill/data`):

```bash
# arm64 = Raspberry Pi OS 64-bit; use _amd64.deb on a PC
sudo apt install ./unitill-pos_*_arm64.deb
```

To remove a `.deb` install later, the recommended way is the bundled
friendly uninstaller — it offers a **verified backup of your shop data
first** (saved to your home directory, or `--backup-to <dir>`), then asks
separately whether to keep the data (the default; a reinstall picks it up
again) or delete it (type `DELETE` to confirm):

```bash
sudo unitill-uninstall
```

Plain `sudo apt remove unitill-pos` (keeps data) and `sudo apt remove
--purge unitill-pos` (deletes data) still work exactly as before —
`unitill-uninstall` is a front door that ends in those same commands. For
scripted/remote use, non-interactive flags cover the same choices:
`--yes` (accept the default backup, keep data unless paired with
`--purge-data`), `--no-backup`, `--backup-to <dir>`, `--keep-data` /
`--purge-data`, and `--lang <code>` (en/ar/fa/tr).

On a **Raspberry Pi (Pi OS Lite, fresh install)** this also stages the
fullscreen kiosk automatically: the first boot after installing sets up
cage + Chromium and boots straight into the till. To keep a Pi kiosk-free
(dev box), `sudo touch /etc/unitill/no-kiosk` before rebooting.

On a **Raspberry Pi with a desktop (Pi OS "with Desktop", fresh install)**
the till instead comes up as a fullscreen **kiosk overlay on top of the
desktop**: the install seeds kiosk window mode + launch-on-startup and adds
an autostart entry for the desktop app, so the till opens fullscreen at
login while the desktop stays underneath — Settings → Display → "Exit to
OS window" (PIN-gated) hands the screen back. Opt out before installing
with `sudo mkdir -p /etc/unitill && sudo touch
/etc/unitill/no-desktop-kiosk-overlay` (the directory does not exist yet on
a machine that has never had the till installed). Upgrades never
auto-convert an existing install either way — run
`sudo /usr/lib/unitill/unitill-kiosk-setup` yourself if you want the
dedicated (no-desktop) kiosk on a box that didn't get it at install time.

**Windows**: download the `windows_amd64.zip`, extract anywhere,
double-click `run-unitill.bat`.

**macOS** (Apple Silicon): download `unitill-pos-<version>-macOS-arm64.dmg`,
open it and drag Universal Till to Applications. The `.dmg` is attached
shortly after the release is published. Portable alternative: the macOS
`.tar.gz`, extracted, then double-click `run-unitill.command` — it is not
signed, so if macOS blocks it, use System Settings → Privacy & Security →
**Open Anyway**.

**Manual Linux**: download the `.tar.gz`, extract, and run
`./unitill-pos` from inside the extracted folder (it needs the bundled
`web/` directory next to it).

All downloads: https://github.com/universaltill/universal-till/releases —
then open http://localhost:8080; the first-boot wizard sets language,
currency and the admin PIN, then opens the Import page, where you import
your products from a file, load sample data to try the till, or skip.

Already have products? The Import page's **Import item photos by SKU** card adds photos in bulk
(CSV of `sku` + image path/`https` URL, and/or a ZIP of `<SKU>.jpg` files; preview first, existing
items only, main till only; see `internal/photoimport`).

### Option 2: Build from Source

```bash
# Clone the repository
git clone https://github.com/universaltill/universal-till.git
cd universal-till

# Build
make build

# Run
make run          # or: ./bin/unitill-pos
```

Open http://localhost:8080

**Till settings registry.** `internal/data/agent_settings.go` is the one typed
list of till settings (type, bounds, risk tier, stored spelling, whether the
cloud may write it). The cloud's `set_till_setting` whitelist and the
heartbeat report derive from it, and `docs/till-settings-registry.json` is
generated from it for ut-cloud: after changing an entry run
`make gen-settings-registry` and commit the result (a test fails when stale).
A new Settings card needs an entry with a tier.

### Option 3: Docker

```bash
# Clone the repository
git clone https://github.com/universaltill/universal-till.git
cd universal-till

# Configure environment (docker-compose.edge.yml reads pos.env.dev)
cp pos.env.example pos.env.dev
# Edit pos.env.dev with your settings

# Run with Docker Compose
docker compose -f docker-compose.edge.yml up --build
```

Open http://localhost:8080. Your browser reaches the container through
Docker's bridge, not loopback, so the compose file sets
`UT_UI_ALLOW_CIDRS=172.16.0.0/12` (see "Who can open the till UI" below).

### Option 4: Development Mode (with the marketplace)

For development and testing with plugin-marketplace features:

```bash
# Start the POS with the dev environment
./scripts/dev.sh
# Or manually:
# set -a; source <(grep -v '^#' pos.env.dev | grep -v '^$'); set +a
# make build && ./bin/unitill-pos
```

`./scripts/dev.sh` loads `pos.env.dev`, which points at the **deployed dev
marketplace** in the homelab cluster
(`https://cloud.home.taskrunnertech.co.uk/api`). It runs with auth disabled,
so **no API key is required** — you can browse the plugin
store and one-click install the FAQ plugin out of the box. `pos.env.dev` also
carries the marketplace's Ed25519 signing public key, which the POS uses to verify
plugin signatures before installing.

To point at a different marketplace, change `UT_MARKETPLACE_ENDPOINT_URL` (the URL
must include `/api`) and `UT_MARKETPLACE_PUBLIC_KEY` in `pos.env.dev`.

**Release builds compile the marketplace signing key in** (ADR-0158):
`-ldflags "-X github.com/universaltill/universal-till/internal/buildinfo.MarketplacePublicKey=<hex>"`,
resolved in CI by `scripts/ci/resolve-marketplace-key.sh` from the
`UT_MARKETPLACE_PUBLIC_KEY` repository variable (cross-checked against the live
key). A compiled key is the only key the till trusts — `UT_MARKETPLACE_PUBLIC_KEY`
and a fetched key are ignored. A source build has no compiled key and uses the
env var or the lazily fetched key; with no key at all it refuses every plugin.
Unsigned plugins (sideloading your own builds) need a `go build -tags devplugins`
till; no setting turns that on in a normal build.

**Release builds can also compile the release-signing keys in** (ADR-0178):
`-X …/internal/buildinfo.ReleasePublicKeys=<hex>[,<hex>]`, resolved from the
`UT_RELEASE_PUBLIC_KEYS` repository variable by
`scripts/ci/resolve-release-keys.sh`. With keys compiled in, the self-updater
installs a release only if its `checksums.txt.sig` verifies; with none (source
builds, or release signing not yet armed) it checks SHA-256 only. See
`RELEASING.md`.

**Release assets also carry build provenance** (ADR-0181): a signed record of
which commit and workflow built each file, checked with
`gh attestation verify --repo universaltill/universal-till`. It does not prove
the commit is safe. The command and the limits are in `RELEASING.md`
("Build provenance").

---

## ⚙️ Configuration

Universal Till uses a single configuration file: `pos.env`

**On first installation**, create your configuration:

```bash
# Copy the example template
cp pos.env.example pos.env

# Edit with your settings
nano pos.env
```

**Configuration options:**

```bash
# Server configuration
UT_LISTEN_ADDR=:8080                  # Port to listen on. If this is already
                                       # taken (e.g. a second instance racing
                                       # this one at boot), the till still
                                       # starts on the next free port — but if
                                       # the configured host was a wildcard
                                       # (":8080" included), the fallback binds
                                       # loopback-only (127.0.0.1) instead of
                                       # repeating the wildcard, so a degraded
                                       # instance is never LAN-reachable
                                       # (ut-docs#1169). Self-order kiosk
                                       # clients and till-to-till pairing need
                                       # the till on its real, non-fallback
                                       # address to work.
UT_DEFAULT_LOCALE=en                  # Default language

# Database
UT_STORE=sqlite                        # Database type (sqlite recommended)

# Business settings
UT_CURRENCY=USD                        # Currency code (USD, GBP, EUR, etc.)
UT_TAX_INCLUSIVE=true                  # Tax included in prices?
UT_TAX_RATE=20                         # Default tax rate percentage (fractional ok, e.g. 8.1)

# Marketplace integration (cloud plugin store). The endpoint must include /api.
UT_MARKETPLACE_ENDPOINT_URL=https://cloud.home.taskrunnertech.co.uk/api  # Dev marketplace
UT_MARKETPLACE_PUBLIC_KEY=             # Ed25519 signing key (hex); source builds only — ignored when the key is compiled in (ADR-0158)
UT_MARKETPLACE_CLIENT_ID=              # Doubles as merchant_id on the install path
UT_MARKETPLACE_STORE_ID=               # Store identifier for entitlement/install
UT_MARKETPLACE_DEVICE_ID=              # Device identifier (defaults to hostname)
UT_MARKETPLACE_API_VERSION=1.0.0       # Marketplace API version
UT_DEV_MODE=false                      # Enable developer mode features
UT_HOST_ID=                            # Own host id (unique per machine, set on the original first), or "off"; a data folder copied to other hardware jumps receipt numbers (ut-docs#6907)
UT_MARKETPLACE_DEV_OVERRIDE_URL=       # Local marketplace override (dev mode only)

# Optional
UT_SAMPLES_DIR=/path/to/images        # Sample product images

# Update check
UT_UPDATE_CHECK=1                     # 0 = never ask GitHub for new versions (air-gapped tills)
UT_UPDATE_RELEASES_URL=               # Empty = the build's buildinfo.ReleasesBaseURL
                                       # (the public GitHub Releases API in an
                                       # unstamped build). Set to a
                                       # mirror of releases/latest (air-gapped shops,
                                       # e2e) — its host may also serve the release's
                                       # release-notes.json (ut-docs#3940). Only where the
                                       # till learns about a release; the update download
                                       # always comes from the build's
                                       # buildinfo.ReleasesBaseURL (default: our GitHub),
                                       # which this variable never changes.

# Logging (ut-docs#2720)
UT_LOG_LEVEL=info                     # debug | info | warn | error
UT_LOG_FILE=                          # Empty = on for Windows/macOS/Linux, off on
                                       # Android/iOS: a rotating, redacted log at
                                       # <data dir>/logs/till.log (5 files x 5 MB;
                                       # e.g. %LOCALAPPDATA%\UniversalTill\logs on
                                       # Windows). The desktop app's own messages
                                       # go to desktop.log beside it. 0 = off,
                                       # 1 = force on, or a file path to relocate.
                                       # The first "startup:" line names version,
                                       # data dir, pos.env used, cloud host and
                                       # enrolment state.

# Camera item identification and "Ask your till" come from the AI Assistant
# plugin (Marketplace, version 2.0 or later) — configured on its settings
# page, run inside the plugin; there is no env override for them.
# Background removal for item/category/variant photos is built in: the photo
# pickers offer "Remove background" to managers out of the box, run on the
# device by the vendored u2netp model (web/public/vendor/bg-removal/,
# ut-docs#4137, ADR-0154). Optionally point it at the shop's own rembg server
# (`rembg s`) instead (ut-docs#3127). Nothing (or nothing valid) configured =
# the built-in engine; checkout never depends on either.
UT_AI_IMAGE_ENDPOINT=                  # rembg base URL, e.g. http://192.168.1.20:7000; empty = built-in
UT_AI_IMAGE_MODEL=birefnet-general-lite # Only birefnet-general-lite (MIT) or u2netp (Apache-2.0); anything else = built-in
UT_AI_IMAGE_PROVIDER=                  # Defaults to self_hosted when an endpoint is set; any other value = built-in
# Shops don't use these env vars: the AI Assistant plugin's image_provider /
# image_endpoint / image_model settings take priority when the plugin is
# active and sets an endpoint. Env = developer override.
```

### Public demo mode (not for shops)

`UT_DEMO` and `UT_DEMO_TOKEN` exist only for the public "try the till" demo
(ADR-0113 in ut-docs). Never put them in `pos.env`: a packaging test fails if
any shipped packaging mentions `UT_DEMO`, and setting it on a real till only
stops the till from starting.

- `UT_DEMO` (bool, read once by `internal/config`; an unparseable value
  refuses to start) and `UT_DEMO_TOKEN` (the per-till secret). No other Go
  code may read them (`scripts/ci/guard-demo-env.sh`).
- **Start gate** (after the database opens and migrates, before serving).
  Demo mode starts only when all four hold: `UT_DEMO` true, a non-empty
  `UT_DEMO_TOKEN`, a regular file `demo` in the data directory, and the
  `demo_instance` flag in the database (migration 046, written only when a
  demo template is built). If any is missing, the till refuses to start and
  names what is missing. If `UT_DEMO` is off and the database has the flag,
  the till also refuses to start. With `UT_DEMO` off and no flag, which is
  every real till, nothing changes.
- **In demo mode** every request must carry `X-UT-Demo-Token` equal to
  `UT_DEMO_TOKEN`. Its route must be on the demo allow-list and not on the
  always-denied list (`internal/pages/demo_mode.go`; all methods; an
  unknown route is refused). Its body is capped at 64 KiB, and a multipart
  upload that carries a file is refused. A refused request gets a localised
  "Not available in the demo." with status 403. The till binds exactly
  `UT_LISTEN_ADDR` (no fallback port) and never opens a browser.

### LAN discovery (developers and testing)

`UT_LAN_DISCOVERY` (bool, default on; an unparseable value counts as on, so a
typo never silences a production till) controls mDNS on the local network.
Off, the till neither advertises itself nor browses for other tills or network
printers. The e2e and docs-shots harness sets it to `0` so throwaway tills
neither show up on a real till's LAN nor display one in manual screenshots
(ut-docs#3814).

The same harness also sets `UT_UPDATE_CHECK=0` (except the incoming-release-notes
till, which polls a local fake releases API), so a new GitHub release never shows
"Update now" mid-run or in screenshots (ut-docs#5237).

### Who can open the till UI (ADR-0157)

The till listens on every interface (`UT_LISTEN_ADDR`, default `:8080`),
because paired tills sync over the LAN. But only the till's own machine can
open the UI: loopback, or one of its own interface addresses. A caller
anywhere else on the network reaches only `/api/sync/*` (till-to-till, each
route authenticated in its handler), `/healthz`, and, until they move to the
cloud, the order-tracking pages (`/o/*` and the
static files they load). Everything else, the PIN screen included, answers
`403 Forbidden` before auth runs (ut-docs#4261). Only the TCP peer address
counts; forwarded-for headers are ignored.
The boot-failure recovery screen and its retry button sit behind the same
guard, also in demo mode (ut-docs#4268).

`UT_UI_ALLOW_CIDRS` (comma-separated CIDRs or IPs, default empty) adds
networks whose browsers may open the UI too: the Docker host bridge (the
compose files set `172.16.0.0/12`) or a dev laptop. An invalid entry, or one
wider than `/8`, drops the whole list and logs an error: never wider, only
stricter. The public demo (`UT_DEMO`) runs without the guard. To reach a
headless till from your computer, tunnel over SSH
(`ssh -L 8080:localhost:8080 <user>@<till>`) and open http://localhost:8080.

- Docker falls back to `192.168.0.0/16` pools when its default ones run out,
  and rootless Docker/Podman show the host as `10.0.2.x`: still getting 403?
  Add your bridge gateway's network.
- Never put a reverse proxy in front of the till on the same machine. Every
  caller would then arrive from loopback and the guard would let all of them
  through (forwarded headers are deliberately ignored).
- The till's own interface addresses are re-read at most every 30 s, so
  after a DHCP move a browser on the till that uses its LAN address can see
  403 for up to 30 s. `localhost` is never affected.

### Report-only Content-Security-Policy (developers and testing)

`UT_CSP_REPORT_ONLY` (bool, default off; an unparseable value counts as off)
inventories what a Content-Security-Policy would break before any is enforced
(ut-docs#2913, slice 1). Off, nothing changes: no header and no route.

- On, every response carries
  `Content-Security-Policy-Report-Only: default-src 'self'; script-src 'self' 'report-sample'; object-src 'none'; base-uri 'none'; frame-ancestors 'self'; report-uri /csp-report`.
  The browser blocks nothing; it only reports. Plugin pages keep their own
  enforced policy as well.
- `POST /csp-report` collects the reports (`application/csp-report` and
  `application/reports+json`; body capped at 64 KiB). It needs no session,
  because the login and setup pages report too. Each field is cleaned and
  capped, and the query string is dropped from every URL. Up to 1,000 unique
  violations are kept in memory until the till restarts. Each new one is
  logged once at INFO with a `csp-report:` prefix (INFO, so it never floods the Problems ring).
- `GET /csp-report` (behind the session) returns the deduplicated inventory
  as `{ "data": [ { effective_directive, blocked_uri, document_path,
  source_file, line, sample, count } ], "error": null }`.
- The e2e `csp` project (`e2e/run-till-csp.sh`,
  `e2e/tests/csp-report-only-2913.spec.ts`) visits the main pages with the
  flag on and attaches that inventory. Later slices move inline scripts,
  styles and `eval` users out, then switch to an enforced policy.

### System Settings

Access `/settings` in the web interface to configure:
- Currency and region
- Tax rules
- Store information
- Employee permissions
- Hardware devices

## 🏎️ Performance checks
- Target hardware: Raspberry Pi 4 (8GB) or equivalent mini PC.
- Run sale + micro-interaction checks: `go test ./internal/pos -run "(TestSalePerformanceThresholds|TestMicroInteractionLatency)"`
- Optional deep benchmark: `go test -bench=BenchmarkCompleteSale -benchtime=10x ./internal/pos`
- Override thresholds if your runner differs: `UT_BENCHMARK_SALE_WARN_MS`, `UT_BENCHMARK_SALE_FAIL_MS`, `UT_BENCHMARK_INTERACT_WARN_MS`, `UT_BENCHMARK_INTERACT_FAIL_MS`.
- See `docs/performance.md` for full thresholds, hardware assumptions, and offline smoke instructions.

---

## 🔌 Plugin Development

Want to extend Universal Till? Plugins run **in-process as WASM modules**
(via [wazero](https://wazero.io), no cgo) — write the logic in Go
(`GOOS=wasip1 GOARCH=wasm`), Rust, TinyGo, or anything else that compiles to
WASM. Go plugins build on the guest SDK in [`sdk/plugin`](sdk/plugin/README.md)
(event loop, a typed wrapper for every host function, a fake host for native
`go test`). One architecture-independent `.wasm` artifact per plugin, Ed25519-signed
and capability-gated (a module gets nothing until the manifest grants it).
Asset-only plugins (themes, language packs, layouts) use `runtime: "none"` instead —
no code, just files. Hardware/device plugins needing raw OS access (USB,
serial) run as a supervised process (`runtime: "go"`), the minority case.
A manifest that omits `runtime` gets the WASM sandbox, never a process. Each
WASM instance is capped at 64 MiB of memory, and `http_request` checks the
resolved IP at connect time: `net:*` reaches public addresses only, a LAN
target needs its exact `net:<host>` grant **and** `http:lan`, loopback needs
`net:localhost` (or a loopback IP literal), and the till's own port is never
reachable (redirects included; ADR-0121 §3, ut-docs#3794). `tcp_open` keeps the exact-grant rule, without `http:lan`:
`tcp:*` reaches public addresses only, a LAN or loopback device needs its
exact `tcp:<host>:<port>` grant. For a target an admin configures after
install, a manifest declares `net:@setting:<urlKey>` (plus `http:lan` if that
address may be on the shop network) or `tcp:@setting:<hostKey>:<portKey>`:
the address currently saved in those settings counts as the exact grant
(ut-docs#2899). Cloud-metadata addresses
(`169.254.169.254`, `fd00:ec2::254`, in any mapped form) are never reachable,
whatever the grant. With `http:lan` a plugin may use plain `http` to a host it
holds an exact grant for, or to the host of one of its own `"type": "endpoint"`
settings — only on a LAN address; `http:stream` adds the handle-based
`http_open`/`http_write`/`http_status`/`http_read`/`http_close` for streamed
bodies up to the manifest's `limits.http_body_mb` (ADR-0121, ut-docs#3156).
A plugin reads core data only through `view_query` on a named, versioned core
read view (`sales.by_day.v1`, `items.top.v1`, `payments.breakdown.v1`,
`stock.levels.v1`, `audit.summary.v1`, `catalog.items.v1`, `catalog.photos.v1`, `users.list.v1`,
`sales.receipts.v1`, `sales.receipts.main.v1`, `shop.context.v1`, `shop.context.v2`, `shop.registers.v1`: the shop's tills and their location, under `view:registers`, ut-docs#7467). It must list the view in its manifest's `views_used` and
hold the view's `view:<class>` grant (ADR-0121 §5, ut-docs#3158;
`catalog.items.v1`: ADR-0149 §6, ut-docs#3698; `catalog.photos.v1`, the
active items with a reference photo, newest first: ut-docs#4094; `users.list.v1` under the
`view:users` class and `sales.receipts.v1`: ADR-0149 §6, ut-docs#3976;
`sales.receipts.main.v1`, today's receipts of the main till for a replica (a replica asks
`GET /api/sync/receipts` with its sync bearer; off unless the shop setting
`sync.receipts_to_replicas` is on): ut-docs#3707;
`shop.context.v1` — shop and till name, currency code and decimals, default
locale — under `view:sales`: ut-docs#4034; the same row as `shop.context.v2`
under the narrower, non-sensitive `view:shop`, so a price-only plugin needs no
sales grant: ut-docs#4045).
`blob:own` gives a plugin its own file store under
`data/plugin-data/<id>/blobs` (`blob_put_open`/`blob_write`/`blob_commit`,
`blob_get_open`/`blob_read`, `blob_delete`, `blob_list`): flat names only,
atomic commits, and a quota of the manifest's `limits.storage_mb`
(ADR-0121 §6, ut-docs#3870).
With `view:inventory`, `item_image_open`/`item_image_read` read an item's
camera-identify reference photo (`ai_ref`, `thumb` or `ref`) as the same
≤ 160 px JPEG reference image — never a path or the original
file (ADR-0121 R1, ut-docs#4005).
A plugin has no background threads: with `schedule` granted, the till sends
each of its manifest `schedules` events to it every `every_s` (at least 30 s)
plus a random 0–`jitter_s` s. A tick is skipped while the previous one still
runs, waits out a burst of completed sales, and never takes the slot reserved
for sales (ADR-0121 §8, ut-docs#3161).

**See [PLUGIN_GUIDELINES.md](docs/plugin_guidelines.md) for complete documentation.**

### Plugin Store

Submit your plugins to the marketplace:
- Free hosting and distribution
- Ed25519 signature verification before install
- Build free or paid plugins

### Available Plugins

Every plugin below is free, open source, and downloadable directly —
no account, no marketplace, no payment required, ever. The in-app
marketplace is a one-click convenience layer on top of these same
public releases, nothing more (see
[ADR-0027](https://github.com/universaltill/ut-docs/blob/main/adr/0027-plugin-availability-independent-of-payment.md)).
Also browsable at [universaltill.com/plugins](https://www.universaltill.com/plugins).

Each "Download" link always points at the current latest release —
GitHub's own `/releases/latest/download/` mechanism, no automation to
keep it updated.

| Plugin | Type | Repo | Download |
|---|---|---|---|
| SumUp Card Payments | payment | [ut-plugin-payment-sumup](https://github.com/universaltill/ut-plugin-payment-sumup) | [latest](https://github.com/universaltill/ut-plugin-payment-sumup/releases/latest/download/latest.tar.gz) |
| Stripe Card Payments | payment | [ut-plugin-payment-stripe](https://github.com/universaltill/ut-plugin-payment-stripe) | [latest](https://github.com/universaltill/ut-plugin-payment-stripe/releases/latest/download/latest.tar.gz) |
| QR Pay | payment | [ut-plugin-payment-qrpay](https://github.com/universaltill/ut-plugin-payment-qrpay) | [latest](https://github.com/universaltill/ut-plugin-payment-qrpay/releases/latest/download/latest.tar.gz) |
| Demo Card Terminal | payment | [ut-plugin-payment-demo](https://github.com/universaltill/ut-plugin-payment-demo) | [latest](https://github.com/universaltill/ut-plugin-payment-demo/releases/latest/download/latest.tar.gz) |
| AI Assistant | integration | [ut-plugin-integration-ai](https://github.com/universaltill/ut-plugin-integration-ai) | [latest](https://github.com/universaltill/ut-plugin-integration-ai/releases/latest/download/latest.tar.gz) |
| Webhook / ERP Connector | integration | [ut-plugin-integration-webhook](https://github.com/universaltill/ut-plugin-integration-webhook) | not packaged yet |
| No-Sale Button | button | [ut-plugin-button-nosale](https://github.com/universaltill/ut-plugin-button-nosale) | [latest](https://github.com/universaltill/ut-plugin-button-nosale/releases/latest/download/latest.tar.gz) |
| Screen Top Theme | theme | [ut-plugin-theme-screen-top](https://github.com/universaltill/ut-plugin-theme-screen-top) | [latest](https://github.com/universaltill/ut-plugin-theme-screen-top/releases/latest/download/latest.tar.gz) |
| Buttons Left Theme | theme | [ut-plugin-theme-buttons-left](https://github.com/universaltill/ut-plugin-theme-buttons-left) | [latest](https://github.com/universaltill/ut-plugin-theme-buttons-left/releases/latest/download/latest.tar.gz) |
| Midnight Theme | theme | [ut-plugin-theme-midnight](https://github.com/universaltill/ut-plugin-theme-midnight) | [latest](https://github.com/universaltill/ut-plugin-theme-midnight/releases/latest/download/latest.tar.gz) |
| FAQ Page | page | [ut-plugin-faq](https://github.com/universaltill/ut-plugin-faq) | [latest](https://github.com/universaltill/ut-plugin-faq/releases/latest/download/latest.tar.gz) |

---

## 🤝 Contributing

We **love** contributions! Universal Till is built by the community, for the community.

### Ways to Contribute

- 🐛 Report bugs
- 💡 Suggest features
- 📝 Improve documentation
- 🔧 Submit pull requests
- 🔌 Build plugins
- 🌍 Translate to new languages
- 💬 Help others in Discord

### Getting Started

1. Read [CONTRIBUTING.md](CONTRIBUTING.md)
2. Check [open issues](https://github.com/universaltill/universal-till/issues)
3. Join our [Discord](https://discord.gg/universaltill)
4. Fork, code, and submit a PR!

**All contributors are credited in [CONTRIBUTORS.md](CONTRIBUTORS.md) and release notes.**

---

## 🍴 Forking

Want to create a specialized version? **Go for it!**

Universal Till is MIT licensed — you can:
- Fork for specific industries (restaurants, healthcare, etc.)
- Adapt for regional requirements
- Build custom versions for your hardware
- Experiment with new features

**Just maintain the MIT license attribution.**

We'll even link to notable forks in this README! 🎉

### Notable Forks

*Submit a PR to add your fork here!*

---

## 📱 Multi-Platform

### Supported Platforms

- **Linux** (x64, ARM, ARM64) ✅
- **Windows** (x64, ARM64) ✅
- **macOS** (Apple Silicon only) ✅
- **Raspberry Pi** (3, 4, 5, Zero 2 W) ✅
- **Android** (tablets, POS terminals) ✅ — including 32-bit armv7 devices on Android 8-10 / Fire OS 7, whose app seccomp filter kills unknown syscalls; CI runs the armv7 boot under qemu against the Android 9 allow-list and in a qemu-system-arm VM with the AOSP seccomp filter that must kill the pristine-libc build (`scripts/ci/sim-armv7-seccomp.sh`, ADR-0188). Fire OS 7 hardware check pending (ut-docs#6300)
- **iOS** (iPhone, iPad; iOS/iPadOS 16 or later) 🧪 in internal testing through TestFlight; not on the App Store yet
- **Web** (any modern browser) ✅

### Tested Hardware

- Raspberry Pi 4 (4GB RAM) - Excellent
- Raspberry Pi 3 (1GB RAM) - Good
- Old Android tablets (2GB+ RAM) - Good
- Sunmi POS terminals - Excellent
- Generic Windows tablets - Excellent
- Old laptops/PCs - Excellent

### Navigation

Every page except the sale screen has one **← Back** in the shell (rail or phone top bar) that returns to the page you came from, or — with nothing to go back to — to the page's parent; it works the same in a browser, the Pi kiosk and the iOS/Android apps ([ADR-0137](https://github.com/universaltill/ut-docs/blob/main/adr/0137-shell-back-history-first-parent-fallback.md)). The full page graph, and where Back goes from each page, is in [ut-docs `reference/page-navigation-map.md`](https://github.com/universaltill/ut-docs/blob/main/reference/page-navigation-map.md).

---

## 🌍 Internationalization

Built into core (`web/locales/`), including full RTL layout:
- English (en)
- Arabic (ar) — RTL
- Persian / Farsi (fa) — RTL
- Turkish (tr)

Further languages are translated by the community in
[Weblate](https://translate.universaltill.com/engage/universal-till/) and
reach tills as signed language bundles, offered right on the setup wizard's
language step and installed on selection (German first; Spanish, Portuguese,
French, Chinese, Malay and more follow as their translations are approved).

Want to add or improve a language? Translate it in your browser at [translate.universaltill.com](https://translate.universaltill.com/engage/universal-till/); see [CONTRIBUTING.md](CONTRIBUTING.md) for the guidelines.

---

## 📊 Roadmap

_Checked against real code and the [ut-docs ADRs](https://github.com/universaltill/ut-docs/tree/main/adr) as of 2026-07-28, not just aspirational — see `docs/germany-pos-parity-backlog.md` and `docs/vertical-features-backlog.md` for the full detail behind the "not built" items below._

### Shipped
- [x] Core POS functionality, offline-first checkout (ADR-0003)
- [x] SQLite database support
- [x] Plugin system architecture — in-process WASM runtime (wazero),
      Ed25519-signed manifests, 22-type plugin taxonomy (ADR-0001, ADR-0002;
      `language` and `layout` — ADR-0088's declarative UI slot registry, a
      plugin can amend the Menu launcher, the /items section list and the
      nav rail — added since)
- [x] Plugin marketplace with one-click install (`ut-cloud`, ADR-0018) — live at [cloud.universaltill.com](https://cloud.universaltill.com)
- [x] Payment plugins: Stripe, QR Pay, demo card terminal, SumUp (reader-driven)
- [x] Language bundles translated in Weblate: German live, more rolling out (core ships en/ar/fa/tr)
- [x] Theme plugins, FAQ / help plugin
- [x] AI assistant plugin (camera item ID, "Ask your till") — runs inside the plugin (WASM, ut-docs#2851); self-hosted by default, hosted Claude or OpenAI as a shop's own-key opt-in (ADR-0085, ut-docs#1791)
- [x] Webhook connector plugin (`ut-plugin-integration-webhook`) — reference/template for real ERP connectors, not itself a finished SAP/Dynamics integration (ADR-0014)
- [x] Cloud sync service (optional, self-hostable)
- [x] Multi-till LAN sync — one primary, replicas join by QR scan (ADR-0011); tills can also auto-discover primaries over mDNS and pair directly — no code to scan or type: select a discovered primary, the manager approves from a verification-code compare, done (ADR-0033). Available both on a configured till's Tills page and on a brand-new till's first-boot "Join an existing shop" screen (ut-docs#289). The same LAN auto-discovery finds network printers for kitchen station routing (ut-docs#140)
- [x] Universal Till ID — self-hosted Zitadel (ADR-0012)
- [x] Self-order kiosk + item modifiers (ADR-0020) — **in-store, network-attached device; not the same as remote online ordering below.** Table-side QR ordering (see "Confirmed not built yet" below for what it is and isn't) reuses this same flow on a guest's own phone
- [x] Android app, live-verified (ADR-0023)
- [x] Self-serve vendor registration for the marketplace (ADR-0024)
- [x] Every plugin listed here is free, open source, and directly downloadable — see [Plugins](#available-plugins) and [ADR-0027](https://github.com/universaltill/ut-docs/blob/main/adr/0027-plugin-availability-independent-of-payment.md)
- [x] Tips — `payments.tip_amount` in the core domain model and manual entry via `/api/pos/tender`, tested end to end. Each payment also records `payments.tip_recipient` (`employee` or `business`) — whose money the tip is, captured at tender time rather than reconstructed later, since it drives different tax treatment per country. It defaults to `employee`, or to whatever an installed country-tax plugin declares ([ADR-0061](https://github.com/universaltill/ut-docs/blob/main/adr/0061-service-charge-tax-and-tip-recipient-country-policy.md)). Automatic sync of a tip the customer picks on a SumUp reader also ships, but that half is **not yet verified against a live SumUp sandbox** — see [ut-plugin-payment-sumup](https://github.com/universaltill/ut-plugin-payment-sumup)'s README "Tips" section before relying on it in production. The end-of-day (Z) report now breaks tips out by payment method, held out of Gross/Net/revenue (`EODReport.Tips`), matching the reference day-close's "tips held separately, posted to their own account" shape — no ledger-account posting/export exists in this repo (see "Confirmed not built yet" below)
- [x] Service charge — `sales.service_charge_amount`, a till-set percentage (`store.service_charge_rate_pct`) automatically added to the sale total, distinct from a discretionary tip (which never affects the total). Shown as its own receipt line when non-zero. The charge is **taxed**: its tax is apportioned across the sale's own per-line rate bands by net line value (or at a flat rate an installed country-tax plugin declares), and appears in the sale's tax total, the invoice VAT table and the `fiscal.sign.ask` breakdown ([ADR-0061](https://github.com/universaltill/ut-docs/blob/main/adr/0061-service-charge-tax-and-tip-recipient-country-policy.md)). With no country plugin installed the charge is still taxed — that is the default, not an untaxed one. A till whose `store.country` is `TR` cannot set or apply one: Turkey's Fiyat Etiketi Yönetmeliği amendment of 30 Jan 2026 bans a service-charge/table-fee/cover line on the bill outright, so the rate is refused at the settings API and forced to zero on the tender path ([ut-docs#962](https://github.com/universaltill/ut-docs/issues/962)) — the sale itself still completes normally. Additive statutory charges ([ADR-0062](https://github.com/universaltill/ut-docs/blob/main/adr/0062-additive-statutory-charges-replace-single-service-charge-slot.md)): a sale carries an ordered charge list — the till's own service charge plus any levy a country-tax plugin declares through `charge.policy.ask` (e.g. a GCC municipality/tourism tax, applied at the plugin's rate) — each taxed on its own and itemized in `sale_charges`; `sales.service_charge_amount` is their sum. The basket, the tender and the recorded sale all build the list the same way, and the Turkey ban suppresses plugin-declared levies too. No shipped plugin declares extra levies yet, and receipts/journal/invoice still show one summed service-charge line until [ut-docs#986](https://github.com/universaltill/ut-docs/issues/986)

- [x] Gift vouchers as a liability (multi-purpose) — selling a voucher is recorded at 0% VAT as an outstanding liability (`vouchers` / `voucher_transactions`), excluded from article revenue and the per-rate VAT bands; VAT arises when the voucher is spent, at the redeemed goods' own rates. Redeeming debits a tracked per-voucher balance (overspend and over-tendering both refused), voiding the issuing sale voids a still-unused voucher with it (and is refused once any part of the voucher has been spent), the day-end Z-report shows issued/redeemed counts and amounts in their own GUTSCHEINE section (voided sales excluded), and the outstanding balance is queryable per voucher (`GET /api/vouchers/{id}`). The cashier sells a voucher by tapping a **gift voucher item** — an item whose `item_type` is `gift_voucher` (migration 071, the item editor's **Type**): instead of adding goods it opens a Gift voucher popup (value prefilled from the item's price, card number focused for a hardware scanner — blank creates a 13-digit EAN-13 `99…` number — optional holder, any purchase / specific item), refuses a number already issued or already in the basket, and adds a voucher basket line (qty 1, never merged, no discounts, promotions or stock); at checkout each such line becomes an `issue_vouchers` entry on the same `/api/pos/tender` path, never a sale line, and gift voucher items never appear on the self-order kiosk ([ut-docs#4214](https://github.com/universaltill/ut-docs/issues/4214)). Redemption is in the payment panel's Split tab: choosing the built-in `voucher` method reveals a voucher-code field with a best-effort balance check (`GET /api/vouchers/{id}`), and the receipt prints every issued code — with an optional, default-off printer setting that also prints one gift slip per issued voucher after the receipt ([ut-docs#4247](https://github.com/universaltill/ut-docs/issues/4247)) ([ut-docs#1008](https://github.com/universaltill/ut-docs/issues/1008), [ut-docs#1832](https://github.com/universaltill/ut-docs/issues/1832)). Redemption also has a scan-first entry point: scanning a voucher's barcode (operator-supplied free text, `GS-` prefix convention; CODE128 recommended for printed codes, the only registered symbology that accepts alphanumeric input) at the sale screen — or any voucher number no item answers to, such as a pre-printed card or a till-generated number (#4214) — resolves it and offers its balance as a pay-grid tender option directly — no manual code entry needed — with distinct toasts for a used-up/inactive voucher and an unrecognized code, using the same cross-till/offline-first lookup `GET /api/vouchers/{id}`, so it also works on a satellite till ([ut-docs#1833](https://github.com/universaltill/ut-docs/issues/1833)). **Single-purpose vouchers** (Einzweck-Gutscheine, §3 Abs. 13-15 UStG — the good and its VAT rate are known when the voucher is sold) are the second kind, chosen with "Specific item (taxed now)" in the Gift voucher popup and taxed at the gift voucher item's own tax code: VAT is declared by the *issuing* sale at that rate (the voucher lands in `subtotal`/`tax_total` and in the Z-report's and invoice's per-rate VAT bands, never in the 0% `voucher_issue_total` liability — `vouchers.purpose` / `issue_vat_rate_bp`, migration 036), and redemption is the hand-over of the already-taxed item, not a payment: **Check balance** on such a voucher offers a separate **Redeem** tap (`POST /api/vouchers/{id}/redeem`) that drains it in one step with no further tax event, while tendering it as payment is refused on every path (local, cross-till, scan-to-tender) so the same consideration is never taxed twice ([ut-docs#1037](https://github.com/universaltill/ut-docs/issues/1037)); DATEV posting is a separate follow-up. A merchant migrating from another system can bring in the outstanding balances on physical voucher cards their customers already hold as an **opening liability** — never a sale — via **Import voucher balances** on the Gift vouchers page: preview a `code,balance,label` CSV (nothing saved until confirmed), then commit inside one transaction; a code that already exists on this till is skipped and reported, never overwritten, so re-importing the same file twice is safe. An imported voucher's `voucher_transactions` row carries no `sale_id` by construction, and the day-end Z-report's Issued count/amount excludes exactly that shape so importing never inflates the day it happens to run on ([ut-docs#1834](https://github.com/universaltill/ut-docs/issues/1834)). The manager-only **Gift vouchers** page (`/vouchers`, Menu tile) lists every voucher this till knows about, newest first (number, holder, original value, balance, status active/used up/void, purpose, created date, link to the issuing receipt), with a number/holder search and status filter, each voucher's issue/redemption history (`/vouchers/{id}`), a CSV export of the current filter (`GET /api/vouchers/export`, `code,balance,label,original_amount,status,purpose,created_at`, formula-injection-safe) that the importer reads back — refusing `single_purpose` rows so a specific-item voucher is never re-imported as a multi-purpose balance and taxed twice — and the import form itself, moved here from Settings; on an additional till a status banner says the full list is on the main till ([ut-docs#4251](https://github.com/universaltill/ut-docs/issues/4251)). A manager can **top up** an existing any-purchase voucher as a sale from its page (**Top up** → amount → **Add to sale**, `POST /vouchers/{id}/top-up`): the amount goes into the cashier's basket as a top-up line, and paying the sale credits the voucher in the sale's own transaction (a `top_up` ledger row, migration 080) as a 0% liability counted under Issued on the Z-report; the receipt shows the number, the amount added and the new balance; voiding the sale takes the credit back (refused once it has been spent); a voided or specific-item voucher can't be topped up ([ut-docs#4252](https://github.com/universaltill/ut-docs/issues/4252)) A manager can also print a voucher's gift slip again from its page (**Print voucher slip**, `POST /vouchers/{id}/print-slip`: one slip, no receipt, independent of the slip setting, audited, [ut-docs#5740](https://github.com/universaltill/ut-docs/issues/5740); with no receipt printer it opens the slip in the browser's print dialog instead, audited `via: browser`, and the browser-printed sale receipt carries the `printer.voucher_slip` slips as print-only pages, [ut-docs#6152](https://github.com/universaltill/ut-docs/issues/6152)). An additional till tops up too: it checks the voucher on the main till when the line is added (refused while the main till is unreachable or older than LAN-sync contract 1.13.0), and the main till credits it when the sale's journal arrives; a search for a full voucher number this till hasn't seen opens it from the main till; an additional till refuses to void any sale that sold or topped up a voucher (409, nothing changes — the main till already holds the value through the sales journal and never learns of a local void, [ut-docs#5133](https://github.com/universaltill/ut-docs/issues/5133)) ([ut-docs#4416](https://github.com/universaltill/ut-docs/issues/4416))
- [x] Cancellations, close attribution and annotation on the day-end (Z) report ([ut-docs#1012](https://github.com/universaltill/ut-docs/issues/1012)) — a completed sale later voided/reversed (a "Storno") now reports its own STORNOS count/total on the Z-report, separate from Refunds (a formal return processed afterward — a "Retoure"); this is not a pre-tender abandoned-basket count — the till only ever writes a `sales` row once a sale completes, so there is nothing to count before that. The report also always prints who ran the close (`EODReport.GeneratedBy`, resolved to a display name — "System" for the automatic scheduled close) and, when supplied, a validated free-text `Annotation`. The annotation field has no on-screen input yet — only the API (`POST /api/reports/eod/run`'s `annotation` form value) accepts one today
- [x] By-article-group, by-article and by-operator breakdowns on the day-end (Z) report ([ut-docs#1010](https://github.com/universaltill/ut-docs/issues/1010)) — three more single-day-only sections alongside the existing per-department/per-till ones: **BY ARTICLE GROUP** groups by an item's own *immediate* category (a subcategory reports on its own line, unlike the per-department breakdown's root-category rollup), **BY ARTICLE** is every article sold that day with no top/bottom-N limit (shown collapsed on screen since a busy day can list dozens), and **BY OPERATOR** is revenue and sale count per cashier. Operator attribution reads `sales.cashier_id` alone — a manager-override elevation recorded separately in `audit_log` never changes who a sale's revenue is attributed to. The printed `BY ARTICLE` section currently has no line cap, so a shop with hundreds of distinct daily articles gets a correspondingly long Z-report roll — a follow-up card tracks whether that should be capped or made a setting
- [x] Categories admin screen ([ut-docs#1898](https://github.com/universaltill/ut-docs/issues/1898)) — categories existed in the schema and were read in several places (the sale-screen tabs, the catalog item editor, kitchen-station routing) with no screen anywhere to create, rename, reorder or deactivate one. `/categories` (manager-only, main-till-only) now covers all four; a category still holding active items can't be deactivated — the page explains how many are in the way instead of silently reassigning them to "uncategorised" or cascading the deactivation onto them. Flat list only, no nested/tree editing
- [x] Category editor: colour, category-level modifiers and kitchen-printer routing ([ut-docs#2284](https://github.com/universaltill/ut-docs/issues/2284)) — the `/categories` dialog gains the same fixed swatch palette an item's tile colour uses (shown on the category's sale-screen tab), a multi-select of the shop's modifier groups every item in the category inherits when added to a sale (ADR-0094: resolved at read time, no per-item copy; an item skips an inherited group from its own editor's Modifiers tab without touching a group it is also attached to directly), and the category's kitchen-station routing from the category's side (the same `category_station_routes` the Kitchen stations page ticks). The item editor's Variants tab shows what the category routes to and lets the item override it (`item_station_routes`); ticket precedence stays item route > category route > default kitchen printer, pinned by a table-driven test

### In progress / partially built
- [ ] **ERP integration plugins** — the webhook connector (above) is a working *template*; real per-system connectors (`core-universaltill`/Universal Core, SAP, Dynamics/LS Central) aren't built yet (ADR-0014)
- [ ] **Payment orchestration / least-cost routing** — target markets decided (UK, UAE, Qatar, +), but which providers to route between and build-vs-buy for the multi-acquirer connections are still open (ADR-0016)
- [ ] **iOS app** — the iPhone/iPad shell builds and starts the till on simulators in CI (`ios/`, [ut-docs#3046](https://github.com/universaltill/ut-docs/issues/3046)); it is signed and distributed to internal testers through TestFlight; the App Store release and the Android-parity bridges are still to do (ADR-0023)
- [ ] **Delivery-platform integrations** (Deliveroo, Uber Eats, Just Eat) — the plugin taxonomy already has a `delivery` type and kitchen ticket printing already understands an order-type/table concept, but no actual provider plugin exists yet
- [ ] Advanced inventory management
- [ ] Multi-location support
- [ ] More payment/marketplace/accounting integrations (Square, PayPal, eBay, Amazon, QuickBooks, Xero, QuickFile)

### Confirmed not built yet (verified against the code, not guessed)
- [ ] **Tip ledger-account posting/export** — the end-of-day (Z) report now breaks tips out by payment method and holds them out of revenue (see Tips above), but nothing here posts them to their own ledger account (e.g. German SKR03/04's 1363) or exports that to accounting software — that's DATEV/fiscal-export territory, which lives in [ut-plugin-tax-de](https://github.com/universaltill/ut-plugin-tax-de), not this repo, and needs an accountant-verified spike, not guessed at
- [ ] **Per-staff sale/commission attribution** — needed for e.g. a barber shop splitting one payment's revenue across the different staff who each served that customer
- [ ] **Booking / calendar / reservation** — needed for both restaurant table bookings and appointment-based shops (barbers, salons); one underlying feature, not two
- [x] **Table-side ordering** (customer's own phone, QR-per-table) — each enabled table's row on the Tables page has a QR button ([ut-docs#815](https://github.com/universaltill/ut-docs/issues/815), reworked by [ut-docs#4338](https://github.com/universaltill/ut-docs/issues/4338)). The code opens the cloud's guest page `<cloud>/t/<table token>` ([ADR-0159](https://github.com/universaltill/ut-docs/blob/main/adr/0159-table-self-order-through-the-cloud-guest-order-directive.md)); it needs the Shop plan or above and a till connected to the cloud, and the guest's order comes back to the till as a held order on that table (it lands on the Pay-at-counter board; a guest's phone has no card terminal). The till no longer serves table ordering on the LAN: `/self-order` is the till's own screen only, so **every table QR printed before this change must be reprinted**.
- [ ] **True remote/online ordering** — doesn't exist; don't confuse it with the self-order kiosk or table-side QR ordering above
- [ ] **Order-for-collection** as its own order type (dine-in/takeaway/delivery/phone exists; collection doesn't yet)
- [ ] **Germany fiscal compliance** (TSE signing, DSFinV-K export) — [ut-plugin-tax-de](https://github.com/universaltill/ut-plugin-tax-de) contains an incomplete skeleton only; it has not been verified with a real fiskaly account, is not legally validated, and must not be used by merchants until the unresolved cloud-versus-hardware TSE decision in [ut-docs#38](https://github.com/universaltill/ut-docs/issues/38) is approved
- [x] **Dine-in vs. takeaway VAT rate switching** — every basket line carries its own dine-in/takeaway mode (ADR-0073, ut-docs#1181), set sale-level only from the cashier's side (ut-docs#2282/#2309 withdrew the earlier per-line icon control): a whole-sale two-segment control converts every line in one tap, and each line is taxed for its own mode through the installed country plugin's `tax.rate.ask` (core has no country rules). A shop setting (`Settings → Dine-in/takeaway prompt`, ut-docs#2282) picks WHEN this is asked — pinned at the top of the basket (default), deferred until the first item is added to an empty basket, deferred until Pay, or **Off** for a shop with no eat-in (ut-docs#3632: no toggle or prompt, takeaway refused, `tax.rate.ask` gets `order_type: "none"`; the setup wizard picks it for retail/service shops). A mixed sale (a resumed pre-#2282 held sale, or one synced from an older peer) is still persisted, receipted, kitchen-printed, journalled and replicated as `mixed` with each line's mode; historic uniform sales are unchanged
- [x] Setup wizard shop-type capture (ADR-0026) and opt-in eager cloud registration: the wizard's last screen asks once, unticked by default, and Settings can change the answer later (ADR-0071 — lazy registration stays the default for a shop that doesn't opt in)
- [x] Shop-type templates ([ADR-0190](https://github.com/universaltill/ut-docs/blob/main/adr/0190-shop-type-templates-are-core-embedded-declarative-data-hidden-is-demoted-never-disabled.md), [ut-docs#6332](https://github.com/universaltill/ut-docs/issues/6332)) — the shop type picked in the wizard or Settings tucks rarely-used Menu tiles and settings into **More settings** (demoted, never disabled), shows a preview before any change, and offers a 7-day **Undo**; see the help topic *Choose your shop type*

### Long-term
- [ ] Employee scheduling, customer loyalty programs
- [x] Kitchen display system — HDMI-local slice ([ut-docs#544](https://github.com/universaltill/ut-docs/issues/544)): a kitchen station can be a printer, a display, or both; a display-capable station gets a live per-station order screen at `/kitchen-display/{station_id}` (the `/orders` board scoped by the same item-over-category routing that decides tickets, same one-tap status endpoint, same 15s poll + SSE refresh) meant for a second monitor on the machine already running the till. Still to come: the LAN-paired standalone KDS device (its own pairing/auth/liveness), the cross-till proxy so a replica's screen reads the primary's board, and per-line status (today status is per order, so a split order shows on both screens and clears from both)
- [ ] Further mobile platform work (iOS App Store release, device checks and Android-parity bridges — [ut-docs#3046](https://github.com/universaltill/ut-docs/issues/3046))
- [ ] Advanced analytics and BI
- [ ] Hardware manufacturer partnerships, white-label licensing

**See [our project board](https://github.com/universaltill/universal-till/projects) for detailed progress.**

---

## 💰 Pricing

> **Proposed, not yet live.** Payment collection is not implemented in the
> product today — these plans describe what is being built. Full definitions:
> [subscription-plans.md](https://github.com/universaltill/ut-docs/blob/main/reference/subscription-plans.md).

**Core POS is free forever, unconditionally** ([ADR-0027](https://github.com/universaltill/ut-docs/blob/main/adr/0027-plugin-availability-independent-of-payment.md)).
Paid plans buy hosted infrastructure and support, never the till itself.

**Every plan includes unlimited tills in software** — including the free
one. A till running on your own counter costs us nothing, so we don't
charge for it. Most POS vendors charge a licence for every device;
ready2order is €35.90 per till, per month. Where local law separately
mandates a paid certified device (e.g. Germany's TSE), we arrange it and
disclose its cost as its own line, never hidden inside the plan price —
see [the note for German merchants](#-a-note-for-german-merchants--being-straight-with-you)
below and [ADR-0047](https://github.com/universaltill/ut-docs/blob/main/adr/0047-free-tier-excludes-mandated-third-party-costs.md).

Our rule for what's free: **if a feature costs us money to run, it's in a
subscription. If it doesn't, everyone gets it.** So everything that runs on
your own hardware — table plan, stock, kitchen routing, self-order kiosk,
staff, reports, DATEV and DSFinV-K exports — is free on every plan. What
you pay for is our infrastructure (off-site backup, cloud sync, remote
management), a third party we pay on your behalf (the managed TSE), and our
time (remote support, migration).

### What's in each plan

Five plans, one matrix. The full definition, with every feature row, is
[subscription-plans.md](https://github.com/universaltill/ut-docs/blob/main/reference/subscription-plans.md);
this is its summary.

| | **Local** | **Local Plus** | **Shop** | **Pro** | **Multi-location** |
|---|---|---|---|---|---|
| **Core POS, offline forever** | ✅ | ✅ | ✅ | ✅ | ✅ |
| **Tills (software)** | **unlimited** | **unlimited** | **unlimited** | **unlimited** | **unlimited** |
| **Locations** | 1 | 1 | 1 | 1 | 3 (+£33 / €33 each, to 10) |
| Unlimited products & transactions | ✅ | ✅ | ✅ | ✅ | ✅ |
| All free plugins | ✅ | ✅ | ✅ | ✅ | ✅ |
| AI assistant (your own key or your own server) | ✅ | ✅ | ✅ | ✅ | ✅ |
| Tills in one shop sync over the shop's network | ✅ | ✅ | ✅ | ✅ | ✅ |
| Local backup / restore | ✅ | ✅ | ✅ | ✅ | ✅ |
| Encrypted off-site cloud backup | ❌ | ✅ | ✅ | ✅ | ✅ |
| Manage from a browser (my.) | ❌ | 1 site, basic | ✅ | ✅ | ✅ |
| Cloud holds your catalogue, every till follows it | ❌ | ❌ | ✅ | ✅ | ✅ |
| Mobile tills sync with the main till over the internet | ❌ | ❌ | ❌ | ✅ | ✅ |
| **Managed fiscal device where a market requires one** (e.g. German TSE) | bring your own | bring your own | ✅ managed, +€12 per main till a month (Germany) | ✅ managed, +€12 per main till a month (Germany) | ✅ managed, +€12 per main till a month (Germany) |
| **Legally required fiscal audit export** (e.g. German DSFinV-K) | ✅ | ✅ | ✅ | ✅ | ✅ |
| Table plan, stock, kitchen routing, self-order kiosk, staff & shifts | ✅ | ✅ | ✅ | ✅ | ✅ |
| Accountant export (e.g. German DATEV) | ✅ | ✅ | ✅ | ✅ | ✅ |
| Cloud archive of receipts and reports | local only | 1 year | 2 years | legal retention: UK 7, Germany 10, elsewhere 10 years | legal retention: UK 7, Germany 10, elsewhere 10 years |
| Team members on my., besides the owner | owner only | owner only | 2 | 5 | 20 (more: talk to us) |
| Central catalog & consolidated reporting | ❌ | ❌ | ❌ | ❌ | ✅ |
| Proactive health check | ❌ | ❌ | ❌ | quarterly | quarterly + annual review |
| Migration from your old system | guides | guides | guides | ✅ done for you | ✅ done for you |
| Support | Community, support messages | Community, support messages | + live chat | + phone, business hours | + phone, weekends |
| **Remote support session** | ❌ | ❌ | next business day | same business day | on demand |

Extra location **£33 / €33 a month** (published up to 10) · **software carries no
per-till charge, ever** (a mandated device's real per-till cost, where one
exists, is a disclosed line — [ADR-0047](https://github.com/universaltill/ut-docs/blob/main/adr/0047-free-tier-excludes-mandated-third-party-costs.md)) ·
**no activation fee** · no minimum term on monthly billing · annual billing =
**2 months free**.

**More than 10 locations, a franchise, or you need an SLA, SSO or a custom
integration?** [Talk to us](mailto:hello@universaltill.com) — we'll quote.
Not because the price stops working (at 25 sites the published ladder is
still ~44% under the incumbents) but because at that point what you need
stops being what's on this page.

### Prices

Monthly, **excluding VAT**. The euro area pays the same numbers in EUR.
Annual billing is two months free (per month: Local Plus 8.33, Shop 24.17,
Pro 40.83, Multi-location 100.00).

| Market | | **Local** | **Local Plus** | **Shop** | **Pro** | **Multi-location** |
|---|---|---|---|---|---|---|
| 🇬🇧 **United Kingdom** | monthly | **£0** | **£10** | **£29** | **£49** | **£120** |
| | annual *(per month)* | £0 | £8.33 | £24.17 | £40.83 | £100.00 |
| 🇩🇪 🇦🇹 🇮🇪 🇪🇸 🇮🇹 🇫🇷 🇳🇱 **Euro area** | monthly | **€0** | **€10** | **€29** | **€49** | **€120** |
| | annual *(per month)* | €0 | €8.33 | €24.17 | €40.83 | €100.00 |

Other markets: not published yet. Extra location £33 / €33 a month
(up to 10). **Germany** adds €12 a month for each registered main till for
the managed TSE, from Shop up (its own line, see below). The canonical
numbers live in ut-docs `reference/plan-prices.md`.

### 🇩🇪 A note for German merchants — being straight with you

The till is free forever, and that is unconditional. But **German law
separately requires every till to have a TSE**, whatever POS you run, and
that costs money — roughly 54–149 €/year for a cloud TSE, or 179–249 € once
for a hardware dongle that lasts about five years.

So:

- On **Shop and up**, the managed TSE costs **€12 a month for each registered
  main till**, as its own line on the invoice, never hidden in the plan price —
  we provision it, monitor it and renew it, and you never see TSE paperwork.
- On **Local and Local Plus**, you bring your own — a dongle you buy, or your own
  cloud TSE account. Both are fully supported, first-class paths.

We would rather say this plainly than let "free forever" imply a total cost
of zero in a market where it isn't.

*(Our TSE provider bills us per till, so the managed TSE is priced per registered
main till; see [ADR-0047](https://github.com/universaltill/ut-docs/blob/main/adr/0047-free-tier-excludes-mandated-third-party-costs.md).)*

**What is never behind a paywall:** the **DSFinV-K** export a tax auditor
asks for is available on every plan, including the free one, wherever a TSE
is configured. It is a legal obligation on you under §146a AO, not a feature
we sell. The **DATEV** export is a different thing — an accounting batch for
your *Steuerberater*, which nobody mandates. It's **also free on every
plan**, because it's local code that costs us nothing to run — your
accountant should never be the reason a till doesn't work for you.

*Universal Till provides a certified TSE and the required exports. It does
not provide tax or legal advice, and your own record-keeping and reporting
obligations remain yours.*

> A small number of markets legally require a paid, third-party, certified
> component before a shop can operate an electronic till as its system of
> record — e.g. Germany's TSE (Technische Sicherheitseinrichtung) under
> KassenSichV. That component is not Universal Till software, is not
> included in the free tier or Local Plus, and its cost is unaffected by anything above:
> bring your own on Local and Local Plus, or the managed one at €12 a month per registered
> main till on Shop and up. See
> [ADR-0047](https://github.com/universaltill/ut-docs/blob/main/adr/0047-free-tier-excludes-mandated-third-party-costs.md).
> The till enforces this on a per-market basis: a shop switched to
> system-of-record mode cannot complete a real sale until its market's
> required device is configured, and a configured-but-failing device pauses
> sales unless an owner grants a time-boxed, audit-logged override — see
> [ADR-0048](https://github.com/universaltill/ut-docs/blob/main/adr/0048-german-tse-hard-gate-and-owner-override.md).

---

## 🛡️ Security

We take security seriously:

- Regular security audits
- Automatic plugin scanning
- Encrypted data transmission
- Local data encryption (optional)
- Role-based access control
- Audit logs

**Found a security issue?** Please email security@universaltill.com

**DO NOT** create a public GitHub issue for security vulnerabilities.

---

## 📄 License

Universal Till Core is licensed under the **MIT License** - see [LICENSE](LICENSE) for details.

This means you can:
- Use it commercially
- Modify it
- Distribute it
- Fork it
- Build plugins for it

No restrictions, no fees, forever.

**Cloud services are proprietary; both Universal Till and third-party vendors may offer paid/closed-source plugins too (see LICENSE's "Plugin Licensing").** What's guaranteed instead ([ADR-0027](https://github.com/universaltill/ut-docs/blob/main/adr/0027-plugin-availability-independent-of-payment.md)): core POS stays free forever, and any plugin — ours or a vendor's — that *is* published free and open source never quietly goes proprietary later. See the [Available Plugins](#available-plugins) table above for everything that's free today, and [LICENSE](LICENSE) for complete details.

---

## 🙏 Credits

Universal Till is built by an amazing community of developers, designers, and contributors from around the world.

**See [CONTRIBUTORS.md](CONTRIBUTORS.md) for the full list.**

Special thanks to:
- All our open source contributors
- The Go community
- Hardware partners
- Plugin developers
- Beta testers
- Community moderators

---

## 📞 Contact & Support

- **Website**: https://universaltill.com
- **Documentation**: https://docs.universaltill.com
- **Discord**: https://discord.gg/universaltill
- **GitHub Issues**: https://github.com/universaltill/universal-till/issues
- **Email**: hello@universaltill.com

### Community

- 💬 [Discord](https://discord.gg/universaltill) - Chat with the community
- 🐦 [Twitter](https://twitter.com/universaltill) - Latest news and updates
- 📺 [YouTube](https://youtube.com/@universaltill) - Tutorials and demos
- 📝 [Blog](https://blog.universaltill.com) - Deep dives and announcements

---

## ⭐ Star History

If Universal Till helps your business, please star the repo! It helps others discover the project.

[![Star History](https://api.star-history.com/svg?repos=universaltill/universal-till&type=Date)](https://star-history.com/#universaltill/universal-till&Date)

---

## 🚀 Join the Revolution

Tired of expensive POS systems that lock you in? Join thousands of businesses worldwide using Universal Till.

**Get Started**: [Download Now](https://github.com/universaltill/universal-till/releases/latest) | [Read Docs](https://docs.universaltill.com) | [Join Discord](https://discord.gg/universaltill)

---

<p align="center">
Made with ❤️ by the Universal Till community
</p>

<p align="center">
<a href="LICENSE">MIT License</a> •
<a href="CONTRIBUTING.md">Contributing</a> •
<a href="docs/plugin_guidelines.md">Plugin Development</a> •
<a href="https://discord.gg/universaltill">Discord</a>
</p>
