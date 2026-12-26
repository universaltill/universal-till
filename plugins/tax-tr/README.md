# ut-plugin-tax-tr — Türkiye fiscal device (YN ÖKC) payment plugin

Turkey does not let a software till be the legal point of sale: every retail
sale must be documented by a GİB-approved **Yeni Nesil Ödeme Kaydedici Cihaz
(YN ÖKC)** that takes the payment and prints the fiscal receipt (mali fiş)
itself — `docs/arch/turkey-fiscal-compliance.md`, `turkey-launch-playbook.md`.

This plugin makes the device a **tender method** of the till: the cashier
taps **Yazarkasa (ÖKC)**, the till hands the basket to the device, the device
takes cash or card on its own reader and prints the legal receipt, and the
till records the device's receipt number, Z number and serial on the sale
(`fiscal_device_receipts`) and prints them on its own receipt copy.

It lives in this repository (not its own repo yet) so it can be built and
tested against the till in CI while no certified device exists; it moves to
`universaltill/ut-plugin-tax-tr` when it is first published to the
marketplace (ADR-0009 naming).

## Why a payment plugin and not `fiscal.sign.ask`

Germany's TSE signs a receipt the till prints, *after* payment, and the sale
may proceed unsigned and declared (ADR-0044). A Turkish ÖKC takes the money
and prints the receipt, so it must be reached *at* tender and a sale cannot
complete without it. That is exactly the blocking
`payment.<key>.authorize` seam (ut-docs `reference/payment-provider-contract.md`):
a non-zero exit refuses the tender and **no sale row is created** — fail
closed by construction, no override path. Core's `fiscal.RequiresHardGate("TR")`
still refuses any TR sale as system of record until the device is confirmed
(`fiscal.signing_device_configured.tr` — Turkey's own row, per-country since
ADR-0083), which the till flips the first time the device answers (see
`/fiscal-device`).

## Contract (v0, additive to the payment-provider contract)

**Authorize payload** — the standard `method, amount, reference, plugin_id`
plus, since this plugin: `currency`, `total`, `tax_inclusive`,
`sale_discount`, `service_charge`, `lines[]` (`name, qty, unit_price,
tax_rate_bp, line_discount`). Amounts are integer minor units (kuruş).
Existing payment plugins ignore the extra fields.

**Answer** on stdout, exit 0:

```json
{"status":"approved","fiscal_device":{"kind":"okc","maker":"beko","serial":"AV0001234",
 "receipt_no":"0000042","receipt_kind":"mali_fis","z_no":7,"issued_at":"2026-09-03T10:12:00+03:00"}}
```

Core persists `fiscal_device` verbatim (`data.FiscalDeviceReceipt`).
`receipt_kind` is `mali_fis` for a sale, `iade_fisi` for a refund,
`bilgi_fisi` when the device printed an information slip instead
(invoice-documented sale).

**Refusal** on stdout, exit 1: `{"outcome":"declined","decline_code":"…"}`.
`refund_denied` (sale: `declined`) only when the device answered `ok:false`
**and** `"final": true`; `terminal_unreachable` when no connection was made;
`not_configured` and `invalid_amount` when the plugin did not ask the device;
`outcome_unknown` for everything after the request was sent without a firm
answer (no answer, an unreadable or malformed one, `ok:true` without a receipt
number, or `ok:false` without `"final": true`). The till then keeps the sale
or refund open, and a repeat carries the same `request_id`, so the device
answers with the first result.

**When is a refusal firm?** Fail-safe: only when the bridge says so in a
machine-readable way, with `"final": true` next to `"ok": false`. That means
the device did nothing: no receipt printed, no money taken or paid back, and
nothing still running. The `error` text is never read for this, in any
language. A bridge that stops waiting for the device, a busy device, or a
device that may still print must answer `ok:false` without `final` (or not
answer): the till then treats the outcome as unknown instead of refused. The
simulator (`okc/sim`, `scripts/okc-sim`) sends `"final": true` on all of its
own refusals.

