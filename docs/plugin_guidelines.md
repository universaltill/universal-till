# Universal Till Plugin Development Guidelines

**Updated 2026-07-24** — reflects the current plugin runtime (ADR-0001,
ADR-0002 in the `docs` repo: `reference/adr/`).

Welcome to Universal Till plugin development! This guide will help you build, test, and publish plugins for the Universal Till ecosystem.

Some sections below (Getting Started, Plugin Types interfaces, Publishing)
describe a CLI-tool/SDK workflow that hasn't been built yet — they're kept
as a design sketch of where plugin tooling is headed, not something you can
run today. **For the actual, working way to build a plugin right now,
skip to [Plugin Architecture](#plugin-architecture) below and copy a real
example**: `ut-plugin-payment-stripe` (wasm, payment), `ut-plugin-faq`
(none, asset-only), or `ut-plugin-integration-webhook` (wasm, integration)
— all real, shipping plugins in the marketplace today.

---

## 📋 Table of Contents

1. [Overview](#overview)
2. [Plugin Architecture](#plugin-architecture)
3. [Getting Started](#getting-started)
4. [Plugin Types](#plugin-types)
5. [Development Guide](#development-guide)
6. [Testing](#testing)
7. [Security Requirements](#security-requirements)
8. [Publishing to Plugin Store](#publishing-to-plugin-store)
9. [Monetization](#monetization)
10. [Best Practices](#best-practices)
11. [Support](#support)

---

## Overview

### What are Universal Till Plugins?

Plugins extend Universal Till's functionality without modifying the core system. They can:

- Process payments (Stripe, Square, PayPal, etc.)
- Integrate with marketplaces (eBay, Amazon, Shopify)
- Connect to delivery services (Uber Eats, DoorDash)
- Sync with accounting software (QuickBooks, Xero)
- Add industry-specific features (table management, appointments)
- Integrate with hardware (custom receipt printers, scales)
- Export data to external systems

### Plugin Runtime (ADR-0001)

Every plugin declares a `runtime` in its manifest:

- **`"wasm"`** (the default for logic plugins) — a single
  architecture-independent `.wasm` module, executed **in-process** by the
  till via [wazero](https://wazero.io) (pure Go, no cgo, no separate
  process). Write it in Go (`GOOS=wasip1 GOARCH=wasm`), Rust, TinyGo, or
  anything else that targets WASM. The module gets no capabilities by
  default — the manifest's `permissions` array (e.g. `net:api.stripe.com`,
  `pos.tender`, `storage`) is what the host grants. This is what payment,
  integration, and most other logic plugins use. Go plugins use the guest SDK
  [`sdk/plugin`](../sdk/plugin/README.md) for the event loop and every host
  call, and unit-test with its fake host.
- **`"none"`** — asset-only: content bundles, themes, language packs. No
  code runs at all; the till renders/serves the files directly.
- **`"go"`** — a separately supervised OS process. Reserved for hardware/
  device plugins that need raw USB/serial access; the minority case.

On the iPhone/iPad App Store build (`appstore` channel, Apple 2.5.2) the
Plugin Store lists only the asset types (`theme`, `language`; `layout` stays hidden);
code listings are hidden, and opening one by URL gives a 404. The list uses
the same type gate as the Download action (`plugins.RefuseCodeCanonicalType`),
so the two cannot disagree. Other channels list everything (ut-docs#3433).

All three talk to the rest of the system the same way once loaded: through
event hooks declared in the manifest (see below), not a direct function-call
API.

---

## Plugin Architecture

### Plugin Structure

```
my-plugin/
├── manifest.json          # Plugin metadata
├── plugin.go             # Main plugin code (or main.py, main.js)
├── config.schema.json    # Configuration schema
├── README.md             # Documentation
├── LICENSE               # Your license choice
├── icon.png              # 512x512 icon
├── screenshots/          # Screenshots for store listing
│   ├── screenshot1.png
│   └── screenshot2.png
└── tests/                # Unit tests
    └── plugin_test.go
```

### Manifest File (manifest.json)

This is the real, current schema — trimmed from the shipping
`ut-plugin-payment-stripe` manifest:

```json
{
  "id": "com.example.stripe",
  "name": "Stripe Card Payments",
  "version": "1.2.0",
  "description": "Take card payments through Stripe...",
  "author": "Your Name",
  "website": "https://example.com",
  "canonical_type": "payment",
  "runtime": "wasm",
  "device_arch": "any",
  "min_pos_version": "0.45.0",
  "permissions": [
    "pos.tender",
    "events:receive",
    "net:api.stripe.com",
    "storage"
  ],
  "locales": ["en-US"],
  "entries": [
    {
      "type": "payment",
      "key": "stripe",
      "label": "Card (Stripe)",
      "sort_order": 4,
      "trigger_event": "payment.stripe.requested"
    }
  ],
  "settings": [
    { "key": "stripe_secret_key", "default_value": "", "scope": "global" }
  ],
  "entrypoint": "./bin/plugin.wasm",
  "hooks": [
    { "event": "payment.stripe.requested", "action": "stripe.settled" }
  ]
}
```

`canonical_type` is one of the 20 fixed types in the plugin taxonomy
(ADR-0002) — payment, page, theme, integration, etc. `entries` control
where the plugin shows up in the UI; `hooks` wire manifest-declared events
to the plugin's exported functions (for `runtime: "wasm"`) — there is no
`modes.local`/`modes.cloud` split and no separate `pricing` block in the
manifest itself.

---

## Getting Started

### 1. Install Plugin SDK

```bash
# For Go
go get github.com/universaltill/universal-till/sdk/plugin@latest

# For Python
pip install universaltill-plugin-sdk

# For JavaScript
npm install @universaltill/plugin-sdk
```

### 2. Create Plugin Scaffold

```bash
# Using CLI tool
ut-plugin-cli create my-awesome-plugin

# Or manually
mkdir my-awesome-plugin
cd my-awesome-plugin
```

### 3. Implement Plugin Interface

**Go Example:**

```go
package main

import (
    "github.com/universaltill/plugin-sdk/go/plugin" // private-repo-link:allow stale example path, rewrite tracked in ut-docs#7931
)

type MyPlugin struct {
    config plugin.Config
}

// Initialize is called when plugin loads
func (p *MyPlugin) Initialize(config plugin.Config) error {
    p.config = config
    // Setup connections, load config, etc.
    return nil
}

// Metadata returns plugin information
func (p *MyPlugin) Metadata() plugin.Metadata {
    return plugin.Metadata{
        ID:          "com.example.myplugin",
        Name:        "My Awesome Plugin",
        Version:     "1.0.0",
        Description: "Does awesome things",
    }
}

// HandleTransaction processes a transaction
func (p *MyPlugin) HandleTransaction(tx plugin.Transaction) (*plugin.TransactionResult, error) {
    // Your transaction logic here
    
    result := &plugin.TransactionResult{
        Success:       true,
        TransactionID: "tx_12345",
        Message:       "Payment successful",
    }
    
    return result, nil
}

// HandleRefund processes a refund
func (p *MyPlugin) HandleRefund(refund plugin.Refund) (*plugin.RefundResult, error) {
    // Your refund logic here
    return &plugin.RefundResult{Success: true}, nil
}

// Cleanup is called when plugin unloads
func (p *MyPlugin) Cleanup() error {
    // Close connections, save state, etc.
    return nil
}

func main() {
    plugin.Serve(&MyPlugin{})
}
```

**Python Example:**

```python
from universaltill_plugin_sdk import Plugin, Transaction, TransactionResult

class MyPlugin(Plugin):
    def initialize(self, config):
        self.config = config
        # Setup your plugin
        
    def handle_transaction(self, transaction: Transaction) -> TransactionResult:
        # Process transaction
        return TransactionResult(
            success=True,
            transaction_id="tx_12345",
            message="Payment successful"
        )
    
    def cleanup(self):
        # Cleanup resources
        pass

if __name__ == "__main__":
    MyPlugin().serve()
```

### 4. Test Locally

```bash
# Build your plugin
go build -o my-plugin

# Run Universal Till in development mode
UT_DEV_MODE=true ./universal-till

# Install your plugin locally
ut-plugin-cli install ./my-plugin
```

---

## Plugin Types

### 1. Payment Plugins

Process payments through external payment processors.

**Interface:**
```go
type PaymentPlugin interface {
    ProcessPayment(payment Payment) (*PaymentResult, error)
    Refund(refundRequest RefundRequest) (*RefundResult, error)
    Void(transactionID string) error
    GetStatus(transactionID string) (*PaymentStatus, error)
}
```

**Examples:**
- Stripe Terminal
- Square Reader
- PayPal Here
- SumUp
- Regional payment processors

**`decline_code` values the till understands.** When `payment.<method>.authorize`
refuses (exit 2), print `{"decline_code": "<code>"}` so the cashier sees a
specific message instead of the generic "Payment declined". The code is only
compared, never shown, and plugin text never reaches the cashier. Codes are
provider-neutral; an unknown or absent code gives the generic decline. Every
decline is definitive: nothing was charged, the basket is kept.

| `decline_code` | Cashier sees (en) |
|---|---|
| `no_reader` | No card reader is set up on this till. Nothing was charged. Choose another payment method, or ask a manager to set up a card reader. |
| `reader_offline` | The card reader is not connected. Nothing was charged. Check that it is on and online, or choose another payment method. |
| `reader_busy` | The card reader is busy with another payment. Nothing was charged. Wait a moment and try again. |
| `auth_failed` | The card payment service refused this till's connection. Nothing was charged. Choose another payment method, or ask a manager to check the card payment settings. |
| `cancelled` | Payment cancelled on the card machine. Nothing was charged. The sale is still open. |
| `card_declined`, `insufficient_funds`, `expired_card`, `pin_required` | Card declined. Nothing was charged. Try another card or choose another payment method. (One text: the cashier is never told why a card was refused.) |
| `reader_timeout` | The card machine waited too long and stopped the payment. Nothing was charged. Tap Pay to try again. |
| `payment_failed` | The payment did not go through on the card machine. Try again or choose another payment method. (Use it only for a FINAL failure the provider reported; the text does not promise that nothing was charged.) |

**How long authorize may run.** The till stops `payment.<method>.authorize`
after 30 s. A provider whose customer needs longer on the card machine (a tip
screen, a PIN, finding the card) declares it on its payment entry:
`"config": {"authorize_wait_seconds": 165}`. The till bounds the value (30 s
to 300 s), gives that entry's authorize call this deadline, and sends the
bounded value back in the payload as `authorize_wait_seconds`, so the plugin
can stop in time: follow the payment until a final answer, near the end ask
the provider to cancel and keep reading, and print `reader_timeout` only when
the provider confirmed nothing was charged. A till older than v0.45.1 sends no
value and stops the call at 30 s.

The shop also has a say (ut-docs#8740): **Settings → Payments → Wait for the
customer on the card machine**, 2, 3 or 4 minutes (setting
`payments.card_wait_minutes`, default 4). The till turns the minutes into a
deadline by adding 45 s for the plugin's closing work (165 s, 225 s or 285 s)
and gives the call the smaller of that and the value the entry declares. So
declare the longest wait your plugin can handle (285 s lets the shop use all
three choices), never read the setting yourself, and always plan by the
`authorize_wait_seconds` of the payload: it is the deadline of that one call,
read once, and does not change while the call runs. Spend the last 45 s on the
cancel request and on reading its result; the customer gets the rest. An entry
that declares no wait is not affected by the setting. While the call runs the cashier sees the
waiting panel with Cancel (`payment.<method>.cancel`).

**Cancel a payment of today instead of refunding it** (ut-docs#8965). A
payment entry with `"config": {"same_day_void": true}` gets `"void": true` on
`payment.<method>.refund` when a sale of the current business day is refunded in
full: cancel that payment as a whole. If that is not possible, send nothing else,
and print `void_not_possible` only when no money moved; the till then offers
a refund to the card as a separate step.

`outcome_unknown` is different: it means the card may have been charged and
locks the till on that tender until it settles. Never print it for a refusal.

**Say what happened later: `payment.<method>.status`** (ut-docs#6577). Declare the
hook and the till asks it instead of charging again: after an unclear authorize,
before a locked sale is paid again, after a restart, and when a manager taps
**Ask the provider**. Read only. Request `{"op":"status","kind":"authorize",
"authorize_request_id","method","amount","currency","reader_id"}`; answer, exit 0:
`{"outcome":"approved","amount":<the same amount>,"transaction_ref","tip_amount"}`,
or outcome `declined`, `cancelled`, `not_found`, `pending`. Say `declined` or `cancelled`
only when the provider confirmed it; everything you cannot confirm is `pending`.
A `decline_code` that does not say how the payment ended (`payment_failed`,
`reader_timeout`, a word the till does not know) counts as `pending`, unless the
answer also has `"not_charged":true`. A non-zero exit is `pending` too: answer also
when a setting of yours is off.
`amount` and `tip` are what the authorize carried; `tip_amount` is only what the
customer added on the machine. The till also asks every 3 s while authorize runs;
`pending` may then carry `"progress"`: `not_on_machine` (the till shows "Check the
card machine"), `on_machine` or `cancelling`. That look must answer within 4 s and
may never start, change or cancel the payment.

### 2. Marketplace Plugins

Sync products and orders with online marketplaces.

**Interface:**
```go
type MarketplacePlugin interface {
    SyncInventory(products []Product) error
    PublishProduct(product Product) (*PublishedProduct, error)
    FetchOrders() ([]Order, error)
    UpdateOrderStatus(orderID string, status OrderStatus) error
}
```

**Examples:**
- eBay integration
- Amazon Seller Central
- Shopify sync
- Etsy integration

### 3. Delivery Plugins

Integrate with food delivery and logistics services.

**Interface:**
```go
type DeliveryPlugin interface {
    CreateDelivery(order Order) (*Delivery, error)
    TrackDelivery(deliveryID string) (*DeliveryStatus, error)
    CancelDelivery(deliveryID string) error
}
```

**Examples:**
- Uber Eats
- DoorDash
- Deliveroo
- Local delivery services

### 4. Accounting Plugins

Export financial data to accounting systems.

**Interface:**
```go
type AccountingPlugin interface {
    SyncTransactions(transactions []Transaction) error
    SyncInventory(products []Product) error
    GenerateReport(reportType string, dateRange DateRange) (*Report, error)
}
```

**Examples:**
- QuickBooks
- Xero
- Wave Accounting
- Sage

### 5. Hardware Plugins

Interface with specialized hardware.

**Interface:**
```go
type HardwarePlugin interface {
    Initialize(deviceConfig DeviceConfig) error
    SendCommand(command HardwareCommand) error
    ReadData() ([]byte, error)
}
```

**Examples:**
- Custom receipt printers
- Digital scales
- Customer displays
- Barcode scanners

### 6. Analytics Plugins

Provide business intelligence and reporting.

**Interface:**
```go
type AnalyticsPlugin interface {
    TrackEvent(event Event) error
    GenerateDashboard(config DashboardConfig) (*Dashboard, error)
    GetInsights(dateRange DateRange) ([]Insight, error)
}
```

---

## Development Guide

### Configuration Management

Plugins receive configuration through the config object:

```go
func (p *MyPlugin) Initialize(config plugin.Config) error {
    // Get configuration values
    apiKey := config.GetString("api_key")
    environment := config.GetString("environment", "production") // with default
    timeout := config.GetInt("timeout", 30)
    
    // Validate required config
    if apiKey == "" {
        return errors.New("api_key is required")
    }
    
    return nil
}
```

### Configuration Schema

Define your configuration in `config.schema.json`:

```json
{
  "$schema": "http://json-schema.org/draft-07/schema#",
  "type": "object",
  "properties": {
    "api_key": {
      "type": "string",
      "title": "API Key",
      "description": "Your Stripe API key",
      "secret": true,
      "required": true
    },
    "environment": {
      "type": "string",
      "title": "Environment",
      "enum": ["test", "production"],
      "default": "test"
    },
    "auto_capture": {
      "type": "boolean",
      "title": "Auto Capture Payments",
      "default": true
    }
  }
}
```

### Error Handling

Always provide meaningful error messages:

```go
func (p *MyPlugin) ProcessPayment(payment Payment) (*PaymentResult, error) {
    resp, err := p.client.Charge(payment.Amount)
    if err != nil {
        // Return user-friendly error
        return nil, fmt.Errorf("payment failed: %w", err)
    }
    
    if resp.Status == "declined" {
        return &PaymentResult{
            Success: false,
            Error:   "Card declined - insufficient funds",
            Code:    "CARD_DECLINED",
        }, nil
    }
    
    return &PaymentResult{Success: true, TransactionID: resp.ID}, nil
}
```

### Logging

Use the SDK logger for debugging:

```go
import "github.com/universaltill/plugin-sdk/go/logging" // private-repo-link:allow stale example path, rewrite tracked in ut-docs#7931

func (p *MyPlugin) ProcessPayment(payment Payment) (*PaymentResult, error) {
    logging.Info("Processing payment", "amount", payment.Amount)
    
    result, err := p.charge(payment)
    if err != nil {
        logging.Error("Payment failed", "error", err)
        return nil, err
    }
    
    logging.Info("Payment successful", "transaction_id", result.TransactionID)
    return result, nil
}
```

### State Management

Store plugin state using the SDK storage:

```go
import "github.com/universaltill/plugin-sdk/go/storage" // private-repo-link:allow stale example path, rewrite tracked in ut-docs#7931

func (p *MyPlugin) SaveToken(token string) error {
    return storage.Set("oauth_token", token)
}

func (p *MyPlugin) LoadToken() (string, error) {
    return storage.Get("oauth_token")
}
```

### Plugin view pages (ADR-0121 §7)

A plugin page should not ship HTML. Give the `page` entry a `view`, hold
`ui:page` and `events:receive`, and hook `ui.view.ask` and
`ui.action.ask`. Answer each with a JSON **view document** built from the
till's fixed components (`heading`, `text`, `notice`, `stat_tiles`,
`table`, `list`, `empty_state`, `button`, `form`). The till draws it with
its own templates in the operator's language and layout (RTL included).
Money is sent as integer minor units plus currency. Text is a key from
your own `locales/*.json`, or a literal the till escapes. Buttons and
forms post an action name back to your entry's route. You never supply a
URL, script or style. A slow, broken or invalid answer shows an
"unavailable" notice and blocks nothing else.

`ui.view.ask` and `ui.action.ask` have 2 s, or 5 s on Android and iOS,
where plugins run in an interpreter (ut-docs#8351). A panel in a core screen
is left out after 2 s everywhere. When an action runs into the limit, the
operator reads that the till can't tell whether it was saved, with a
**Reload** button: save in one step, and draw the current state on every
`ui.view.ask`.

An action that may take longer than an event's deadline (2 s, 10 s with
`net:*`) answers `{"job": {"event": "<your-plugin-id>.<name>"}}` instead.
The event must be in your own namespace and in your `hooks`. The till
answers the operator at once with a progress poll, then sends you that
event with the action's payload plus `job_id`. The deadline is your
`limits.long_call_s` (at most 300 s), and a job never runs on the sale
path. Inside a job, `http_request` and `http_open` wait for a response's
headers until that deadline (an ordinary event gives up after 30 s), so a
non-streamed call to a slow self-hosted model can finish. Report progress with the `job_progress(pct, msg_key)` host function
(ABI 3; `msg_key` from your own locale bundle; outside a job it returns
`-1`, and a foreign key returns `-4`). Answer with a document or a
redirect, as for an action. You can run at most two jobs at once (one on
Android/iOS), and the till also caps jobs across all plugins; a job past
either cap is refused with a "try again later" notice, never queued. A job
nobody polls for about 15 s is cancelled, and a result nobody fetches
within about 30 s is dropped; at most four unfetched results are kept
per plugin (a fifth drops the oldest). The query parameter `_job` is
reserved for the till's poll: it is never passed to your view as a
`params` entry, so don't use it in your own links.

A form may ask the operator for a file with a field of kind `file`
(no `value`). Your page entry must declare the largest file it accepts
as `config.upload_max_mb` (an integer 1–32; anything else refuses the
install), or a document with a file field is refused. The till streams
each chosen file to a temporary file (at most four per post); a file
over the limit is left out and its field named in `invalid`. Your
`ui.action.ask` payload's `upload_handles` lists each file as
`{"field", "handle", "filename", "size", "content_type"}`. Pass the
`handle` to `upload_open` (ABI 3) and stream the file with `upload_read`
(same plain-read rules as `import_file_read`, at most 256 KiB per call),
then `upload_close`, which also deletes it. A handle works only for the
plugin it was sent to. The file is deleted when the ask ends, or, if you
answer with a job, when the job ends, even if you never close it.

The format, limits and payloads are in
ut-docs `reference/plugin-views.md` (maintainers' reference).

### Content slots (ADR-0121 §7, ut-docs#3872)

A view entry can also fill one core content slot — `item.edit.actions`,
`reports.panels`, `eod.footer`, `settings.sections`, `admin.pages` or
`setup.wizard.steps` — by naming it in the entry's `slot` and holding
`ui:slot:<slot>` (`ui:page` alone is not enough). The till asks every
plugin filling the slot with `ui.view.ask` in parallel; `params` carry the
host request's query plus `"slot"`. Each answer gets **2 s**: a slow,
broken or invalid answer is skipped (logged, nothing shown) and never
holds up the screen. Panels are drawn in (plugin id, entry key) order, at
most 8 per slot. The five signed-in slots load lazily from
`GET /ui/slot/{slot}`, gated by the host screen's permission (`admin.pages`
also needs `reports`, ADR-0149 §6). A panel's actions post to the entry's
own route, as on its page, and answer into that panel only; they are
checked against the same `ui:slot:<slot>` grant (so a slot-only plugin
needs no `ui:page`). Every request to a slot entry's own route -- its
page, a poll, any action -- also needs the host screen's permission, or
the till answers 403 without asking the plugin (ut-docs#3963,
ut-docs#3973). The setup wizard draws `setup.wizard.steps` inline and
read-only (no buttons or forms: the wizard runs before anyone signs in),
so that entry's route is 403 for everyone. A slot entry's `/menu` tile
follows the same gate: it shows only to staff who pass the host screen's
permission, and a `setup.wizard.steps` entry gets no tile (ut-docs#3982).
Details:
ut-docs `reference/plugin-views.md` → Content slots.

A `docs` page entry (the Plugins page's Docs button, ADR-0037) that
names a slot gets its button only for staff who pass that slot's gate, and
never for a `setup.wizard.steps` or unknown slot, so the button is never
shown and then refused (ut-docs#3994).

### A sell-screen button that opens a view (ADR-0149 §6)

A `button` entry with `"opens_view": "<view>"` opens that view, one of
your own `page` entries with a `/plugin/` route and no `slot`, in the
till's overlay over the sell screen. The overlay is not modal: the sale
underneath stays usable. Its actions answer into the overlay. Install
refuses an `opens_view` that names no such page (ut-docs#3699). Every
`ui.view.ask` / `ui.action.ask` also carries the signed-in `operator`
(`user_id`, `role`, sorted core `permissions`), so a view can draw less
for a role. Details:
ut-docs `reference/plugin-views.md` → The sell-screen overlay.

**AI-agent changes: `action_propose` + the `confirm` component**
(ADR-0153 Decision 3, ut-docs#2838). An `ai.agent` plugin never writes
till data itself. Inside a `ui.view.ask` / `ui.action.ask` it calls
`action_propose(name, args)` (SDK `plugin.ActionPropose`) with a core
action — `catalog.item.create.v1`, `catalog.item.update.v1` (name, price, category, or a barcode for an item that has none; ut-docs#4128) or `stock.adjust.v1` — and gets back a
proposal id; it then answers a view document containing
`{"type": "confirm", "proposal": "<id>"}` (at most 3 per document; no
other field is accepted). Core draws that card in its own words: the
action's translated name, the before/after rows core worked out, and
Confirm / Cancel buttons that post to core's
`/ui/agent/proposals/{id}/confirm|cancel` — never to your route. Nothing
changes until the operator confirms; core then re-checks everything and
applies the batch in one transaction, and tells you the outcome with the
event `agent.action.result` (`{proposal, action, status}`, best-effort —
hook it if you want it). Needs `ai.tools.write:<area>` granted by the
admin, and the operator's role must hold the manual screen's permission
(a cashier is refused with `-2`). Outside an operator's ui ask (schedule,
published event, job) it is `-2`, and so is a catalogue action on a till
that follows a main till (the catalogue is edited there). Limits, codes
and argument bounds: ut-docs `reference/plugin-host-functions.md`. To show items it found, it answers `{"type": "item_list", "items": [ids], "missing": mask?}`: core draws each item's name, thumbnail and edit-page link, and a link to the catalog filtered by `missing`, only for an operator who may manage the catalog (ut-docs#4128).

### Camera identify: `catalog.identify` (ADR-0121 §7)

A plugin that recognises products from a photo subscribes to
`catalog.identify` (hook it, and hold `events:receive`). The sell screen
then shows core's own "Identify by camera" button and overlay — the only
camera-identify button the till has (if several plugins answer, the
lexically first plugin id wins). The overlay posts one photo (JPEG, PNG or WebP, at most
8 MiB) and the till runs `catalog.identify` as a **job** on your plugin:
the payload is `{"upload_handles": [{"field": "photo", "handle", "filename",
"size", "content_type"}], "locale", "job_id"}` — read the photo with
`upload_open`/`upload_read` as above and report `job_progress` while you
work. Answer with a document holding only `text`, `notice` and one
`suggestions` component whose items use the `add_to_basket {sku, qty}`
effect (qty 1–999, default 1); the cashier taps one to add it through the
normal scan path. Anything else — another component, an `apply_fields`
effect, a redirect or a job — is refused and the overlay says identify
failed. `suggestions` is refused on your own plugin pages and slots: it
only renders in a core seam. The cashier can close the overlay at any
time; the job is then dropped. When the cashier taps a suggestion, the
till tries to store the photo as the item's newest `ai_ref` and then sends
`catalog.identify.confirmed` `{job_id, item_id, sku, stored}` to your
plugin alone (hook it too, and hold `view:inventory`); the answer is
ignored. Format and limits:
ut-docs `reference/plugin-views.md` (maintainers' reference).

### Scheduled work (ADR-0121 §8)

A wasm plugin has no background threads. For periodic work (a retry
queue, a poll), declare `schedules` in the manifest and hold the
`schedule` permission:

```json
"permissions": ["schedule"],
"schedules": [ { "event": "com.example.sync.retry.tick", "every_s": 300, "jitter_s": 60 } ]
```

The event must start with your plugin `id` plus a dot. `every_s` is at
least 30, and `jitter_s` is from 0 to `every_s`. The till saves the
schedules at install and replaces them on every update or rollback.
While the plugin is active, its module is loaded and `schedule` is
granted, the till sends each event to your plugin alone, as an ordinary
event. The wait between ticks is `every_s` plus a random 0–`jitter_s`
seconds. The payload is `{"scheduled_at": "<RFC 3339 time the tick fell
due>"}`. You need no `hooks` entry for your own schedule event, and no
other plugin receives it.

- A tick is skipped while the previous run of the same schedule is
  still going.
- A tick that falls due within 3 s of a completed sale waits until 3 s
  pass with no new sale, then fires. It is delayed, never dropped.
- A tick is ordinary work, even if its name ends in `.ask`. It waits for
  an ordinary call slot and never takes the slot reserved for sales.
- Ticks stop when the plugin is disabled or uninstalled, or the till
  shuts down. A revoked `schedule` permission stops them at the next tick.
- The interval restarts whenever plugins are reloaded on the till
  (any install, update, enable, disable or uninstall) and at start-up, so
  the first tick comes `every_s` plus jitter after that. Don't rely on a
  long interval firing at a fixed wall-clock time.
- If the till can't read the saved schedules at a reload, it logs it and
  nothing ticks until the next reload. A plugin installed before this till
  version has no saved schedules: reinstall or update it to start ticks.

---

## Testing

### Unit Tests

```go
package main

import (
    "testing"
    "github.com/universaltill/plugin-sdk/go/plugin" // private-repo-link:allow stale example path, rewrite tracked in ut-docs#7931
)

func TestProcessPayment(t *testing.T) {
    p := &MyPlugin{}
    config := plugin.Config{
        "api_key": "test_key",
    }
    
    if err := p.Initialize(config); err != nil {
        t.Fatalf("Initialize failed: %v", err)
    }
    
    payment := plugin.Payment{
        Amount:   1000, // $10.00
        Currency: "USD",
    }
    
    result, err := p.ProcessPayment(payment)
    if err != nil {
        t.Errorf("ProcessPayment failed: %v", err)
    }
    
    if !result.Success {
        t.Error("Payment should succeed")
    }
}
```

### Integration Tests

Use the Universal Till test environment:

```bash
# Start test instance
ut-test-server start

# Run integration tests
go test -tags=integration ./...

# Stop test instance
ut-test-server stop
```

### Manual Testing

```bash
# Install plugin in development mode
ut-plugin-cli install --dev ./my-plugin

# View logs
ut-plugin-cli logs my-plugin

# Uninstall
ut-plugin-cli uninstall my-plugin
```

---

## Security Requirements

### 1. Secret Management

**NEVER hardcode secrets:**

```go
// ❌ BAD
const API_KEY = "sk_live_abc123"

// ✅ GOOD
apiKey := config.GetString("api_key")
```

### 2. Input Validation

Always validate and sanitize inputs:

```go
func (p *MyPlugin) ProcessPayment(payment Payment) (*PaymentResult, error) {
    // Validate amount
    if payment.Amount <= 0 {
        return nil, errors.New("amount must be positive")
    }
    
    // Validate currency
    if !isValidCurrency(payment.Currency) {
        return nil, errors.New("invalid currency code")
    }
    
    // Sanitize card data (if applicable)
    // ...
}
```

### 3. Network Security

Use HTTPS for all external communications:

```go
import "crypto/tls"

client := &http.Client{
    Transport: &http.Transport{
        TLSClientConfig: &tls.Config{
            MinVersion: tls.VersionTLS12,
        },
    },
}
```

### 4. Permissions

Declare all permissions in manifest.json. The till refuses to install a
manifest declaring a permission it does not recognise (ut-docs#3328 — the
allow-list is `internal/plugins/permission_allowlist.go`):

```json
{
  "permissions": ["events:receive", "sales:read", "net:api.example.com", "storage"]
}
```

| Permission | Grants |
|---|---|
| `storage` | the plugin's key/value store |
| `events:receive` | event delivery to the plugin's hooks |
| `payments:reconciliation` | payment details on `sale.completed` |
| `devices:printer` | marks the plugin as providing a printer |
| `<entity>:read` / `<entity>:write` | read/write one data entity (`sales:read`, `items:read`, `inventory:read`, …) |
| `net:<host>` / `net:*` | HTTPS to that host (a DNS name or IP literal — no wildcard pattern, scheme, port or path) / any public host. An exact grant reaches a LAN address (RFC 1918, ULA, link-local, CGNAT) only together with `http:lan`, and loopback only when the host is itself `localhost` or a loopback IP literal (ADR-0121 §3, ut-docs#3794); a refusal for the missing `http:lan` is audited. |
| `tcp:<host>:<port>` / `tcp:*` | a raw TCP socket to that address (same host rule; IPv6 bracketed) / any public address |
| `net:@setting:<urlKey>`, `tcp:@setting:<hostKey>:<portKey>` | the address an admin saves in those settings (ut-docs#2899) |
| `http:lan` | lets an exact `net:` / `net:@setting:` / endpoint grant reach a LAN address at all, over https or plain `http`. Plain `http` (not only https) to a host the plugin holds an exact `net:<host>` / `net:@setting:<key>` grant for, or to the host of one of its own `"type": "endpoint"` settings (which, with `http:lan`, counts as an exact grant). A host let in only by `http:lan` must resolve to a LAN address (RFC 1918, ULA, link-local, loopback) — never a public one. Cloud metadata (`169.254.169.254`, `fd00:ec2::254`) is refused whatever the grant. `net:validation:<host>` hosts stay public-only. |
| `http:stream` | `http_open` / `http_write` / `http_status` / `http_read` / `http_close`: a request body sent from a buffer and a response body read in chunks (NDJSON/SSE), each up to `limits.http_body_mb` (default 8 MiB; over it: `-5`); at most 4 open handles per event (a fifth: `-6`); a read gives up after 30 s without data; every handle is closed when the event returns. Same egress rules as `http_request`. |
| `blob:own` | `blob_put_open` / `blob_write` / `blob_commit` / `blob_get_open` / `blob_read` / `blob_delete` / `blob_list`: the plugin's own files under `data/plugin-data/<id>/blobs` (ADR-0121 §6). Names are `[a-z0-9._-]{1,128}` with no paths (else `-4`); a put is written to a temp file and appears only on `blob_commit` (an uncommitted put leaves nothing); committed blobs plus every still-open put total at most `limits.storage_mb` (default 50 MiB; over it: `-5`, put discarded); at most 8 open handles per event (`-6`); a get handle is released when `blob_read` returns 0; every handle is closed when the event returns. |
| `device-info` | ★ review-gated, read-only (ADR-0140, ut-docs#3862); bare — no wildcard or parameter form. `device_id_get`: this till's stable device id, a v4 UUID minted on first use, kept across a marketplace re-pair and unrelated to the marketplace device id. `device_local_ips_get`: a JSON array of the host's interface addresses (IPv4 and IPv6, loopback/unspecified excluded, zone stripped, deduplicated, sorted; none is `[]`). `device_timezone_get`: the local offset at call time as `UTC±hh:mm` (e.g. `UTC+01:00`, `UTC-05:30`). All three use the buffer ABI; without the grant they return `-2`. Every call is audited — a denial as `permission_denied`, a grant as `device_info_read` naming the function; if the grant's audit row can't be written the call returns `-3`. |
| `db:own`, `schedule`, `cloud:directive`, `secret:write`, `ui:page`, `view:<class>`, `ui:slot:<slot>` | ADR-0121 §2 (ABI 3); the plugin store explains each to the operator in plain words. `view:<class>` names a class of core read views (`view:sales`, `view:inventory`, `view:audit`, `view:users`, `view:shop` — ADR-0121 §5; the view itself goes in `views_used`; `view:registers` is the class for `shop.registers.v1`, the shop's tills with their location name and address, data class `till_health` (ut-docs#7467); `view:shop` is the non-sensitive class for `shop.context.v2`, the shop and till names, currency and locale, so a plugin that only shows prices needs no `view:sales` — ut-docs#4045), read through the `view_query` host function; the views, their arguments and result fields are in ut-docs `reference/contracts/plugin-views.md` (ut-docs#3158). `view:inventory` also gates `item_image_open` / `item_image_read` (ADR-0121 R1, ut-docs#4005): an item's reference photo by role (`ai_ref`, `thumb`, or `ref` = `ai_ref` if it decodes, else `thumb`), re-encoded by the till as a JPEG ≤ 160 px (never the file or a path); ≤ 64 opens (`-5`) and 4 open handles (`-6`) per event. `ui:slot:<slot>` names one of the §7 content slots (`item.edit.actions`, `reports.panels`, `setup.wizard.steps`, `eod.footer`, `settings.sections`, `admin.pages`), the same set an entry's `slot` is checked against. |
| `ai.agent`, `ai.send.<class>` | ADR-0153 Decision 1 (ut-docs#2837). `ai.agent` (★, bare) marks a plugin that gives till data to an AI model. For such a plugin every `view_query` needs **both** the view's `view:<class>` grant **and** `ai.send.<data class>`, checked on every call (a revoke is live) and audited when refused (`-2`). The data classes are `sales`, `catalog`, `stock`, `customers`, `staff`, `till_health`; each core view has exactly one (`DataClass` in `internal/data/core_views.go`). `shop.context.*` is class `shop`, which needs no `ai.send.*` grant; `ai.send.shop` is not a permission. A view with no class is refused to every `ai.agent` plugin. Events carry data classes too (ADR-0153 amendment 2026-10-15, ut-docs#4147): an `ai.agent` plugin gets an event only when every class it carries is granted — `sale.completed` needs `ai.send.sales`, `ai.send.customers` and `ai.send.staff`; `stock.adjusted` `ai.send.stock`; `customer.erased` `ai.send.customers`; `till.drawer.no_sale`, `shift.opened` and `shift.closed` `ai.send.sales` and `ai.send.staff`; `catalog.identify` and `catalog.identify.confirmed` `ai.send.catalog`. `ui.view.ask`, `ui.action.ask`, `plugin.button.pressed`, `agent.action.result` and the plugin's own events (its schedule ticks and what it published itself under its `<id>.` prefix) need none. Any other event (payment, refund, tax, fiscal hooks, payment and button `trigger_event` names — even under the plugin's own prefix — and another plugin's published events) is never delivered to an `ai.agent` plugin. A withheld event is audited (`permission_denied`, at most one row per plugin and event type a minute, with a count); a withheld blocking event fails like a refused `events:receive`, and a withheld `.ask` skips the plugin. Plugins without `ai.agent` are unaffected. A marketplace install grants `ai.send.*` to an `ai.agent` plugin only the first time the plugin declares it, so an admin's revoke survives updates (Decision 5) — the same rule every permission follows on a marketplace update (ut-docs#4145). |
| `ai.tools.write:<area>`, `ai.tool.provide`, `ai.tool.provide.write` | ADR-0153 Decisions 3–5. Areas: `catalog`, `stock`, `settings`, `plugins`. Recognised and explained on the consent screen; **never granted on install** — the admin grants them on the plugin's settings page. `ai.tools.write:catalog` / `ai.tools.write:stock` gate `action_propose` (ut-docs#2838). `ai.send.*` on a plugin without `ai.agent` (a tool plugin) also installs ungranted. |

`storage.local.<n>KB|MB|GB` and the dotted `ui.locale`, `ui.theme`, `ui.page`,
`ai.configure`, `pos.tender` are accepted only so already-published plugins
keep installing — nothing checks them. Don't use them in a new plugin.

A setting declared `"type": "endpoint"` holds an operator-entered
`http(s)://host[:port][/path]`; the settings page refuses anything else
(`"type": "secret"` masks and seals a credential, ADR-0082). A manifest's own
`default_value` for an `"endpoint"` setting is checked the same way at
install time (ut-docs#3552): a non-empty default must be a valid http(s) URL
or the manifest is rejected; an absent or empty-string (`""`) default is
fine — the operator sets it later.

**Settings shown in my. (ADR-0214, ut-docs#6969).** The till reports each
active plugin's global-scope, manifest-declared settings to the shop's cloud
so the owner can read them in my. (`plugin_settings` on the check-in; contract
ut-docs `reference/contracts/till-plugin-settings.md`). A non-secret value goes
up as text (at most 256 characters; `list` and `map` settings and
`register`-scope settings are not reported). A secret reports only "set", never
its value. Two optional, additive setting fields shape this:
`"secret_last4": true` (a `type: "secret"` value of 16 or more characters also
reports its last four characters) and `"report": false` (a non-secret setting
that reports only "set", for a value that may hold personal data). A key whose
name looks like a credential never reports a value. A manifest using either
field must set `min_pos_version` to `0.36.4` or later.

**`min_pos_version`** is the first till release your plugin works on. A till with
an older release refuses to install, update to or import it, and keeps the
version it has. Leave it out if any till will do. `1.0.0` is an old placeholder
and also means "any till". Development, nightly and release-candidate builds are
never refused.

### 5. Data Protection

- Encrypt sensitive data at rest
- Never log sensitive information (card numbers, passwords)
- Implement secure data deletion
- Follow PCI DSS if handling payments

---

## Publishing to Plugin Store

### 1. Prepare for Submission

**Checklist:**
- [ ] Plugin builds without errors
- [ ] All tests passing
- [ ] manifest.json complete and valid
- [ ] README.md with clear documentation
- [ ] LICENSE file included
- [ ] Icon (512x512 PNG)
- [ ] Screenshots (1280x720 or higher)
- [ ] No hardcoded secrets
- [ ] Security scan passes locally

### 2. Test Security Scan

```bash
# Run local security scan
ut-plugin-cli scan ./my-plugin

# Fix any issues reported
```

### 3. Submit to Store

**Option A: CLI**
```bash
# Login to Universal Till
ut-plugin-cli login

# Package and submit
ut-plugin-cli publish ./my-plugin
```

**Option B: Web Interface**
1. Go to https://plugins.universaltill.com
2. Click "Submit Plugin"
3. Upload plugin package (.zip)
4. Fill in store listing details
5. Submit for review

### 4. Review Process

**Automated (Instant):**
- Malware scan
- Vulnerability scan
- API key exposure check
- Permission audit
- Code signing verification

**Manual (1-3 business days):**
- Functionality testing
- Documentation review
- UI/UX check (if applicable)
- Compliance verification

### 5. Approval & Launch

Once approved:
- Plugin appears in store
- Users can install it
- You receive developer dashboard access
- Analytics and download stats available

---

## Monetization

### Free Plugins

- 0% commission
- Free hosting forever
- Great for open source projects
- Builds reputation

### Paid Plugins

**One-Time Purchase:**
- Set price ($5 - $500)
- 20% commission to Universal Till
- User owns plugin forever

**Subscription:**
- Monthly or yearly pricing
- 20% commission on recurring revenue
- Automatic renewal handling

### Example Pricing Models

**Payment Processor Plugin:**
- Free (user pays transaction fees to processor)
- OR $29 one-time (premium features like fraud detection)

**Accounting Integration:**
- Free (basic export)
- $9/month (real-time sync, advanced features)

**Industry-Specific Plugin:**
- $99 one-time (restaurant table management)
- $19/month (includes updates and support)

### Payment Processing

Universal Till handles:
- Payment collection
- Tax calculation (where applicable)
- Refunds and disputes
- Payouts (monthly, to your bank account)

---

## Best Practices

### 1. User Experience

- **Clear error messages**: "Payment failed - card declined" not "Error code 402"
- **Loading indicators**: Show progress for long operations
- **Offline support**: Queue operations when offline
- **Graceful degradation**: Work without cloud when possible

### 2. Performance

- **Lazy loading**: Load resources only when needed
- **Caching**: Cache API responses appropriately
- **Async operations**: Don't block the UI
- **Resource cleanup**: Close connections, free memory

### 3. Compatibility

- **Version pinning**: Specify minimum Universal Till version
- **Feature detection**: Check for features before using
- **Backward compatibility**: Support older versions when possible
- **Migration paths**: Help users upgrade smoothly

### 4. Documentation

- **Clear README**: Installation, configuration, usage
- **Code examples**: Show common use cases
- **Troubleshooting**: Common issues and solutions
- **API reference**: For complex plugins

### 5. Support

- **Responsive**: Answer user questions quickly
- **Changelogs**: Document what changed in each version
- **Issue tracking**: Use GitHub issues or similar
- **Community**: Answer questions in your plugin's issue tracker

---

## Versioning

Follow [Semantic Versioning](https://semver.org/):

- **MAJOR** (1.0.0 → 2.0.0): Breaking changes
- **MINOR** (1.0.0 → 1.1.0): New features, backward compatible
- **PATCH** (1.0.0 → 1.0.1): Bug fixes

### Update Strategy

```json
{
  "version": "1.2.3",
  "min_ut_version": "1.0.0",
  "changelog": {
    "1.2.3": "Fixed payment timeout issue",
    "1.2.0": "Added refund support",
    "1.1.0": "Added multi-currency support",
    "1.0.0": "Initial release"
  }
}
```

---

## Support

### Documentation

- **Plugin SDK and examples**: https://github.com/universaltill/universal-till/tree/main/sdk/plugin

### Direct Support

- **Email**: support@universaltill.com
- **GitHub Issues**: https://github.com/universaltill/universal-till/issues

---

## Examples

The SDK's own README walks through a complete plugin: https://github.com/universaltill/universal-till/tree/main/sdk/plugin

---

## FAQ

**Q: Can I charge for my plugin?**  
A: Yes! You can offer paid plugins. We take 20% commission.

**Q: What languages can I use?**  
A: Any language that can compile to a binary or run in our plugin runtime (Go, Python, JavaScript, Rust).

**Q: Can I sell plugins outside the store?**  
A: Yes, but users will need to manually install them. Store plugins auto-update and are easier to discover.

**Q: What if my plugin needs cloud infrastructure?**  
A: You can run your own cloud services. Universal Till Cloud is optional.

**Q: How do updates work?**  
A: Upload new version to store. Users can auto-update or update manually.

**Q: Can I have closed-source plugins?**  
A: Yes! Choose any license you want. Open source is encouraged but not required.

**Q: What about support obligations?**  
A: You're responsible for supporting your plugin. We recommend GitHub issues.

---

## Next Steps

1. **Read the SDK**: https://github.com/universaltill/universal-till/tree/main/sdk/plugin
2. **Clone the repository**: `git clone https://github.com/universaltill/universal-till` (the SDK is in `sdk/plugin`)
3. **Build something awesome**!
4. **Submit to store**: Make money while helping merchants

---

**Happy coding! 🚀**

*Questions? Email support@universaltill.com.*