# UniversalTill Data Model (SQLite)

This document describes the physical relational schema implemented by `001_init.sql`
and subsequent migrations.

- DB engine: SQLite
- Migrations: `internal/db/migrations/*.sql` — `001_init.sql` is a single
  squashed baseline (ADR-0074, 2026-09): a dump of the schema plus every seed
  row the previous 78-file ledger produced. Every migration file, `001_init.sql`
  included, is frozen the moment it merges to `main` (ADR-0100, which withdrew
  ADR-0074's "editable until the first paying shop" allowance after ut-docs#2395):
  schema and seed changes are always a new, higher-numbered file, and
  `internal/db/shipped_migrations_test.go` pins every file's checksum in CI.
- Ledger: `schema_migrations(version, applied_at, name, checksum)` is created
  by `internal/db/db.go`, never by a migration file. On every boot the runner
  compares each applied version's recorded `name`/`checksum` with the on-disk
  file and refuses to start on a mismatch (a file renamed or edited after being
  applied) rather than silently skipping a step.
- Lineage: `schema_lineage(id=1, reset_marker, reset_at)` is written by the
  baseline. A database with ledger rows but no lineage row predates the reset
  and `db.Open` refuses it with "database predates the schema reset — delete
  the data directory and start again"; there is no upgrade path from the
  pre-reset schema by design.
- Foreign keys: `PRAGMA foreign_keys = ON`

## Money & quantities

- All monetary values are stored as INTEGER minor units (pence).
- Quantities:
  - `REAL` is used where items can be weighed (`unit = 'kg'` and `is_weighed = 1`).
  - Otherwise they represent whole units.

## Table groups

### 1. Lookup & configuration

- `schema_migrations`
- `schema_lineage`
- `settings`
- `tax_codes`
- `categories`
- `brands`
- `stock_locations`

(then briefly describe each, you can copy from the constitution section above)

### 2. Catalog

- `items`
- `tags`, `item_tags` (item tags, ADR-0246, migration 143: the shop's tag
  vocabulary, one row per `tag_key` = the case-folded label, at most 500;
  and which item carries which tag, in attach order, at most 20 an item)
- `item_barcodes`
- `item_images`
- `item_variants`
- `variant_barcodes`

Barcode type is validated at the catalog repository boundary. An explicit
`EAN13` value must contain exactly 13 digits and a valid EAN-13 check digit;
an omitted type is inferred as `EAN13` for 13-digit values and otherwise stored
as `CODE128` so internal PLU/keypad codes remain supported.

### 3. Inventory & pricing

- `inventory`
- `price_history`
- `stock_movements`

### 4. Sales & payments

- `sales` — `test_mode` (migration 168, ut-docs#8080, ADR-0204): 1 if the shop
  was a test shop when the sale or refund was recorded, 0 if real, NULL if
  recorded before the column (reprints then follow the shop's current flag).
  Stamped once at INSERT from this till's cached `entitlement.test_shop`, never
  updated; `sales_archive` and `report_archive` (Z reports) carry the same column.
- `sale_lines`
- `sale_discounts`
- `payments`
- `sale_links`
- `day_record_uploads` — which sales days' till and signature records the shop's
  cloud archive already holds (ADR-0296, ut-docs#8977): one row per day with the
  package's checksum, its number of sales and when it was read. Main till only,
  never synced between tills.
- `fiscal_export_uploads` — which export files of the signing service (one of
  each day closing, one of the signing device's log) the shop's cloud archive
  already holds (ADR-0296, ut-docs#8977; migration 185). Main till only, never
  synced between tills.
- `sales_aggregate_uploads` — which daily per-till sales rollups the cloud
  has accepted (content-hash ledger for the ADR-0111 upload,
  ut-docs#2535; migration 038), plus the source fingerprint each was built
  from, so a past day whose sales, voids, no-sale opens and cleared baskets did not change is
  not rebuilt (ut-docs#2559; migration 085)
- `no_sale_events` — "No sale" cash-drawer opens (`POST /api/pos/no-sale`,
  gated by the `cash_adjustment` permission or a manager PIN; recorded only
  after the drawer kick reached the printer). Append-only; `local_date` and
  the till key (`till_id`, else `register_id`) follow the sales rules, so
  the ADR-0111 rollup reports them as `no_sale_count` and
  `by_cashier[].no_sale_opens` (ut-docs#2558; migration 064, with its
  `no_sale_events_archive` reset twin). A replica journals its own opens
  to the main till over LAN sync D3 (`POST /api/sync/no-sales`, cursor
  `sync.no_sale_push_cursor`), where they are stored with `till_id` = the
  reporting till's `tills.id`, so the main till's rollup counts every
  till's opens once (ut-docs#3562)
- `sales_pushed` — which of a replica's own sales the main till has accepted
  (ut-docs#7596; migration 136): `sale_id` (PK, no FK on purpose), `pushed_at`.
  A replica's sales push queue is its own completed sales with no row here;
  marked per accepted sub-batch, seeded for the snapshot at join (stamped
  `0001-01-01T00:00:00Z`, so the re-queue after a main-till restore,
  ut-docs#7598, never takes them), emptied in the join snapshot. A new
  main-till journal epoch with a cut deletes the rows stamped from
  `cut − 24 h` on (ADR-0239). Replica-local bookkeeping, never synced
- `cleared_baskets` — live baskets cleared with New sale before any tender
  (ut-docs#1122; migration 086, with its `cleared_baskets_archive` reset
  twin); the Z report's CLEARED BEFORE PAYMENT count and total. A replica
  journals its own clears to the main till over LAN sync D3
  (`POST /api/sync/cleared-baskets`, cursor
  `sync.cleared_basket_push_cursor`), where they are stored with `till_id` =
  the reporting till's `tills.id`, so the main till's report counts every
  till's clears once (ut-docs#4711). The ADR-0111 rollup reports them as
  `cleared_basket_count` / `cleared_basket_total_minor` per business date and
  till, never as part of net sales (ut-docs#4721)
- `stock_movements.shrinkage_event_id` (migration 164) — the comp/waste
  removal (`shrinkage_events.id`, `remove:<LineKey>` for a removed line) a
  stock movement of type `comp`/`waste` belongs to; unique where set, so one
  removal moves stock once. Void never moves stock. A joined till journals
  its own comp/waste stock movements to the main till, which owns the shop's
  stock, over LAN sync D3 (`POST /api/sync/shrinkage-stock`, cursor
  `sync.shrinkage_stock_push_cursor`, started at join, rewound by a main-till
  journal epoch, sent by a re-join replay); the main till applies each once by
  event id at the reporting register's stock location, never refused on
  stock. Only the stock effect travels: `shrinkage_events` stay per-till
  history. The joined till's stock pull waits while any is unsent

**`payment_leg_journal`** (migration 115; ut-docs#6653, ADR-0136 Decision 9)
is core's till-local, **append-only** history of every electronic payment leg,
keyed by the leg's authorize request id plus an `ask` counter (a retry after
an unknown outcome or a decline re-uses the id, `ask` + 1; a trigger aborts any
UPDATE). A leg is in the state of its newest row: `asked` (written before the
provider is called; a failed write refuses the tender), `captured`, `unknown`,
`declined`, `settled` (written inside `CompleteSale`'s own transaction with the
sale id), `reversing`, `reversed`, `reverse_failed`, `warned`, `resolved`.
`amount_minor` is the exact captured amount including any reader tip;
`transaction_ref` is the provider's reference in full and `reader_ref` the
reader (no card number, expiry or CVV is stored). After a restart, boot
(`pages.ReconcilePaymentLegs`) returns a `captured` non-tap leg that has no
sale, appends `warned` with reason `tap_charged_no_sale` to a captured
tap/phone leg (ADR-0136 Decision 9.2, ut-docs#7028: the customer was charged and
there is no sale; never refunded or sent to the provider, no attempt change; if
no read shows a tap and either the attempt row or the plugin list could not be
read it stays `captured` and the next boot decides), and warns
`asked`/`unknown`/`reversing` legs without refunding or re-sending them, except an
`asked`/`unknown` tap leg whose `payment_attempts` row is already decided
(`resolved_not_charged`, `cancelled`, `declined`, or `approved` with reason
`charged_no_sale`): that leg gets `warned` and `resolved` (reason `attempt_settled`) in
one transaction and is not listed (ut-docs#7027). This boot close is the fallback: a live check or settle that decides a tap
attempt (`/pay/tap/check` not paid, `/manager/pay/tap/resolve` `not_charged` with the
broker or as an override, and `.../attention/resolve`) appends `resolved` with reason
`attempt_settled_live` to the key's `unknown`/`asked` leg at once, under
`tapLegInFlight`, after re-reading the attempt with the same decided test; there is
no `warned` row, nothing is sent, and a failed write is logged and left to boot. It is
skipped for a key a self-order or table-QR basket still holds locked (that basket's
retry re-asks the same request id; boot closes it) and never applies to a `refund:`
key; approving a payment does not close the leg (ut-docs#7390). An `asked`/`unknown` tap leg whose attempt is `approved` with any other
reason (a late broker approval or a manager's override) is appended `warned` with
reason `tap_approved_no_sale` (never on a `reversing` or captured leg) and listed
as charged, no sale, with no refund or broker call (ut-docs#7391). A captured tap leg whose
attempt a manager already recorded as charged, no sale (`approved` with reason
`charged_no_sale`) is closed likewise (`warned` with reason `tap_charged_no_sale`,
then `resolved` with `attempt_settled`) instead of listed; any other captured tap
leg is listed as before, even with a decided attempt, because a captured leg
means core confirmed the charge (ut-docs#7039). An `asked`/`unknown`/`reversing` leg, or a captured non-refund
leg, whose request id a live check or settle holds at that moment
(`tapLegInFlight`) is skipped untouched and decided at the next process start
(ut-docs#7039); that guard is never held across a provider call. Chains
whose newest state is `settled|reversed|declined|resolved` are deleted after 90
days; `warned` and `reverse_failed` never are. Never in sync or the cloud
roster.
A live reversal of a leg whose `captured` write failed writes the missed `asked` (from `unknown`) and `captured` rows, then `reversing`, in one transaction (`PaymentLegJournalRepo.AppendReversing`); any other state gets no row and is logged (ut-docs#7698).

A provider **refund** is a leg too (ADR-0136 Decision 9.8, ut-docs#7041): its
`request_id` is `refund:<original sale id>:<method>:<refund request id>` (the
refund's provider idempotency key; a refund with no request id gets a minted
one), so it never collides with an authorize id and the original sale is read
from the key (`data.RefundLegKey` / `RefundLegOriginalSale`). `asked` is written
before the refund hook (fail closed), `captured` on approval with the plugin's
`transaction_ref` when it reports one, `declined` on a definite refusal
(`definiteRefundRefusals`) of a first ask, `unknown` on every other answer (the cashier's retry re-asks under the same key, `ask` + 1), and `settled`
inside the return sale's `CompleteSale` transaction. If the return does not
commit after the provider refunded, `/api/refund` appends `warned` with reason
`refund_no_return` at once, and boot does the same for a `captured` refund leg;
a refund leg is never reversed, re-sent or re-recorded. A key already `captured`, `warned`
or `resolved` is refused before the provider is asked. A second `/api/refund` for the same
sale and `refund_attempt_id` while the first runs is refused with 409
`refund.error.in_progress` (in-memory, ut-docs#7045). Cash and hookless
refunds write nothing. No migration: `refund_no_return` is a reason on the
existing `captured -> warned` move.

*Committed refund attempts (ut-docs#7846, migration 142).* `refund_attempts`
(`original_sale_id`, `refund_attempt_id`, `return_sale_id`, `created_at`;
PRIMARY KEY on the first two) is written inside the return sale's own
`CompleteSale` transaction when the refund form carried an attempt id, so a row
exists exactly when that return committed (a declined, unknown or rolled-back
attempt leaves none and may be retried). `/api/refund` looks it up under the
sale lock, before the guard state, the leg journal, the provider and the fiscal
signer, and refuses a hit with 409 `refund.error.already_refunded` (plus
`X-UT-Refund-Refresh: already_refunded`, which makes the refund page reload to
`?notice=already_refunded` and show what is left). A lookup error answers 500
and moves nothing. Till-local like `refund_leg_refunds`: never synced.

**`refund_leg_choices`** (migration 150; ut-docs#7692) keeps what the refund form
asked for beside the journal leg it opened: the quantity per original
`sale_lines.id` (lines with qty > 0, JSON), the method and the posted
`refund_leg` (`''`, `all` or an original payment id), keyed by the leg's journal
`request_id`; first ask wins (`INSERT OR IGNORE`). `POST /api/refund` writes it
best effort right after the leg's asked row, in its own statement, so a failure
never fails a refund. `GET /refund/{receipt}` reads it only for the sale's oldest
open refund leg to fill the form in; a missing or unusable row shows the notice
with the journal's method and amount instead. Rows whose journal chain is gone
are swept after `LegJournalRetention`. Till-local like `refund_leg_refunds`:
never synced; ids only, no card data (ADR-0127).
**`fiscal_sign_journal`** (migration 163; ut-docs#7021, ADR-0044 D1 amendment)
is core's till-local record of every `fiscal.sign.ask` the till sent, keyed by
the pre-minted sale id. A row is written (`asked`) before the ask; a refused
write means nothing is asked. A committed sale deletes its row. If
`CompleteSale` fails after the signer answered, the row becomes
`signed_no_sale` and keeps the answer (`outcome`, `evidence_json`,
`receipt_json`), the sanitized `reason`, the amount and actor; an audit row
`fiscal_signed_no_sale` and a keyed Problems item name it. At boot
(`pages.ReconcileFiscalSignJournal`) an `asked` row with no sale becomes
`warned` and every open row raises its Problems item again. Never re-signed
(ADR-0056). A manager marks a row `handled` (PIN, audit); handled rows are
kept, never pruned (the till's only full copy of the signer's answer). The
list shows at most 100 open rows. A provider-backed refund that asked without
an `asked` row (journal write failed) still gets a `signed_no_sale` row when
its return fails. Till-local: no LAN journal, snapshot, bundle or roster; no
card data. A cloud copy for paid shops is a follow-up (ut-docs#8609).

*Attention list, Retry and Resolve (ut-docs#6653 slice 3, Decision 9.6; no
migration, every move is an INSERT in the 9.2 set).* A manager (permission
`refund`) sees the legs whose newest row is `reverse_failed` or `warned`, and refund
legs that are `unknown` (Resolve writes `warned` then `resolved`, under the sale's refund lock), oldest
first, in the Settings -> Payments card "Payments needing attention"
(`GET /ui/settings/payment-attention`, an empty fragment for anyone else and
when the list is empty) and in `GET /api/pay/attempts/attention`, which gains
`legs` and `legs_count` beside the unchanged `attempts`/`count` (`request_id`,
`method`, `amount_minor`, `currency`, `state`, `reason`, masked
`transaction_ref`, `at`; a leg has no sale id). A payment is described once
(ut-docs#7025): a leg whose `request_id` is a listed attempt's key is left out
of `legs` (and of `legs_count`) and appears under `attempts` with an additive
`leg_state` (`warned`/`reverse_failed`). A tap leg whose attempt needs attention
is one card row too: its Resolve posts a `decision` (+ optional `reason`) and
settles the attempt by the same core as `.../attention/resolve`
(`settleAttentionAttempt`: broker first, no silent "not charged", a reason
without the broker), then appends `resolved`/`manager_resolved`, with one
`tap_resolve` audit (`source: settings_card`, `leg_state`) and no
`payment_leg_resolve`. A decision-less Resolve of such a row is refused (409
`choose_outcome`); a decision on a leg with no open attempt is refused (409
`attempt_settled`); the journal write failing after the settle is logged, the
card says so and the leg stays listed as a plain row.
A `warned`/`tap_charged_no_sale` leg (ut-docs#7028) is one card row with one
action: its Resolve posts `decision=charged_refund_at_provider`, with no broker
call (core confirmed the charge before `captured`) and no network. It stamps
the `approved` attempt's reason `charged_no_sale` (`PaymentAttemptRepo.
MarkChargedNoSale`, state unchanged, idempotent; no attempt row = journal-only
close), appends `resolved`/`manager_resolved`, then writes one `tap_resolve`
audit (`outcome: charged_no_sale`, `mode: core_confirmed`, `context:
captured_no_sale`, `source: settings_card`). A `warned`/`tap_approved_no_sale` leg (ut-docs#7391) settles identically, with
`context: approved_no_sale`, and `mode: manager_override` when the attempt's reason
was a manager's override. `not_charged` and no decision are
refused (409). The tap gate is not shut while it is listed. It appears once in
the JSON under `legs` with `reason: tap_charged_no_sale` (or `tap_approved_no_sale`).
**Retry** (`POST /api/pay/legs/retry`, `reverse_failed` only, fresh manager PIN,
audited `payment_leg_retry`) appends a `reversing` row (`PaymentLegJournalRepo.
BeginRetry`, which refuses every other state, so a second Retry while one is
in flight is refused and a journal that cannot be written sends nothing), then
sends exactly one reversal from the row's own amount, tip, reference and reader
on a detached context, then appends `reversed`, or `reverse_failed` with reason
`reversal_failed` / `no_refund_plugin` (no plugin heard the refund: never
`reversed`). n is the number of `reversing` rows of the leg, so the first Retry
is 2: the event id is `reversal:<id>:<n>` and the tap broker key
`refund:reversal:<id>:<n>`. A live reversal always sends `reversal:<id>` and
`:1`, whatever the journal holds, so a re-send of a timed-out first send keeps
the provider's dedupe. A `warned` leg is never re-sent. On an additional till a
refused tap reversal writes `reversing` then `reverse_failed` (reason
`main_till_only`), sends nothing, and Retry there answers 409.
**Check** (`POST /api/pay/legs/check`, ut-docs#6577; `warned`/`till_restarted` only,
fresh manager PIN, audited `payment_leg_check`) asks `payment.<key>.status` where
the plugin declares it. `SettleByStatus` then writes `captured` or `declined` with
reason `status_checked`; a captured leg is reversed once like any other. Boot asks
the same question for `asked`/`unknown` legs and closes only the declined and
cancelled ones; an approved one is warned, and only a manager's Check sends it back. A sale that is cleared,
parked or replaced writes `unknown -> warned` with reason `sale_abandoned` at once. Never for a tap leg,
a refund leg or a leg with any `reversing` row.
**Resolve** (`POST /api/pay/legs/resolve`, `warned` or `reverse_failed`, fresh
manager PIN, audited `payment_leg_resolve`) appends `resolved` with reason
`manager_resolved`; the optional one-line note (200 runes) is in the audit only.
It calls no provider. One Retry or Resolve per leg runs at a time (the tap
resolve's in-flight guard, same key space), the durable backstop being
`BeginRetry`.

**`payment_attempts`** (migration 111; ut-docs#6455, ut-docs#6795, ADR-0198
§6.8) is core's till-local record of one card-present (Tap to Pay) attempt,
keyed by the authorize request id. States: `pending` (written before the
tap), `approved`, `declined`, `cancelled`, `unknown`, `resolved_not_charged`;
only `pending`/`unknown` rows move and they are never pruned. No card data
beyond brand and last four (ADR-0127).

A row **needs attention** when it is `unknown`, or `pending` more than
`AttemptSettleGrace` (60 s) past its `deadline_at` (the collect that owned it
is over and its request has stopped confirming); a `pending` row before that
is in flight and is neither listed nor gating. Boot
(`markOrphanedTapAttempts`, no broker call) turns every `pending` row into
`unknown` with reason `till_restarted`: the basket, tender lock and attempt id
are memory only. Reason `charged_no_sale` marks a row a manager settled as
charged with no sale (state `approved`, refund at the provider; nothing reads
such a row as a sale, and core refuses a tap leg whose key is one, also when
it was settled while that leg's plugin ran). A tap leg the plugin itself reports
as outcome-unknown leaves its row `unknown`, not `pending`, when its request
ends. While any row needs attention for a provider, core
refuses to start another tap payment on that provider (start-failed panel, key
`tap.attention.start_refused`; cash and other methods are never refused by
it, though an unreadable plugin list refuses the tender as authorize would),
except a retry of the register's own locked leg. A manager (permission
`refund`) lists them with `GET /api/pay/attempts/attention` and settles one by
key with `POST /api/pay/attempts/attention/resolve` (`decision`
`not_charged` | `charged_refund_at_provider`, fresh PIN, broker asked first,
audited as `tap_resolve` with `context: needs_attention`; success also appends
`resolved` to the key's `warned`/`reverse_failed` journal leg (or `resolved` with
`attempt_settled_live` to an `unknown`/`asked` one, ut-docs#7390) and the answer
gains `leg_resolved`, a journal failure being logged and leaving the leg listed
without undoing the settle, ut-docs#7025). A key whose journal leg is
`warned` / `tap_charged_no_sale` or `tap_approved_no_sale` (ut-docs#7391) is
settled with no broker call by the #7028 rules (only `charged_refund_at_provider`; `not_charged` answers 409
`charged_no_sale_not_charged_refused`): the answer carries `outcome:
charged_no_sale`, `broker_status: ""` and `state` = the attempt's state, or `""`
when there is no attempt row; the audit has `source: api` (ut-docs#126). The cashier
register's live locked leg is excluded and not resolvable there (its sale
screen owns it), while a self-order kiosk's or table-QR basket's locked leg is
listed and resolvable (it gates the cashier and has no staff panel). No migration: `reason` is
free text.

### 5. Shifts & audit

- `shifts`
- `audit_log`

### 6. Parties & tills

- `customers`
- `users`
- `registers`

### 7. Plugins & shortcuts

- `plugin_catalog`
- `plugins`
- `plugin_entries`
- `plugin_settings`
- `plugin_hooks`
- `plugin_permissions`
- `shortcut_buttons` — `image_path` is legacy: no longer written by this version (ut-docs#6097; an older till in a mixed fleet may still write it, and LAN sync copies it) and not read (ut-docs#6076); the column stays because migrations are append-only (ADR-0100) and LAN sync copies it as plain data. The tile picture is the item's `item_images` thumbnail, then `items.icon`

## ER Diagram

# 1️⃣ Core POS – High-level Overview

```mermaid
erDiagram

    items {}
    item_variants {}
    item_barcodes {}
    item_images {}
    variant_barcodes {}
    tax_codes {}
    categories {}
    brands {}
    stock_locations {}
    inventory {}
    price_history {}

    customers {}
    users {}
    registers {}
    payment_methods {}

    sales {}
    sale_lines {}
    payments {}
    sale_discounts {}
    sale_links {}
    shifts {}
    stock_movements {}
    audit_log {}

    plugin_catalog {}
    plugins {}
    plugin_entries {}
    plugin_settings {}
    plugin_hooks {}
    plugin_permissions {}

    shortcut_buttons {}

    %% Catalog / lookup
    categories ||--o{ categories       : "parent_of"
    categories ||--o{ items            : "category"
    brands     ||--o{ items            : "brand"
    tax_codes  ||--o{ items            : "tax_code"

    items         ||--o{ item_barcodes : "has"
    items         ||--o{ item_images   : "has"
    items         ||--o{ item_variants : "has"
    item_variants ||--o{ variant_barcodes : "has"

    %% Inventory & pricing
    stock_locations ||--o{ inventory   : "stock_at"
    items           ||--o{ inventory   : "stock_for_item"
    item_variants   ||--o{ inventory   : "stock_for_variant"
    items           ||--o{ price_history : "price_for_item"
    item_variants   ||--o{ price_history : "price_for_variant"

    %% Sales & payments
    customers ||--o{ sales             : "places"
    registers ||--o{ sales             : "records"
    users     ||--o{ sales             : "handles"

    sales     ||--o{ sale_lines        : "has_lines"
    sales     ||--o{ payments          : "has_payments"
    sales     ||--o{ sale_discounts    : "has_discounts"
    sales     ||--o{ sale_links        : "links"

    sale_lines ||--o{ sale_discounts   : "line_discounts"
    payment_methods ||--o{ payments    : "via"

    %% Shifts & stock
    registers ||--o{ shifts            : "runs"
    users     ||--o{ shifts            : "opens"

    items         ||--o{ stock_movements : "moved_as_item"
    item_variants ||--o{ stock_movements : "moved_as_variant"
    stock_locations ||--o{ stock_movements : "moves_at"
    sale_lines    ||--o{ stock_movements : "from_line"

    %% Audit
    users ||--o{ audit_log            : "acts_in"

    %% Plugins & shortcuts
    plugin_catalog ||--o{ plugins           : "versions"
    plugins        ||--o{ plugin_entries    : "exposes"
    plugins        ||--o{ plugin_settings   : "configured_by"
    plugins        ||--o{ plugin_hooks      : "hooks"
    plugins        ||--o{ plugin_permissions: "requires"

    items ||--o{ shortcut_buttons      : "shortcut_for"

```
---
# 2️⃣ Catalog & Inventory – Rich Detail

```mermaid
erDiagram

    tax_codes {
        string id
        string name
        int    rate_basis_points
        boolean is_active
    }

    categories {
        string id
        string name
        string parent_id
        int    sort_order
        string icon
        int    sell_screen_hidden
        string updated_at
    }

    brands {
        string id
        string name
    }

    items {
        string id
        string sku
        string name
        string description
        string category_id
        string brand_id
        string unit
        int    base_price
        int    cost_price
        string tax_code_id
        boolean is_active
        boolean is_weighed
        string created_at
        string updated_at
    }

    item_barcodes {
        string barcode
        string item_id
        string barcode_type
        boolean is_primary
    }

    tags {
        string id
        string label
        string tag_key
        string created_at
    }

    item_tags {
        string item_id
        string tag_id
        int    position
    }

    item_images {
        string id
        string item_id
        string role
        string path
        int    sort_order
    }

    item_variants {
        string id
        string item_id
        string sku
        string name
        int    price
        int    cost_price
        boolean is_active
        string updated_at
    }

    variant_barcodes {
        string barcode
        string variant_id
        string barcode_type
        boolean is_primary
    }

    stock_locations {
        string id
        string name
    }

    inventory {
        string id
        string item_id
        string variant_id
        string location_id
        float  quantity
        float  reorder_level
        string updated_at
    }

    price_history {
        string id
        string item_id
        string variant_id
        int    price
        string starts_at
        string ends_at
    }

    stock_movements {
        string id
        string item_id
        string variant_id
        string location_id
        string sale_line_id
        string type
        float  quantity
        int    cost_price
        string created_at
    }

    %% Relationships

    tax_codes  ||--o{ items         : "tax_code"
    brands     ||--o{ items         : "brand"
    categories ||--o{ items         : "category"
    categories ||--o{ categories    : "parent_of"

    items         ||--o{ item_barcodes    : "has_barcode"
    items         ||--o{ item_tags        : "carries"
    tags          ||--o{ item_tags        : "attached_as"
    items         ||--o{ item_images      : "has_image"
    items         ||--o{ item_variants    : "has_variant"
    item_variants ||--o{ variant_barcodes : "has_barcode"

    stock_locations ||--o{ inventory      : "stock_at"
    items           ||--o{ inventory      : "stock_for_item"
    item_variants   ||--o{ inventory      : "stock_for_variant"

    items         ||--o{ price_history    : "price_for_item"
    item_variants ||--o{ price_history    : "price_for_variant"

    stock_locations ||--o{ stock_movements : "moves_at"
    items           ||--o{ stock_movements : "item_movement"
    item_variants   ||--o{ stock_movements : "variant_movement"

```
---
# 3️⃣ Sales, Cash, Customers & Audit – Rich Detail
```mermaid
erDiagram

    customers {
        string id
        string name
        string phone
        string email
        string address
        string loyalty_no
        string created_at
        boolean is_sample_data
        string phone_e164
        string notes
    }

    users {
        string id
        string username
        string display_name
        string role
        string pin_hash
        boolean is_active
    }

    stock_locations {
        string id
        string name
    }

    registers {
        string id
        string name
        string location_id
        boolean is_active
    }

    payment_methods {
        string id
        string name
        string type
        boolean is_active
        int    sort_order
    }

    items {
        string id
        string name
    }

    item_variants {
        string id
        string item_id
        string name
    }

    sales {
        string id
        string receipt_no
        string status
        string sale_type
        string register_id
        string cashier_id
        string customer_id
        string currency
        int    subtotal
        int    discount_total
        int    tax_total
        int    total
        int    rounding
        string created_at
        string completed_at
        string voided_at
    }

    sale_lines {
        string id
        string sale_id
        int    line_no
        string item_id
        string variant_id
        string name_snapshot
        string sku_snapshot
        string barcode_snapshot
        float  quantity
        int    unit_price
        int    line_discount
        int    tax_rate_bp
        int    tax_amount
        int    total_before_tax
        int    total_after_tax
    }

    payments {
        string id
        string sale_id
        string method_id
        int    amount
        string currency
        string reference
        int    change_given
        string paid_at
    }

    sale_discounts {
        string id
        string sale_id
        string line_id
        string type
        int    value
        int    amount
        string reason
    }

    sale_links {
        string id
        string sale_id
        string original_sale_id
        string reason
    }

    shifts {
        string id
        string register_id
        string cashier_id
        string opened_at
        string closed_at
        int    opening_cash
        int    closing_cash
        int    expected_cash
        string note
    }

    stock_movements {
        string id
        string item_id
        string variant_id
        string location_id
        string sale_line_id
        string type
        float  quantity
        int    cost_price
        string created_at
    }

    audit_log {
        string id
        string actor_id
        string entity_type
        string entity_id
        string action
        string data_json
        string created_at
    }

    %% Relationships

    stock_locations ||--o{ registers : "has"
    registers       ||--o{ sales     : "records"
    users           ||--o{ sales     : "cashier"
    customers       ||--o{ sales     : "customer"

    sales     ||--o{ sale_lines      : "has_lines"
    sales     ||--o{ payments        : "has_payments"
    sales     ||--o{ sale_discounts  : "has_discounts"
    sales     ||--o{ sale_links      : "links"

    sale_lines ||--o{ sale_discounts : "line_discount"
    payment_methods ||--o{ payments  : "via"

    registers ||--o{ shifts          : "has_shifts"
    users     ||--o{ shifts          : "opens"

    items         ||--o{ sale_lines  : "line_item"
    item_variants ||--o{ sale_lines  : "line_variant"

    stock_locations ||--o{ stock_movements : "at"
    items           ||--o{ stock_movements : "item_movement"
    item_variants   ||--o{ stock_movements : "variant_movement"
    sale_lines      ||--o{ stock_movements : "from_line"

    users ||--o{ audit_log          : "actor"

```
---
# 4️⃣ Plugins & Shortcuts – Rich Detail
```mermaid
erDiagram

    plugin_catalog {
        string id
        string version
        string name
        string description
        string author
        string website
        string repository_url
        string runtime
        string entrypoint
        string package_url
        string sha256
        string signature
        int    size_bytes
        string min_pos_version
        string max_pos_version
        string api_version
        string tags_json
        string capabilities_json
        string published_at
        boolean is_deprecated
    }

    plugins {
        string id
        string name
        string version
        string install_state           %% 'pending'|'installed'|'revoked' (009-marketplace)
        string description
        string author
        string website
        string entrypoint
        string runtime
        string installed_from_url      %% Marketplace URL or 'file://' for manual imports
        string installed_sha256        %% SHA256 checksum for integrity verification
        boolean is_active              %% Enable/disable control (Phase 5)
        string trust_level             %% 'untrusted'|'trusted'|'verified' (marketplace trust tier)
        string installed_at
        string updated_at
    }

    plugin_entries {
        string id
        string plugin_id
        string type
        string key
        string label
        string icon_path
        int    sort_order
        boolean is_active
        string parent_page_key
        string menu_group
        string route
        string target_action
        string trigger_event
        string config_json
        string created_at
        string updated_at
    }

    plugin_settings {
        string id
        string plugin_id
        string key
        string value_json
        string scope
        string scope_id
        string updated_at
    }

    plugin_hooks {
        string id
        string plugin_id
        string event
        string action
        int    priority
        boolean is_active
        string config_json
    }

    plugin_permissions {
        string id
        string plugin_id
        string permission
        boolean granted
    }

    items {
        string id
        string name
    }

    shortcut_buttons {
        string barcode
        string item_id
        string label
        string image_path "legacy: unread; no longer written (ut-docs#6097, #6076)"
        string updated_at
    }

    %% Relationships

    plugin_catalog ||--o{ plugins           : "version_of"
    plugins        ||--o{ plugin_entries    : "exposes"
    plugins        ||--o{ plugin_settings   : "configured_by"
    plugins        ||--o{ plugin_hooks      : "hooks"
    plugins        ||--o{ plugin_permissions: "requires"

    items ||--o{ shortcut_buttons          : "shortcut_for"

```


## Promotions

- Table: `promotions(code TEXT PK, type TEXT CHECK type IN ('amount','percent') DEFAULT 'amount', value INTEGER, description TEXT, starts_at TEXT, ends_at TEXT, customer_id TEXT FK customers.id, is_active INTEGER, is_sample_data INTEGER)`
- Purpose: store coupon/promotion codes redeemable at checkout; `value` is minor units for `type='amount'` or basis points (e.g., 1000 = 10%) for `type='percent'`; optional `customer_id` for targeted promos; `starts_at`/`ends_at` bound validity.
- Seeds (001_init.sql): PROMO50 (50p), PROMO500 (£5), DISC10 (10% off) — respecting `type`. **Opt-in as of migration 038 (ut-docs#567)**, same as the demo catalogue (migration 036): not present on a fresh install unless the setup wizard's sample-data checkbox is ticked, flagged `is_sample_data = 1` when seeded, removable from Settings → Data alongside the demo customers and catalogue. `customers` gets the same `is_sample_data` column and the same opt-in/removal treatment for its 3 seeded demo rows (Alice Carter/Ben Singh/Chloe Martin).
- Usage: POS scan/discount endpoint checks active promotions (optionally matching customer) before applying barcode prefixes; basket carries `customer_id` for targeted promos.
- Constraints: no negative amounts; inactive/expired codes ignored; percent promos should cap discounts to avoid negative totals.

## Customers — phone_e164 and notes (ut-docs#3200, ADR-0131)

- Columns (migration 069): `phone_e164 TEXT` (indexed) and `notes TEXT`. Both are personal data: they travel to LAN replicas with the rest of the row (admin sync), are blanked on a replica's erased-customer shell (`scrubOnRetire`), and never go to the cloud.
- `phone_e164` is `internal/phonenumber.Normalise(phone, store.country)`: `'+<digits>'` (E.164); the bare digits when the phone can't be normalised; `''` when there is no phone; `NULL` = not computed yet. A trigger resets it to `NULL` when `phone` changes on its own.
- `POSRepo.BackfillCustomerPhoneE164` fills `NULL` rows in chunks, in the background after start-up on every till (main and replica); when `store.country` differs from the per-till marker `customers.phone_e164_region` it recomputes every row first. Idempotent.
- `POSRepo.LookupCustomersByPhone` (caller ID): every non-erased customer whose `phone_e164` equals the caller's normalised number, else matches on the trailing 9 digits; at most 10, by name, each with its last 5 completed sales (date, total, line count). Rows still `NULL` are normalised in Go, so the lookup is right before the back-fill finishes. Migration 069 also adds `idx_sales_customer_id` for the last-5-sales query.
- The Customers page (`/customers`, ut-docs#7946) reads customers, their visits (`sales` UNION `sales_archive`, with lines from `sale_lines` and `sale_lines_archive`) and writes `notes` on the main or a standalone till only (the 023 trigger bumps `sync_admin_version`; an additional till refuses with 409). A return (refund page, no `customer_id` of its own) is shown through its `sale_links`/`sale_links_archive` row to one of the customer's sales. Migration 145 adds `idx_sales_archive_customer_id`, `idx_sale_lines_archive_sale` and `idx_sale_links_archive_original`, which the page's last-visit and history reads need (the archive twins had neither; it also speeds `EraseCustomer`'s archive unlink). The notes text is never logged or put in the audit payload.

## Customers — sealed import (ut-docs#4748, ADR-0168 §5)

- Migration 087: `customers.postcode TEXT` (personal data like the rest: syncs to replicas, blanked on an erased shell), expression indexes on `lower(email)` and the postcode without spaces in upper case, `import_source_links.baseline_hash` / `erased_at`, and the main-till-only tables `customer_import_salt` (one random salt that never leaves the till) and `customer_erasure_hashes` (salted email/phone hashes of erased customers). None of the new tables syncs.
- `internal/customerimport.Apply` applies one sealed `import_customers` chunk (at most 200 rows, 64 KiB) in one transaction: tombstoned link, then link, folded email, `phone_e164`, name + postcode only when exactly one customer fits; two candidates are `ambiguous_match`, an email and a phone naming different people `conflicting_match`; empty fields are filled, a differing field is kept and reported as row number + field name only; `force_fields` overwrites exactly the fields it names; each link stores a salted hash of the fields last imported, so the same rows again change nothing. A row's name is held to `data.CheckSingleLineName`, the till's admin rule (no line break, tab, control, U+2028/2029 or invisible format character except the RTL marks, ZWNJ/ZWJ and balanced isolates); such a row comes back `invalid_fields` naming `name` (ut-docs#5861).
- `POSRepo.EraseCustomer` writes the suppression hashes and turns the customer's import links into tombstones in its own transaction; a later import skips that person and counts `erased_on_till`. A customer erased with neither an email, a phone nor an import link leaves nothing to match on.
- The directive (`import_customers`: `job_id`, `chunk_index`, `sealed`) is main-till only; the seal is HPKE to the directive key with info `universaltill/import-customers/v1` and AAD store, directive id, type, job id and chunk index (`directivekey.CustomersAAD`). No customer value is logged or audited: audit rows and the result carry ids, counts and field names.
- Every till creates and reports its own directive key, a back-office-mode replica included once it holds a valid `sync.till_role` (ut-docs#7970: its check-in then sends `till_role`, and ut-cloud excludes it from main-till seal targets; until its first admin pull records the role it reports and creates none) (`directive_key` in the check-in carries the public half only; the private key stays in `secrets/directive-x25519.key`, never rotated by demote or promote). Only the main till opens main-till seals; a replica holding a key still skips and refuses those types. `set_till_plugin_setting` and `run_plugin_action` are any-till, device-targeted directive types (like `rename_till`, `print_report`, `kiosk_unlock`); this build does not apply them and answers `failed` (ut-docs#7436 slice 2).

## Store claimed signal from the cloud (ut-docs#3532, ADR-0060 amendment 2026-11)

The entitlement block (ADR-0060 §3; a 402 `plan_required` body's block too)
may carry `claimed`, a JSON boolean: `true` when the store has an owner. Only
the boolean crosses; never the owner's identity. The till uses it only to word
a rejected credential ("pair this till again" vs "register as a new store"),
never as a sale gate or a modal.

- **Cache (settings, per-till `entitlement.` family).** `entitlement.claimed`
  = `true` | `false`, written by `entitlement.Block.Values` **only** when the
  block carries a JSON boolean. Absent, `null` or a wrong type writes nothing
  and never rejects the block, so the last value stands; nothing clears it. No
  row means "never told". Read through `entitlement.StoreClaimed`
  (`known` only for exactly `true`/`false`).
- **Reader.** `pages.storeHasOwner` returns the cached value when known (it
  overrides the plan inference both ways); otherwise it falls back to the older
  inference from `entitlement.plan` / `subscription_status`, so an older cloud
  changes nothing.
- **Replicas.** `entitlement.Cached` relays `claimed` on the vouch answer
  (`omitempty`; omitted when the main till was never told). The replica
  writes it only when relayed and only under the existing
  newer-confirmation-wins rule; an older replica ignores the field.

## Shop currency from the cloud (ut-docs#4539, ADR-0163 amendment 2026-10-16)

A store born on my. has a currency the cloud set. The `POST /v1/stores/sync`
response's entitlement block (ADR-0060 §3; a 402 `plan_required` body's block
too) then carries `currency` (ISO 4217) and `currency_decimals`; a
till-born store's block omits both.

- **Cache (settings, per-till `entitlement.` family, written with the rest of
  the block by `entitlement.Block.Values`).** `entitlement.shop_currency`:
  three upper-case ASCII letters, or `''` when the block has none or a
  malformed one (never an error). `entitlement.shop_currency_decimals`:
  `0`..`4` as a string, or `''`; informational only, the till's own currency
  table decides.
- **Adopted marker.** `entitlement.shop_currency_adopted` (per-till): the
  shop value this till last adopted by itself. Written by the till, never by
  the block, so each shop value is adopted at most once and a manager's later
  choice is never overridden.
- **Reconcile** (`pages.reconcileShopCurrency`, the `cloudsync.Hooks.ShopCurrency`
  hook, after every tick that reached the cloud). Main till only. With no
  completed or voided sale, no sale in progress (cashier/kiosk/self-order
  basket lines, parked sales), a code this build knows and a shop value not
  adopted before, it writes `store.currency`, `store.currency_confirmed =
  true` and the marker in one `SetMany`, and audits `settings` /
  `store.currency` / `currency_adopted_from_cloud` with `{from, to}` as actor
  `system`. Otherwise a mismatch stays: an open problem keyed
  `cloud.shop_currency_mismatch` (reported to my.) and, for managers, the
  status chip `GET /ui/shop-currency-chip`. Both clear once the two match.
  Replicas follow the main till's `store.currency` through the primary-wins
  settings pull (ADR-0011 §5).

## Cloud catalogue pull — cloud_links (ut-docs#4463, ut-docs#4491, ut-docs#4521, ut-docs#4522, ADR-0162 §4)

On a paid store whose catalogue the cloud masters, the **main till** pulls the
cloud's catalogue feed (ut-docs `reference/contracts/cloud-catalog-feed.md`,
`GET /v1/stores/catalog`) and applies it through its own repositories
(`internal/catalogpull`, called from `internal/cloudsync`'s tick).

- **When.** Only when all hold: this till is the main till (no
  `sync.primary_url`), the cached `entitlement.catalog_master` is exactly
  `cloud` (the sync response's entitlement block; anything else reads as
  `till`), and this tick's check-in POST reached the cloud (a 304 check-in
  means nothing changed). A pull failure is logged and retried on the next
  trigger; it never fails the check-in and never touches the sale path.
  Replicas get the result over LAN admin sync like any other catalogue edit.
- **Tables (migration 082; the links are mirrored read-only to replicas since
  ut-docs#7183, migration 147; the other tables stay main-till only).**
  `cloud_links(entity, cloud_id, local_id, version, gen, updated_at, PK(entity, cloud_id))`
  maps a cloud row to its local record (index on `(entity, local_id)`); a
  cloud-created row's local id is its `cloud_id`. `gen` is the resync
  generation that last saw the row. The main till serves the mapping as its own bundle, `GET
  /api/sync/cloud-links` (`entity, cloud_id, local_id, version, base`; `gen`
  and `echo_version` stay per till), and a replica mirrors it
  (`SyncCloudLinksRepo`, ADR-0162 §4 amendment 2026-12-10). The main encodes the answer once per fingerprint and sends it gzip-compressed when asked (Accept-Encoding); a bundle over 20k links or 8 MiB logs a warning at most hourly (ut-docs#8088 F5). Every change still re-sends the full set. `cloud_apply_failures(entity, cloud_id,
  version, reason, at)` keeps the latest refusal per cloud row until a later
  version of it applies. `cloud_retired(entity, local_id, cloud_id,
  retired_at, PK(entity, local_id))` (migration 083, ut-docs#4522) lists
  option sets a tombstone could only retire; see Tombstones.
- **State (settings, per-till `cloudsync.` family).**
  `cloudsync.catalog.cursor` (highest version fully applied),
  `cloudsync.catalog.applier_version` (a stored value below the code's
  `catalogpull.ApplierVersion` resets the cursor to 0 — a full re-pull),
  `cloudsync.catalog.gen` and `cloudsync.catalog.resync_gen` (a resync in
  progress).
- **Apply.** Pages are applied in transactions of at most 100 rows, one
  savepoint per row. The cursor is written in the chunk's transaction and only
  at a version boundary, so a crash re-applies at most one version, which is
  idempotent. A row the till's validation refuses keeps the till's previous
  version, is recorded in `cloud_apply_failures` (and logged), and the cursor
  still moves past it. An error that is not a refusal — the context ending,
  a SQLite failure other than a constraint (`data.IsStorageError`), a failed
  savepoint, a hook such as the live-basket check failing — aborts the chunk
  with the cursor unchanged and records nothing. A page with more rows than
  the requested limit is refused unless all its rows share one version (the
  contract's one oversized case).
  **Order within a version.** A version group (one cloud transaction, always
  whole) is applied in dependency order, not the feed's kind/`cloud_id`
  order: tax codes, then modifier groups, then option sets, then categories
  with a parent named in the group before its children, then items, then
  item variants, then option-set tombstones (so a set deleted with its
  last use is unused by then, ut-docs#4522), then item barcodes, then every
  other kind. A row refused on its first attempt is applied once more at the
  end of its group and only then recorded: an option or value moved between
  groups or sets in one cloud transaction is refused by whichever side
  applies first (ut-docs#4522). The cursor moves to a version only once all
  its rows, retries included, are applied. The order is settled over
  the whole group before it is cut into chunks. A parent cycle falls back to
  feed order and is refused by the normal validation. A reference
  (`parent_cloud_id`, `category_cloud_id`, `tax_code_cloud_id`, a variant's or
  barcode's `item_cloud_id`, a barcode's `variant_cloud_id`, and every id
  in `modifier_group_cloud_ids`, `modifier_opt_out_cloud_ids`,
  `option_set_cloud_ids`) to a row of that kind that has no link yet — in an
  earlier version or earlier in its group — refuses the row. An unlinked local row whose id equals the `cloud_id` is adopted
  (updated and linked; its audit row says `created: false`).
  **Seed rows (ut-docs#4494).** A fresh till runs the setup wizard before it
  can be paired, so it already holds migration 001's tax codes and the
  wizard's gift voucher item. An unlinked `tax_code` row whose (trimmed) name
  equals exactly — BINARY, as the UNIQUE constraint compares — the name of a
  seed tax code (`data.SeedTaxCodeIDs`: `tax_std`, `tax_red`, `tax_zero`) that
  no `tax_code` link points at is applied onto that seed row and linked
  (audit `adopted_seed: true`, `created: false`); from then on it is an
  ordinary linked row (a tombstone or prune deactivates it). Any other local
  row of the same name, or a seed row already linked, still refuses the row
  (general adoption is ut-docs#4465). After a run that applied at least one
  row, the seeded gift voucher item is retired
  (`POSRepo.RetireSeededGiftVoucherItem`, ut-docs#4399's rules: another active
  gift voucher item exists, the seeded one is untouched and unused) unless the
  live baskets hold it or their check fails — then the next applying run
  retries. Best-effort, after the last commit; a removal counts as a change.
  Applied kinds: `tax_code`, `category`, `item`, `modifier_group`,
  `option_set` (applier version 2, ut-docs#4491), `item_variant`,
  `item_barcode` (applier version 3, ut-docs#4521); version 5 re-pulls so
  every item base holds `is_weighed`, `age_restricted` and the net-quantity
  pair (ut-docs#6082/#6202). Every other kind is
  skipped, cursor advancing: `layout`, `staff`, `setting` (ut-docs#4492),
  and any unknown kind. Each applied
  row writes an `audit_log` row (`actor system`, action
  `cloud_catalog_<kind>_saved|deleted|deactivated`).
- **Fields.** `tax_code`: name, rate_basis_points, takeaway_rate_basis_points
  (null = no override), active. `category`: name, parent_cloud_id (null = top
  level), sort_order, color, icon (null = clear), sell_screen_hidden, active
  (deactivating refuses while active items are in it). `item`: name, sku and
  unit (blank = keep), description (null = clear), price_minor,
  category_cloud_id / tax_code_cloud_id (null = clear), active, is_weighed,
  stock_untracked, age_restricted, color, icon, item_type, sell_screen_hidden,
  sell_screen_removed, net_quantity_value/unit (both null = clear).
  **Till-owned fields** (`tillOwnedFields` in `internal/catalogpull/base.go`,
  ut-docs#6072): the cloud has no write path for an item's unit, color,
  item_type, stock_untracked, sell_screen_hidden, sell_screen_removed and its
  three link lists, nor a category's color, sell_screen_hidden and
  modifier_group_cloud_ids, but the feed always carries them at the cloud's
  defaults. On a row the till already has (one with a `cloud_links` entry) —
  a pull, an upload answer, a conflict answer, a resync or an applier re-pull
  — they are not applied, so the till's values survive. A create applies them
  as served. When the cloud gains a write path for one, it leaves that set
  and the till release **promotes** it: a migration sets every linked row's
  base for the field to the cloud's default and marks each row whose local
  value differs, so the first upload seeds the cloud and the pull keeps the
  till value meanwhile (no `ApplierVersion` bump: a re-pull without those
  marks would reset till values). A replica never marks, so
  `POST /api/sync/promote` re-runs that mark-and-seed step for each promoted
  field (`data.promotedUploadFields`, ut-docs#6240), after it has dropped the
  open marks the replica inherited from its main till (ut-docs#6242, below), so
  the icon marks are opened fresh. `icon` (item and category) is mastered
  since contract 1.2.0 (ut-docs#6071, migration 103): its value is the raw
  stored icon id, applied as served on a create, a mastered change or clear,
  and kept on a linked row while its upload is pending.
  `modifier_group`: name, required, min_select, max_select, sort_order (the
  group row's own legacy column; not negative), active, options — the full
  ordered option set `[{id, name, price_delta_minor, active}]` (an option left
  out is deleted; an absent option `active` means active; each `id` must be a
  UUID and becomes the option's local id) — with `save_modifier_group`'s rules
  (0 ≤ min ≤ max ≤ 50, required needs min ≥ 1, unique name among active
  groups, 1–128-character option names, price change 0–999 999 999).
  `option_set`: name (unique), active, values — the full ordered value list
  `[{id, value}]` (UUID ids; a value left out is deleted, its generated
  variants stay) with `save_option_set`'s rules.
  **Link lists** — category `modifier_group_cloud_ids`; item
  `modifier_group_cloud_ids`, `modifier_opt_out_cloud_ids`,
  `option_set_cloud_ids` — are each the whole ordered set: absent keeps the
  till's links, `[]` clears them (on a create; on an update only once the
  cloud masters the lists, see Till-owned fields), `null` refuses the row (the contract's lists
  are never null), and every id must resolve through `cloud_links`. Applying
  an item's option sets never generates variants (they arrive as their own
  rows, ut-docs#4521). The same holds for `options` and `values`: absent
  keeps, `null` refuses.
  `item_variant` (`SaveVariantTx`, `save_item_variant`'s rules): item_cloud_id
  (required on every row; a variant never moves to another item), name, sku
  (blank = keep; blank on create generates a `VAR-` code), price_minor (not
  null), active, retired_with_item (stored only on an inactive variant), and
  option_value_cloud_ids — the variant's whole `item_variant_options` set
  (absent keeps, `[]` clears, `null` refuses; at most two ids, each an
  option value already on this till — its local id is its cloud id — and at
  most one per option set; a value of a set the item no longer uses is kept
  as provenance).
  `item_barcode` (`PutBarcodeTx`, one row per barcode, written whole):
  barcode and item_cloud_id required, variant_cloud_id null = an item
  barcode (else a variant of that item), is_primary (true demotes the
  owner's other primary). `barcode_type` is not read: the till resolves the
  code against the shop's enabled symbologies as `save_item` does (ADR-0059
  §3). The link's local id is the owner and stored key
  (`item:<id>:<key>` / `variant:<id>:<key>`), so a changed code, a move or a
  tombstone removes the barcode only from the owner the row put it on. A code
  another item or variant holds, a code another barcode row's link already
  names, or a 21st barcode on one owner refuses the row. A page's codes are
  resolved before its first transaction (resolving reads settings through
  the pool; a settings read failure aborts the chunk rather than refusing).
- **Tombstones** use the delete rules: an item that was ever sold, has stock
  history, is on a quick button, in a parked or live basket, is deactivated;
  otherwise deleted (`delete_item`'s rule). A category is soft-deleted
  (`DeleteCategoryMoving`); a tax code is deactivated. A modifier group is
  deleted with `delete_modifier_group`'s cascade (options, item and category
  links, opt-outs; past sales keep their snapshots). An option set is deleted
  when no active item has it applied (`delete_option_set`'s rule), else
  retired (ut-docs#4522): deactivated and renamed to free its UNIQUE name
  (`Size (1a2b3c4d)`; retiring again keeps the name), so a later cloud set of
  that name applies, and recorded in `cloud_retired`. Every chunk commit
  retries those deletes: a set no active item uses any more is deleted
  (audit `retired: true`); one reactivated on the till, or already gone, only
  loses its record. A variant is deactivated, never deleted; a
  barcode is removed (one never pulled is a no-op). The link is removed. A resync's prune uses the
  same rules for every kind.
- **409** `catalog_master_till` / `catalog_adopting` and **401/403** (e.g.
  `device_credential_required`) stop the pull with the cursor unchanged and
  no error; a 401/403 is logged at Warn once, then at Info until the feed
  accepts the credential again.
  **410 resync** starts a new generation from cursor 0. When the full pull
  reaches `high_water`, the till fetches once more at `since=high_water`:
  only an empty page with the same `high_water` confirms it, and then every
  link with an older generation goes through the tombstone rules. Any other
  answer is applied as a normal page and the prune waits for a later run
  (`resync_gen` stays set), so on a feed written without pause the prune
  waits for a quiet run; stale links only linger meanwhile. A crash
  mid-resync still prunes at the end. The prune spares a link whose create
  is not accepted yet (version 0) and any row with an outbox mark: they
  upload first (ut-docs#4464, below). Not yet built: reporting refusals
  back to the cloud as `apply_failed` (ut-docs#4493).

## Stock on-hand upload — stock_upload_outbox (ut-docs#4763, ADR-0169 §8)

The main till masters stock (ADR-0036); the cloud keeps a read-only
`StockLevelMirror` so its allocation engine can push `stock.set` to sales
channels. `internal/stockupload` uploads the rows whose quantity changed;
`internal/cloudsync` (`stock_upload.go`) decides when and who.

- **Tables (migration 091, main-till bookkeeping, never LAN-synced).**
  `stock_upload_outbox(seq AUTOINCREMENT, item_id, variant_id, location_id, marked_at, attempts, retry_after)`
  — one mark per inventory row, unique on (item, variant, location), so it
  never outgrows `inventory`; `stock_upload_state(one, stream_id, started_at, rotated_at)`
  — this till's stream id (a UUID naming its sequence) and when it began.
- **Marks are written by triggers** on `inventory` (insert, and update of
  `quantity` to a different value), in the same transaction as the write —
  a sale, receipt, count, import, directive or LAN correction alike. A
  re-mark replaces the row's mark under a fresh, higher `seq` (the till's
  movement sequence). They run on every till, replica or not; only the main
  till of a cloud-master store sends them. A deleted inventory row leaves no
  mark. The migration marks every existing inventory row once.
- **Upload:** `Pending` joins mark, inventory and `cloud_links` in one
  statement (quantity and `seq` always agree). A row whose item (and variant)
  has no cloud link waits. The quantity is sent as integer thousandths
  (`on_hand_milli`, stock is kept to three decimals), clamped to +/- 10^12;
  no float leaves the till. 500 rows per request, up to 20 requests per run,
  a run bounded to 60 s. The inventory join uses `IS` so it probes
  `ux_inventory_item` (a `COALESCE(..) = COALESCE(..)` join scanned inventory
  once per mark: 12.9 s at 20,000 rows; `TestStockUploadQueriesUseTheInventoryIndex`
  pins the plan). The cloud answers per row (`applied`, `stale`, `rejected`); a
  mark is removed by its exact `seq`, so a sale made while the request was in
  flight stays owed. Nothing is removed on a transport error or a refusal.
  Poison control: a row whose cloud id is not a UUID, or whose location id the
  cloud would refuse, is dropped before sending (logged by code); a batch the
  cloud refuses with a 400 is bisected and only the single refused row dropped
  (only if some part of the batch was accepted: a refusal of the whole request
  keeps every mark); `rejected unknown_item` keeps the mark and retries up to 5
  times, 15 min x attempt apart (`attempts`, `retry_after`), then drops it with
  a log code. Orphan marks (inventory row gone) are purged in chunks of 1000
  once nothing is left to send.
- **When:** at the end of every check-in that reached the cloud (any tier,
  after the catalogue pull/upload); on the realtime tier also from a loop that
  wakes every 5 s, so a burst of sales is one request. Failures back the loop
  off (30 s up to 5 min); it only starts a run when a mark is sendable (has an
  inventory row and cloud links, and is not waiting out a retry delay), so marks
  that can never be sent do not keep it dialling. **Who:** no `sync.primary_url`, cached
  `catalog_master` = `cloud`, complete cloud enrolment. Never a sale gate.
- **Self-heal:** a `stale` answer whose `stored_seq` is above the row's own
  `seq`, or a stale answer coded `older_stream`, means this till's sequence
  restarted below the cloud's or the cloud holds a newer stream; the till
  rotates the stream (new `stream_id`, `started_at` strictly later), re-marks
  everything, and the cloud replaces its rows only for a stream that started
  later than the stored one (so a delayed request of an old stream changes
  nothing). The request carries `stream_started_at`. A staged backup restore
  rotates the stream at boot (`app.rotateStockStreamAfterRestore`), so the
  mirror is re-sent in full instead of waiting for each row to change.
  An `older_stream` answer is never acknowledged: at most one rotation per Run
  and per 30 minutes (`stock_upload_state.rotated_at`), then the Run fails
  (`stock_upload_stream_conflict`, marks kept, backoff). A stream start more
  than a minute in the future is reset to now.
- Endpoint and payload: ut-cloud `docs/api-reference.md`,
  `POST /api/v1/stores/stock/levels`.

## Cloud catalogue upload — cloud_outbox (ut-docs#4464, ADR-0162 §5)

The main till of a cloud-master store uploads its own catalogue edits
(`internal/catalogpull` `Push`, contract ut-docs
`reference/contracts/cloud-catalog-changes.md` 1.2.0), every tick **before**
it pulls (`internal/cloudsync` `pullCloudCatalog`).

- **What uploads (1.2.0):** items (`name`, `description`, `sku`,
  `price_minor`, `category_cloud_id`, `tax_code_cloud_id`, `active`,
  `is_weighed`, `age_restricted`, `net_quantity_value`, `net_quantity_unit`,
  `icon` (the raw stored icon id, `""` = none; a malformed stored id is never
  uploaded, ut-docs#6071), and the whole item-level `barcodes` set; the net-quantity pair always
  uploads together — a change to either half sends both, ut-docs#6082/#6202),
  categories (`name`, `parent_cloud_id`,
  `sort_order`, `active`, `icon`), tax codes (`name`, `rate_basis_points`,
  `takeaway_rate_basis_points`, `active`). Other kinds and fields are not
  uploaded yet (the cloud's write path does not take them); a pull still
  overwrites them.
- **Tables (migration 084, main-till only, never LAN-synced).**
  `cloud_outbox(id, entity, local_id, created_at, change_id, body, sealed_at, seal_seq)`
  — one open mark per row (partial unique index), sealed marks in
  `seal_seq` order; `cloud_outbox_suppress(one)` — a flag row that exists
  only inside the pull's own write transaction. `cloud_links` gains `base`
  (JSON of the uploadable fields the till last adopted from the cloud) and
  `echo_version`. Migration 102 widens the item update trigger to the four
  1.1.0 item columns and fills them into existing item bases from the local
  row (a base that is not valid JSON is left alone). Migration 103
  (ut-docs#6071) widens the item and category update triggers to `icon`, sets
  every linked base's `icon` to `""` (what the cloud holds: it never wrote
  the column) and marks each linked row whose local icon is set, where the
  trigger would mark; applier-3 links without a base get the same from
  `seedBases`.
  A replica holds a byte copy of the main till's `cloud_outbox` and push hashes
  from the join (it never marks or pushes). `POST /api/sync/promote`
  (`SettingsRepo.PromoteReplica`, ut-docs#6242) deletes the open marks (the
  main uploads those itself; kept they would freeze drifted fields and upload
  a stale before/after), keeps the sealed ones (replayed idempotently by
  `change_id`) and drops `cloudsync.snapshot_hash` and
  `cloudsync.order_tracking_hash`, only when `sync.primary_url` was set.
  `cloud_links` and the `cloudsync.catalog.*` cursor are kept. Since
  ut-docs#7183 a replica mirrors the main's `cloud_links` read-only
  (`GET /api/sync/cloud-links`, fetched before the admin bundle and applied
  after it; a main that does not answer that GET at all ends the pull tick
  there as unreachable, with no second wait on the admin GET, ut-docs#8088),
  so a promoted till holds the link of every row the main created
  and uploaded after the join. Trade-off: an
  edit the main made offline and never uploaded before it died goes with its
  mark; recovering it is ut-docs#6241.
- **Marks are written by triggers** on `items`, `item_barcodes`,
  `categories` and `tax_codes` (insert, delete, update of an uploadable
  column), in the same transaction as the write, whatever path wrote it.
  They fire only while `entitlement.catalog_master` is `cloud` or
  `adopting`, only on the main till (no `sync.primary_url`), and never
  while the suppress flag exists (the pull and the upload's answer insert
  it first and delete it before commit; SQLite's one writer keeps it
  invisible to everyone else). `Push` removes a flag ever committed.
- **Seal:** a mark becomes a change — the fields whose local value differs
  from `base`, `before` = base — stored on the mark with a new `change_id`
  and re-sent unchanged until answered. Nothing differs → the mark is
  dropped. A row the cloud never had is a `create` under a cloud_id the
  till mints and links at once (version 0); a referenced row with no
  cloud_id is sealed first. A local delete of a linked item is a `delete`
  carrying the whole base. A local hard delete of a linked category or
  tax code (the demo-data removal) is an `update` of `active` to `false`,
  since the till never deletes either kind (nothing to send when the base
  is already inactive; ut-docs#4623). An open mark is never sealed or dropped while
  a sealed mark of the same row is unanswered (in flight): it seals once
  that answer has moved the base. A change whose `created_at` is older
  than 30 days when it is sent (first or re-sent) uploads `stale`.
- **Answers** apply in one suppressed transaction: `accepted` → the
  answer's current rows apply and become the base, the version is kept as
  `echo_version` (the feed's row at it is skipped); `conflict` → the cloud's
  current row overwrites the edit; no current row → the local row goes
  through the tombstone rules; `rejected` (`cloud_id_unavailable`) → the
  create is re-minted; `retry` → sent again. An answer to a create or
  update of an item the till deleted meanwhile is not applied: the link
  takes the cloud's row as base and version, and the delete uploads.
- **The pull is field-wise:** a row with a mark keeps the fields whose local
  value differs from its base; a tombstone of such a row, a live row the
  till deleted, and an item-level barcode row of an item whose barcode set
  differs from its base wait for the upload's answer. Applier version 4
  re-pulls once so every row gets its base; before the first upload or the
  re-pull, a link an older build made gets its base seeded from its local
  row (what it last pulled), so a till edit made meanwhile stays pending.
  A seeded item base cannot tell a SKU the till generated for a blank
  cloud SKU from the cloud's own, so it is flagged (`sku_seeded`, never
  uploaded): a change touching `sku` waits for the re-pull, which settles
  the base (a blank cloud SKU becomes base `""` with the till's SKU kept)
  and then uploads it without a false conflict; a delete of such an item
  cannot wait, so it leaves the seeded `sku` out of `before`
  (ut-docs#4623).
  A 410 resync forgets every `echo_version`.
- **Not yet:** staff attribution (`staff_id` is sent empty: till edits are
  not stamped with their editor, ut-docs#4558), and an edit made between a change's seal
  and a conflict answer is replaced too (the cloud wins).

---

## Cloud Marketplace Integration (Feature 009)

### Overview
The marketplace integration enables POS devices to discover, install, update, and manage plugins from a central cloud marketplace. Implementation follows a **local-first** architecture where catalog data is cached locally and all plugin operations work offline.

### Plugin Lifecycle States
- **pending**: Download in progress or installation incomplete
- **installed**: Successfully installed and ready to use
- **revoked**: Disabled by marketplace due to security/compliance issues

### Trust Levels
- **untrusted**: Manual imports or unverified sources (default for file uploads)
- **trusted**: Verified by marketplace or approved developer
- **verified**: Cryptographically signed by marketplace with valid signature

### File Storage Structure
```
data/plugins/
├── cache/                    # Catalog snapshots
│   └── prod.catalog.json    # Cached marketplace catalog
├── tmp/                      # Temporary downloads
│   └── *.part               # Resume-capable partial downloads
└── {plugin_id}/             # Plugin installations
    ├── {version}/           # Current active version
    │   ├── manifest.json    # Plugin metadata
    │   └── ...              # Plugin files
    └── versions/            # Rollback history (max 3; the installed version is never evicted)
        ├── 1.0.0/
        ├── 1.1.0/
        └── 1.2.0/
```

### Key Tables

**plugins** (extended for marketplace)
- `install_state`: Tracks installation progress and revocation status
- `installed_from_url`: Source URL (marketplace or `file://` for manual)
- `installed_sha256`: Integrity checksum (empty for manual imports)
- `trust_level`: Security classification for permission gating
- `is_active`: Enable/disable control (independent of install_state)

**plugin_entries** (unchanged)
- Links plugins to UI elements (buttons, pages, menus)
- Respects `is_active` flag for conditional rendering

**plugin_permissions** (marketplace-aware)
- Permissions requested by plugin manifest
- `granted` field for RBAC enforcement
- Marketplace plugins default to restricted permissions

**audit_log** (marketplace events)
- Records: install, update, rollback, revocation, manual import
- Includes actor, manifest hash, source URL
- Used for compliance and debugging

### Background Jobs

**Catalog refresh** (no background job — ADR-0148 audit item 1, ut-docs#3625)
- The catalog is fetched only when an operator opens a page that shows it
  (`CatalogRepository.GetOrFetch`); a 15-minute ticker used to re-fetch it
  forever for any till that had browsed the marketplace once
- No cache yet: fetched synchronously; stale cache (older than 15 min):
  served at once and refreshed once in the background
- Cached at `data/plugins/cache/`

**Telemetry Upload** (5 min interval)
- Sends one snapshot of the active installed plugins per tick (no queue:
  a failed send is logged and dropped; the next tick sends a fresh one)
- Honors `settings.marketplace.telemetry_opt_in` flag
- Reads the live enrolled identity each tick (`enroll.Effective`); skipped
  until the till has a store id and a device credential

**Revocation Sync** (30 min interval)
- Checks marketplace revocation feed
- Disables revoked plugins (sets `install_state='revoked'`)
- Stops running plugin processes via Supervisor
- Creates audit log entries

### API Integration

**Authentication**
- The catalogue is fetched with no credential; store-scoped requests (a
  paid plugin's download token) carry the till's ADR-0116 device
  credential. The old OAuth2 merchant token and its
  `data/plugins/auth/token.json` cache are gone (ut-docs#3577).

**Catalog Endpoint**
- `GET /v1/catalog?locale={locale}&arch={os}/{arch}`
- Returns plugin summaries with compatibility filters
- Includes version, URL, checksum, signature, trust tier

**Revocation Endpoint**
- `GET /v1/revocations` (relative to the marketplace endpoint URL)
- Returns the revoked releases: `pluginId` is the marketplace **listing
  UUID**, `manifestId` the plugin manifest id (cloud contract 0.0.11+),
  plus `version`, `action` and `reason`
- The till resolves the installed plugin via `manifestId`, then the
  `plugin_install_status` row for the listing, then `pluginId` directly,
  and disables it only on an exact version match; a sync that disabled
  anything reloads the plugin manager so WASM modules unload (ut-docs#5653,
  contract: ut-docs `reference/contracts/plugin-revocation-feed.md`)

**Telemetry Endpoint**
- `POST /v1/telemetry/report` with `Authorization: Bearer <device credential>`
  (the ADR-0116 per-device token, ut-docs#3561)
- The cloud binds the report to the credential's store and device; a
  missing or refused credential gets 401, another device's id gets 403
- Returns 200 OK on successful ingestion

### Security Features

**Download Integrity**
- SHA256 checksum validation during download
- Ed25519 signature verification for marketplace artifacts: `signature` covers
  `manifest.json`; `content_signature` binds `content_digest`, the SHA-256 of every
  other file in the package, which the till recomputes from the extracted
  directory (ADR-0165)
- Resume support via HTTP Range requests
- .part file promotion only after verification

**Archive Safety**
- Path traversal protection in ZIP/tar.gz extraction
- File size limits (max 200 MB per archive)
- Disk budget enforcement (max 1 GB per plugin)

**Trust Enforcement**
- Marketplace plugins verified before installation
- Manual imports default to "untrusted" level
- Signature verification skip only in dev mode
- RBAC gates high-privilege operations (Phase 7)

### Operational Notes

**Offline Behavior**
- Catalog browsing works with cached snapshot (shows stale badge)
- Plugin installation proceeds if artifact cached
- Manual import via USB/file always available
- Revocation sync deferred until connectivity restored

**Version Management**
- Update checker compares semantic versions (1.2.3 format)
- Rollback maintains 3 most recent versions
- Old versions auto-pruned to conserve disk
- Version swaps are atomic (transaction-based)

**Error Handling**
- Network failures retry with exponential backoff
- Download resume continues from partial .part files
- Manifest verification failures reject installation
- Audit logs capture all failure cases

### Performance Characteristics
- Catalog render target: <3s p90 (excluding WAN latency)
- Download resume overhead: ~100ms per retry
- Manifest verification: ~50ms for signature check
- Database persistence: <200ms for full plugin metadata

### Testing Coverage
- Unit tests: Download resume, version comparison, revocation logic
- Integration tests: End-to-end install, update with rollback, manual import
- Edge cases: Network interruption, signature failure, disk full, concurrent updates

### Gallery pictures (ut-docs#7101, ADR-0218)
- `item_images` (migration 119): `role` `thumbnail` (position 1, one per item,
  `items/<id>/thumb.png`), `gallery` (positions 2.., one row per `sort_order`),
  `variant` (one variant's pictures, `variant_id`); `alt` is the picture's alt
  text. Partial unique indexes enforce one thumbnail per item and one row per
  position. Extras are files `g-<n>-<sha16>.jpg` (variants
  `v-<variant>-<n>-<sha16>.jpg`) beside `thumb.png`.
- `gallery_file_state` (migration 141): `path` (the picture's public path, PK),
  `sha256`, `bytes`, `state` (`pending|ready|evicted|failed`), `attempts`,
  `last_used_at`. Download/cache bookkeeping of the extras: no trigger (it must
  not bump `sell_screen_version`), till-local, never synced (`nonAdminTables`).
- `items/<id>/gallery.json` (`{"v":1,"images":[{"file","alt","sha16"}],"variants":{...}}`):
  written by the main till after a directive's rows commit. `item_images` rows
  do not travel to a replica; the files do (`/api/sync/assets`), and the manifest
  carries their order and alt text. Missing or invalid = the primary only.

## Allergen declarations (ut-docs#8365, ADR-0269 §9)

Migration 175 adds one nullable column, `allergen_declaration` (TEXT), to
`items`, `item_variants` and `item_modifier_options`. It is food safety, so:

- `NULL` = **not declared**, the default. A JSON object
  `{"allergens":[…],"may_contain":[…],"dietary":[…]}` = a person declared it;
  `"allergens":[]` = they declared none of the list. A damaged value reads as
  not declared, never as none. The menu wording is never "allergen free".
- The object is one unit in one column, so no copy can keep half of it.
  Codes and the list per country are data: `internal/allergens/reference.json`
  (the 14 of Regulation (EU) No 1169/2011, Annex II). An unknown code is kept.
- Only `data.AllergenRepo`, and `SaveItem` for the `save_item` directive,
  write it, always with what the person saw. If the stored value changed
  since, the two are not merged and neither wins: the row becomes not
  declared (`allergens.Resolve`). No other save names the column.
- A writer nobody confirms record by record (`UpdateItemTx` for the
  catalogue sync, the `…Tx` saves of the cloud pull) that changes a record's
  name, or an item's description, clears it.
- A variant or an option declares what it **adds**. A reader shows a
  combination as declared only when every part is declared.
- **LAN:** the generic admin bundle carries the column. An older main till
  sends no such key and a replica keeps its value; an older replica ignores
  it. The migration drops `sync.pull_version`, so an upgraded replica pulls
  the whole bundle once.
- **Cloud:** till-owned in every catalogue mode. The snapshot (items,
  variants) and the device report (options) carry `allergens` (null = not
  declared), `may_contain` and `dietary`, always present; the catalogue feed
  and the change upload do not know it.
- The editor shows only with `entitlement.catalog_allergens` = `true`
  (the `catalog_allergens` boolean of the entitlement block).

## Reimport manifest (ut-docs#8154, ADR-0257 decision 2)

Every table of the schema is listed in `internal/db/reimport_manifest.go` with a
class, its money columns and a place in a parents-first order. The repair
(`reimport`, `verifyAgainst` in `migrate_on_copy.go`) reads the class and the
`keptFromBuild` flag today; the money list is declared and checked by tests, and
is consumed by the later verify step (ut-docs#8155). The manifest holds no SQL
and no behaviour.

- **immutable**: sales, payment, tax, refund, receipt, Z, fiscal, number-series,
  reset-archive and audit evidence. Copied byte for byte; an old-file column with
  no place in this build stops the repair for any immutable table (the live file
  is left untouched); the verify step sums every numeric column of an immutable
  table, and per-day sums exist only for `sales` and `payments`.
  `immutableTables` is derived from it.
- **mutable**: shop data (catalogue, customers, config, stock, outboxes, replica
  copies). Copied by column name.
- **derived**: rebuilt by the till alone, offline, with nothing lost. Today only
  `schema_migrations` and `schema_lineage`, which a repair keeps as built
  (`keptFromBuild`). In doubt a table is mutable.
- **secret**: holds a credential, verifier, key or token. Copied opaque, never
  logged.
- **money**: INTEGER minor-unit columns. Basis-point rates, flags, quantities and
  kind-dependent values (`sale_discounts.value`, `promotions.value`) are not.

A migration that adds, drops or renames a table edits the manifest in the same
PR, or `TestReimportManifest_*` fails. Moving a table into or out of immutable is
a reviewed change. A migration that changes rows of an immutable table needs a
reviewed named transform (ADR-0257 decision 2); until that exists a repair
restores the old rows verbatim, undoing the change. Plugin databases (`internal/db/plugindb`) are separate files
and not part of it.