**Rules the plugin enforces:** the ÖKC method must take the whole sale
(`amount == total`): the device prints one fiscal receipt per sale, so a
split tender across the device and another method is refused before the
device is asked (`invalid_amount`). A firm refusal or no connection refuses
the tender (basket kept, the cashier retries). Once the request was sent, a
timeout, an unreadable answer or a refusal not marked final keeps the sale
locked as unknown (`outcome_unknown`): pay again with the same request and
the device answers with its first result, because a retried authorize
carries the same event id, which the device side uses as an idempotency key
so nothing prints twice. **A device answer with no usable `receipt_no`**
(empty, missing, or whitespace-only) is not a receipt (ut-docs#1763):
`{"ok":true}` alone never completes a sale, and since the device may have
printed, it is unknown, not refused. **A response that is valid JSON with a
wrong-typed field** (for example `receipt_no` as a number) is logged as
`okc.ErrMalformedResponse`, separately from a device that never answered
(`okc.ErrDeviceUnreachable`) (ut-docs#1782): the device likely did answer and
may have printed, so a bridge author fixes the field type rather than
telling operators to retry.

## Drivers (`okc.driver`)

| Driver | Status | Talks to |
|---|---|---|
| `bridge` | **complete, tested** | The Universal Till ÖKC bridge protocol v0 (JSON lines over TCP, one request per connection) — the simulator `scripts/okc-sim`, or a small LAN bridge process wrapping a maker SDK |
| `hugin-pclink` | scaffold, fails closed | Hugin PC Link HTTPS API (developer.hugin.com.tr) |
| `pavo-rest` | scaffold, fails closed | Pavo sales-application REST (API key from the Pavo portal) |
| `token-x` | scaffold, fails closed | TokenX Connect cloud API for Beko devices (developer.tokeninc.com); would use `http_request` + `net:` |

A scaffold driver refuses every tender with a clear log line rather than
pretending, so a shop can never take an unsigned sale by misconfiguration.
Filling one in needs the maker's integrator documentation and a test device
on the LAN (playbook steps 3–4, ut-docs#1280); the `okc` package and its
tests show the exact shape to implement.

### Why there is no direct GMP-3 driver

GİB's GMP-3 v5.0 §3.3 requires PC-hosted sales software to link the ÖKC
maker's own compiled GMP-3 communication library, and requires
browser-served software (this plugin's case) to reach that library only
through a separate middleware process running on the same PC — so a
from-spec `gmp3` driver inside this WASM plugin can never be built
(ADR-0102 Decision 4, ut-docs#2409). A maker whose only interface is that
library is reached through a small bridge process on the machine wired to
the device, speaking the `bridge` driver's protocol
(`ut-docs/reference/okc-bridge-protocol.md`). Whether a maker's own
REST/cloud API (the `hugin-pclink`, `pavo-rest`, `token-x` scaffolds
above) counts as "the maker's library" under §3.3 is a per-maker question
answered at integrator registration — ADR-0102 leaves it open on purpose,
along with whether a tablet-hosted till may sit one wired hop away from
the bridge (§5.3).

## Settings

| Key | Default | Meaning |
|---|---|---|
| `okc.driver` | `bridge` | one of the drivers above |
| `okc.host` | `127.0.0.1` | device (or bridge) address on the shop LAN |
| `okc.port` | `4711` | device (or bridge) port |
| `okc.maker` | | maker name to record when the device does not report one |
| `okc.connect_timeout_ms` | `3000` | dial deadline |
| `okc.read_timeout_ms` | `25000` | how long to wait for the device to finish (card presented, paper printed) — must stay under the till's own 30s authorize/refund deadline for tcp: plugins (ut-docs#1762) |

Permissions: `tcp:@setting:okc.host:okc.port` and `storage.local.1MB`. The
setting-bound grant (ut-docs#2899) lets the plugin reach exactly the address
currently saved in `okc.host` + `okc.port` — the local bridge on loopback or
the register on the shop LAN — and nothing else on the network. Change the
settings and the grant follows. The till's own port is never reachable.
(`tcp:*` would not do: since ut-docs#2891 it reaches public addresses only.)

## Build and run

```sh
GOOS=wasip1 GOARCH=wasm go build -o dist/plugin.wasm ./plugins/tax-tr
go run ./scripts/okc-sim            # simulated device on 127.0.0.1:4711
go test ./plugins/...               # driver + simulator tests (host Go)
go test ./internal/plugins -run OKC # the real .wasm through the till's runtime
```

Then install the plugin (manifest `plugin.json` + `plugin.wasm`), set
`okc.host`/`okc.port`, grant the `tcp:@setting:okc.host:okc.port` permission
(shown as "connects only to the address saved in: okc.host, okc.port"), set the country to Türkiye, and choose **Yazarkasa
(ÖKC)** at tender. `/fiscal-device` shows the device's last receipt and
today's count.
