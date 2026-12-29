package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/universaltill/universal-till/internal/logging"
)

// FiscalTSESignature is one signed sale's §6 KassenSichV TSE evidence
// (ut-docs#585) — the optional `tse` object a fiscal.sign.ask plugin may
// return alongside "approved" (contract fiscal-sign-ask.md v1.1.0), stored
// verbatim in fiscal_tse_signatures (migration 048). Timestamps stay the
// RFC3339 strings the plugin sent; the signature stays base64. These are
// evidence of what the TSE said, not values core derives or normalizes.
type FiscalTSESignature struct {
	SaleID             string
	TransactionNumber  int64
	SignatureCounter   int64
	SerialNumber       string
	StartTime          string
	LogTime            string
	Signature          string
	SignatureAlgorithm string
	// CreatedAt is stamped by the DB on insert; zero on the way in.
	CreatedAt string
}

// RecordFiscalTSESignature stores one sale's TSE evidence. Idempotent by
// design (INSERT ... ON CONFLICT DO NOTHING on the sale_id primary key): a
// duplicated bookkeeping call for the same sale never errors, duplicates, or
// overwrites the first recorded evidence.
func (r *POSRepo) RecordFiscalTSESignature(ctx context.Context, sig FiscalTSESignature) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO fiscal_tse_signatures
	(sale_id, transaction_number, signature_counter, serial_number, start_time, log_time, signature, signature_algorithm)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(sale_id) DO NOTHING
`, sig.SaleID, sig.TransactionNumber, sig.SignatureCounter, sig.SerialNumber,
		sig.StartTime, sig.LogTime, sig.Signature, sig.SignatureAlgorithm)
	if err != nil {
		return fmt.Errorf("insert fiscal_tse_signatures: %w", err)
	}
	return nil
}

// GetFiscalTSESignature loads the TSE evidence recorded for a sale.
// (nil, false, nil) when none exists — not an error: both receipt render
// paths treat "no evidence" as "no TSE block", never placeholder text.
func (r *POSRepo) GetFiscalTSESignature(ctx context.Context, saleID string) (*FiscalTSESignature, bool, error) {
	var sig FiscalTSESignature
	err := r.db.QueryRowContext(ctx, `
SELECT sale_id, transaction_number, signature_counter, serial_number, start_time, log_time, signature, signature_algorithm, created_at
FROM fiscal_tse_signatures
WHERE sale_id = ?
`, saleID).Scan(&sig.SaleID, &sig.TransactionNumber, &sig.SignatureCounter, &sig.SerialNumber,
		&sig.StartTime, &sig.LogTime, &sig.Signature, &sig.SignatureAlgorithm, &sig.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("select fiscal_tse_signatures: %w", err)
	}
	return &sig, true, nil
}

// OriginalSaleFacts is what a signer needs to know about the sale a return
// gives back (ut-docs#8925).
type OriginalSaleFacts struct {
	Found    bool
	Total    int64
	SignedAt string // when its signature was stored here (UTC, time.DateTime); "" = none
	Returned bool   // an earlier completed return gave back a part of it
}

// OriginalSaleFacts reads them; an unknown sale is not an error.
func (r *POSRepo) OriginalSaleFacts(ctx context.Context, saleID string) (OriginalSaleFacts, error) {
	f := OriginalSaleFacts{Found: true}
	err := r.db.QueryRowContext(ctx, `
SELECT s.total,
       COALESCE((SELECT strftime('%Y-%m-%d %H:%M:%S', f.created_at) FROM fiscal_tse_signatures f WHERE f.sale_id = s.id), ''),
       EXISTS (SELECT 1 FROM sale_links k JOIN sales b ON b.id = k.sale_id AND b.sale_type = 'return' AND b.status = 'completed'
               WHERE k.original_sale_id = s.id)
FROM sales s
WHERE s.id = ?`, saleID).Scan(&f.Total, &f.SignedAt, &f.Returned)
	if err == sql.ErrNoRows {
		return OriginalSaleFacts{}, nil
	}
	if err != nil {
		return OriginalSaleFacts{}, fmt.Errorf("original sale facts: %w", err)
	}
	return f, nil
}

// FiscalReceiptEvidence is the generic, country-neutral `receipt` object a
// fiscal.sign.ask signer may return alongside "approved" (contract
// fiscal-sign-ask.md 1.10.0, ut-docs#2880), stored verbatim in
// fiscal_receipt_evidence (migration 048): the QR payload the receipt must
// carry — its format is the signer's (e.g. Germany's DSFinV-K "V0;…" string
// from fiskaly's qr_code_data), opaque to core — plus any extra lines the
// signer wants printed under the fiscal block. Both receipt render paths
// read it back; a reprint never re-derives it.
type FiscalReceiptEvidence struct {
	SaleID    string
	QRPayload string
	Lines     []string
	// CreatedAt is stamped by the DB on insert; zero on the way in.
	CreatedAt string
}

// RecordFiscalReceiptEvidence stores one sale's receipt evidence.
// Idempotent (INSERT ... ON CONFLICT DO NOTHING on the sale_id primary key),
// same as RecordFiscalTSESignature: the first recorded evidence wins.
func (r *POSRepo) RecordFiscalReceiptEvidence(ctx context.Context, ev FiscalReceiptEvidence) error {
	lines := ev.Lines
	if lines == nil {
		lines = []string{}
	}
	linesJSON, err := json.Marshal(lines)
	if err != nil {
		return fmt.Errorf("encode fiscal receipt lines: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `
INSERT INTO fiscal_receipt_evidence (sale_id, qr_payload, lines_json)
VALUES (?, ?, ?)
ON CONFLICT(sale_id) DO NOTHING
`, ev.SaleID, ev.QRPayload, string(linesJSON)); err != nil {
		return fmt.Errorf("insert fiscal_receipt_evidence: %w", err)
	}
	return nil
}

// GetFiscalReceiptEvidence loads the receipt evidence recorded for a sale.
// (nil, false, nil) when none exists — not an error: no row means no QR and
// no signer lines on the receipt, never a placeholder.
func (r *POSRepo) GetFiscalReceiptEvidence(ctx context.Context, saleID string) (*FiscalReceiptEvidence, bool, error) {
	var ev FiscalReceiptEvidence
	var linesJSON string
	err := r.db.QueryRowContext(ctx, `
SELECT sale_id, qr_payload, lines_json, created_at
FROM fiscal_receipt_evidence
WHERE sale_id = ?
`, saleID).Scan(&ev.SaleID, &ev.QRPayload, &linesJSON, &ev.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("select fiscal_receipt_evidence: %w", err)
	}
	if err := json.Unmarshal([]byte(linesJSON), &ev.Lines); err != nil {
		return nil, false, fmt.Errorf("decode fiscal_receipt_evidence lines for sale %s: %w", saleID, err)
	}
	return &ev, true, nil
}

// FiscalSignStart is the best-effort tx_id/tx_revision round trip captured
// from a fiscal.sign.start dispatch (ADR-0077 D1, ut-docs#1519), stored
// verbatim against the sale/refund/return it was minted for (migration 005).
// A row exists ONLY when a subscribed signer's start handler answered
// {"status":"acknowledged",...} before the background dispatch goroutine was
// abandoned — the common case, since start has the whole authorize loop's
// duration to answer, but never assumed. No row is the honest degraded case,
// not an error.
type FiscalSignStart struct {
	SaleID     string
	TxID       string
	TxRevision int64
	// CreatedAt is stamped by the DB on insert; zero on the way in.
	CreatedAt string
}

// RecordFiscalSignStart stores one sale's captured start identifier.
// Idempotent by design (INSERT ... ON CONFLICT DO NOTHING on the sale_id
// primary key), same as RecordFiscalTSESignature: a duplicated best-effort
// call for the same sale never errors, duplicates, or overwrites the first
// captured identifier.
func (r *POSRepo) RecordFiscalSignStart(ctx context.Context, saleID, txID string, txRevision int64) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO fiscal_sign_starts (sale_id, tx_id, tx_revision)
VALUES (?, ?, ?)
ON CONFLICT(sale_id) DO NOTHING
`, saleID, txID, txRevision)
	if err != nil {
		return fmt.Errorf("insert fiscal_sign_starts: %w", err)
	}
	return nil
}

// GetFiscalSignStart loads the start identifier captured for a sale, if any.
// (nil, false, nil) when none was captured — not an error: the fiscal.sign.ask
// ("finish") dispatch degrades to omitting started_tx_id/started_tx_revision
// exactly as it does for a till with no fiscal.sign.start subscriber at all.
func (r *POSRepo) GetFiscalSignStart(ctx context.Context, saleID string) (*FiscalSignStart, bool, error) {
	var s FiscalSignStart
	err := r.db.QueryRowContext(ctx, `
SELECT sale_id, tx_id, tx_revision, created_at
FROM fiscal_sign_starts
WHERE sale_id = ?
`, saleID).Scan(&s.SaleID, &s.TxID, &s.TxRevision, &s.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("select fiscal_sign_starts: %w", err)
	}
	return &s, true, nil
}

// FiscalOrderStart is the best-effort tx_id/tx_revision round trip captured
// from a fiscal.order.start dispatch (ADR-0138 D2/D3, ut-docs#3310), stored
// against the order it was minted for (migration 059). OrderID is the
// order's own existing id — the held sale's id for a held/table order, the
// counter order's id (also its held sale's id) for a pay-at-counter order —
// tagged with OrderKind ("held" | "counter"). A row exists ONLY when a
// subscribed signer answered {"status":"acknowledged",...}; no row is the
// honest degraded case, not an error.
type FiscalOrderStart struct {
	OrderID    string
	OrderKind  string
	TxID       string
	TxRevision int64
	// CreatedAt is stamped by the DB on insert; zero on the way in.
	CreatedAt string
}

// RecordFiscalOrderStart stores one order's captured start identifier.
// Idempotent and first-write-wins (INSERT ... ON CONFLICT DO NOTHING on the
// order_id primary key), same as RecordFiscalSignStart: an order's capture
// record is never overwritten (ADR-0138 D2, "never silently overwritten").
func (r *POSRepo) RecordFiscalOrderStart(ctx context.Context, orderID, orderKind, txID string, txRevision int64) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO fiscal_order_starts (order_id, order_kind, tx_id, tx_revision)
VALUES (?, ?, ?, ?)
ON CONFLICT(order_id) DO NOTHING
`, orderID, orderKind, txID, txRevision)
	if err != nil {
		return fmt.Errorf("insert fiscal_order_starts: %w", err)
	}
	return nil
}

// GetFiscalOrderStart loads the start identifier captured for an order, if
// any. (nil, false, nil) when none was captured — not an error: the tender's
// fiscal.sign.start / fiscal.sign.ask dispatches then omit order_id, exactly
// as for a sale that never came from a captured order.
func (r *POSRepo) GetFiscalOrderStart(ctx context.Context, orderID string) (*FiscalOrderStart, bool, error) {
	var s FiscalOrderStart
	err := r.db.QueryRowContext(ctx, `
SELECT order_id, order_kind, tx_id, tx_revision, created_at
FROM fiscal_order_starts
WHERE order_id = ?
`, orderID).Scan(&s.OrderID, &s.OrderKind, &s.TxID, &s.TxRevision, &s.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("select fiscal_order_starts: %w", err)
	}
	return &s, true, nil
}

// FiscalSignReconcileCandidate is one sale the fiscal.sign.reconcile.ask
// sweep (ADR-0077 D3, ut-docs#1520) may ask about: it completed UNSIGNED at
// tender time with a backend-level failure, and no reconcile outcome has been
// recorded for it yet. FailedAt is the RFC3339 timestamp the declare path
// stamped into the audit payload — the anchor for the degraded time-window
// check when core holds no fiscal.sign.start identifier for the sale. RowID
// is the audit_log row's own rowid — an in-tick-only pagination cursor (see
// afterRowID below), never persisted, never a per-sale state marker.
type FiscalSignReconcileCandidate struct {
	SaleID   string
	FailedAt string
	RowID    int64
}

// ListFiscalSignReconcileCandidates selects EXACTLY the reconcile-eligible
// set ADR-0077 D3 defines, and nothing wider:
//
//   - the sale carries an unsigned_fiscal_signing audit row (the shared
//     "signing" gap action — unsigned_fiscal_cannot_sign is a different
//     action and never eligible: the backend answered, deterministically);
//   - that row's payload says outcome = "backend" (the ask's budget expired
//     or the plugin declared its backend unreachable — the only outcome
//     where fiskaly's own service may have completed the signature and the
//     till simply never heard). "entry" (the backend answered, unusably) is
//     excluded by the same predicate;
//   - known_offline is false (a known-offline skip never reached the plugin
//     at all — nothing server-side could have been finished);
//   - no fiscal_signing_reconciled row exists for the sale yet (idempotence:
//     confirmed once, never re-asked);
//   - the gap was declared at or after since (the sweep's bounded lookback).
//
// The audit payload is queried with SQLite's JSON1 json_extract — the same
// approach pos_repo.go's cash-movement and audit summaries already use —
// rather than a new table/column for two fields of an existing row. A
// boolean JSON false extracts as integer 0. datetime(created_at) matches the
// existing idx_audit_log_entity_action_created_dt expression index and reads
// both the RFC3339 form declareUnsignedFiscalSale writes and the
// datetime('now') form other writers use.
//
// afterRowID pages within one sweep tick (review finding ut-docs#1520 #1):
// a fixed "oldest LIMIT" with no cursor always returns the SAME head across
// ticks when the head sales are never resolved (a genuine not-found is a
// permanent, silent no-write, not a mark that ages anything out) — so a
// backlog longer than one page could starve every sale past position `limit`
// for the entire 48h lookback. Pass 0 for the first page of a tick, then the
// last returned row's RowID for each subsequent page, so one tick can walk
// the FULL eligible set rather than being wedged on its own oldest slice.
// This is in-memory, per-tick-call bookkeeping ONLY — nothing is persisted,
// so ADR-0077 D3's "never a retry loop, never named like one, no per-sale
// state" holds: a sale not reached before a tick's own safety bound simply
// starts a fresh page-0 scan next tick, same as before this fix.
func (r *POSRepo) ListFiscalSignReconcileCandidates(ctx context.Context, since time.Time, afterRowID int64, limit int) ([]FiscalSignReconcileCandidate, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT a.entity_id, COALESCE(json_extract(a.data_json, '$.failed_at'), a.created_at), a.rowid
FROM audit_log a
WHERE a.entity_type = 'sale'
  AND a.action = 'unsigned_fiscal_signing'
  AND json_extract(a.data_json, '$.outcome') = 'backend'
  AND COALESCE(json_extract(a.data_json, '$.known_offline'), 0) = 0
  AND datetime(a.created_at) >= datetime(?)
  AND a.rowid > ?
  AND NOT EXISTS (
    SELECT 1 FROM audit_log r
    WHERE r.entity_type = 'sale' AND r.entity_id = a.entity_id AND r.action = 'fiscal_signing_reconciled'
  )
ORDER BY datetime(a.created_at) ASC, a.rowid ASC
LIMIT ?
`, since.UTC().Format(time.RFC3339), afterRowID, limit)
	if err != nil {
		return nil, fmt.Errorf("list fiscal sign reconcile candidates: %w", err)
	}
	defer rows.Close()
	var out []FiscalSignReconcileCandidate
	for rows.Next() {
		var c FiscalSignReconcileCandidate
		if err := rows.Scan(&c.SaleID, &c.FailedAt, &c.RowID); err != nil {
			return nil, fmt.Errorf("scan fiscal sign reconcile candidate: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate fiscal sign reconcile candidates: %w", err)
	}
	return out, nil
}

// FiscalTSEReconciledSignature is the §6 KassenSichV evidence a confirmed
// fiscal.sign.reconcile.ask answer carried for a sale that completed unsigned
// (ADR-0077 D3, migration 027) — FiscalTSESignature's field set plus the two
// facts the reconcile check itself established: TxID, the fiscal.sign.start
// identifier the answer was matched against ("" on the degraded tier), and
// CheckTier, "exact" (tx_id equality) or "window" (start/log time within a
// bounded window of failed_at — the honestly-named weaker tier). Stored in
// its OWN table, never in fiscal_tse_signatures: both receipt render paths
// read that table and would otherwise render this evidence on a reprint,
// which ADR-0077 D4 forbids outright — see the migration's own header.
type FiscalTSEReconciledSignature struct {
	SaleID             string
	TxID               string
	CheckTier          string
	TransactionNumber  int64
	SignatureCounter   int64
	SerialNumber       string
	StartTime          string
	LogTime            string
	Signature          string
	SignatureAlgorithm string
	// CreatedAt is stamped by the DB on insert; zero on the way in.
	CreatedAt string
}

// RecordFiscalTSEReconciledSignature stores one sale's reconciled evidence.
// Idempotent by design (INSERT ... ON CONFLICT DO NOTHING on the sale_id
// primary key), same as RecordFiscalTSESignature: a repeated sweep pass for
// the same sale never errors, duplicates, or overwrites the first record.
func (r *POSRepo) RecordFiscalTSEReconciledSignature(ctx context.Context, sig FiscalTSEReconciledSignature) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO fiscal_tse_reconciled_signatures
	(sale_id, tx_id, check_tier, transaction_number, signature_counter, serial_number, start_time, log_time, signature, signature_algorithm)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(sale_id) DO NOTHING
`, sig.SaleID, sig.TxID, sig.CheckTier, sig.TransactionNumber, sig.SignatureCounter, sig.SerialNumber,
		sig.StartTime, sig.LogTime, sig.Signature, sig.SignatureAlgorithm)
	if err != nil {
		return fmt.Errorf("insert fiscal_tse_reconciled_signatures: %w", err)
	}
	return nil
}

// GetFiscalTSEReconciledSignature loads the reconciled evidence recorded for
// a sale. (nil, false, nil) when none exists — the ordinary case for every
// sale that was signed at tender time or never reconciled. Read by the audit
// trail / a future DSFinV-K export, never by a receipt (ADR-0077 D4).
func (r *POSRepo) GetFiscalTSEReconciledSignature(ctx context.Context, saleID string) (*FiscalTSEReconciledSignature, bool, error) {
	var sig FiscalTSEReconciledSignature
	err := r.db.QueryRowContext(ctx, `
SELECT sale_id, tx_id, check_tier, transaction_number, signature_counter, serial_number, start_time, log_time, signature, signature_algorithm, created_at
FROM fiscal_tse_reconciled_signatures
WHERE sale_id = ?
`, saleID).Scan(&sig.SaleID, &sig.TxID, &sig.CheckTier, &sig.TransactionNumber, &sig.SignatureCounter, &sig.SerialNumber,
		&sig.StartTime, &sig.LogTime, &sig.Signature, &sig.SignatureAlgorithm, &sig.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("select fiscal_tse_reconciled_signatures: %w", err)
	}
	return &sig, true, nil
}

// FiscalRegisterDE is one till/TSE pairing recorded for Germany's §146a
// Abs. 4 AO till-notification duty (ut-docs#665) — the data the shop's own
// Mein ELSTER filing needs, joined with the register's and its stock
// location's display names, and the location's address (all added
// specifically for this feature). Data capture only: nothing here files
// anything on the shop's behalf. Since ADR-0072 (ut-docs#1106, migration
// 075) the persisted half lives as a JSON blob in plugin_storage under the
// German tax plugin's namespace (see FiscalRegisterDEStore below); the
// Register*/Location* display fields are resolved live at read time and are
// never stored.
// JSON tags (ut-docs#937) mirror TaxCodeView's precedent: this type was
// never JSON-marshaled before #937 (the fiscal-register page renders it via
// Go html/template field access, which ignores struct tags), so adding tags
// changes no existing wire format. Now also the wire shape of
// exportRequestPayload's "fiscal_register_de" field (internal/pages/
// data_api.go) — snake_case per universal-till/CLAUDE.md.
type FiscalRegisterDE struct {
	ID                 string  `json:"id"`
	RegisterID         string  `json:"register_id"`
	RegisterName       string  `json:"register_name"`
	LocationID         string  `json:"location_id"`
	LocationName       string  `json:"location_name"`
	LocationStreet     string  `json:"location_street"`
	LocationPostcode   string  `json:"location_postcode"`
	LocationCity       string  `json:"location_city"`
	EasType            string  `json:"eas_type"`
	EasSoftware        string  `json:"eas_software"`
	EasSerial          string  `json:"eas_serial"`
	TSESerial          string  `json:"tse_serial"`
	TSECertificationID string  `json:"tse_certification_id"`
	TSEType            string  `json:"tse_type"`
	AcquiredOn         string  `json:"acquired_on"`
	CommissionedOn     *string `json:"commissioned_on"`
	DecommissionedOn   *string `json:"decommissioned_on"`
	CreatedAt          string  `json:"created_at"`
	UpdatedAt          string  `json:"updated_at"`
}

// RegisterLocationRow is one register's identity plus its stock location's
// display/address fields (empty strings when the register has no location,
// or the location has no address on file yet).
type RegisterLocationRow struct {
	RegisterID       string
	RegisterName     string
	LocationID       string
	LocationName     string
	LocationStreet   string
	LocationPostcode string
	LocationCity     string
}

// ListRegisterLocations returns EVERY register — active or not — with its
// location joined in (LEFT JOIN + COALESCE, same shape the old
// fiscal_register_de list query used). It backs FiscalRegisterDEStore.List's
// read-time join (ADR-0072): a decommissioned till's register is routinely
// deactivated afterwards, and its history must still show the register's
// name, so ListRegisters' is_active=1 filter is deliberately not reused.
func (r *POSRepo) ListRegisterLocations(ctx context.Context) ([]RegisterLocationRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT reg.id, reg.name,
       COALESCE(loc.id, ''), COALESCE(loc.name, ''),
       COALESCE(loc.address_street, ''), COALESCE(loc.address_postcode, ''), COALESCE(loc.address_city, '')
FROM registers reg
LEFT JOIN stock_locations loc ON loc.id = reg.location_id
`)
	if err != nil {
		return nil, fmt.Errorf("list register locations: %w", err)
	}
	defer rows.Close()
	var out []RegisterLocationRow
	for rows.Next() {
		var row RegisterLocationRow
		if err := rows.Scan(&row.RegisterID, &row.RegisterName,
			&row.LocationID, &row.LocationName, &row.LocationStreet, &row.LocationPostcode, &row.LocationCity); err != nil {
			return nil, fmt.Errorf("scan register location: %w", err)
		}
		// ut-docs#1610 (review): this reader deliberately drops
		// ListRegisters' is_active=1 filter (see the doc comment above) so
		// a decommissioned till's history still shows its register name —
		// which makes it exactly the "admin listing that shows retired
		// rows" case the retire mangle corrupts. Both joined names come
		// from tables admin-sync retire-mangles (registers.name,
		// stock_locations.name), and this feeds the §146a AO register
		// page, so neither may render as "Front Till~reg-1".
		row.RegisterName = stripRetireMangle(row.RegisterID, row.RegisterName)
		row.LocationName = stripRetireMangle(row.LocationID, row.LocationName)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate register locations: %w", err)
	}
	return out, nil
}

// FiscalRegisterDEKeyPrefix namespaces the entries inside the plugin's KV
// storage: one key per entry, FiscalRegisterDEKeyPrefix + entry id. Exported
// so internal/plugins can preserve this data on automatic uninstall paths
// (ADR-0072 review finding B1) without duplicating the literal.
const FiscalRegisterDEKeyPrefix = "fiscal_register:"

// FiscalRegisterDEPluginID is the German tax plugin's id (ut-docs#1670).
// Every OTHER plugin_storage accessor in this file scopes by plugin_id —
// StorageGet/StorageSet/ListStorageByPrefix/DeleteStorageKey/DeleteStorage,
// and DeleteStorageExceptPrefix most tellingly, added by the ADR-0072
// review specifically to scope by *both* plugin_id and this same prefix
// (plugin_repo.go). sync_admin_repo.go's scoped admin-bundle sync is the
// one place that needs this id without a per-request caller to pass it in
// (DumpAdmin/ApplyAdmin run generically, not per-plugin) — exported here,
// next to the prefix it pairs with, rather than letting that package
// reach for a literal copy of its own. internal/pages' taxDePluginID
// aliases this constant so the id has exactly one source of truth; this
// package still never hardcodes it into a query on its own account, and
// NewFiscalRegisterDEStore's caller-passes-the-id convention (see that
// type's own doc comment) is unaffected — this constant exists for the
// sync layer, not as a second way to construct the store.
const FiscalRegisterDEPluginID = "com.universaltill.tax-de"

// fiscalRegisterDERecord is the JSON shape persisted in plugin_storage —
// exactly the columns migration 059's table carried, nothing more (the
// join-derived Register*/Location* display fields are resolved live by
// List, never stored). The json tags MUST stay in lockstep with migration
// 075's json_object(...) keys: that INSERT..SELECT is the one-shot path
// every pre-075 row round-trips through, and a mismatched key there would
// silently drop the field on unmarshal.
type fiscalRegisterDERecord struct {
	ID                 string  `json:"id"`
	RegisterID         string  `json:"register_id"`
	EasType            string  `json:"eas_type"`
	EasSoftware        string  `json:"eas_software"`
	EasSerial          string  `json:"eas_serial"`
	TSESerial          string  `json:"tse_serial"`
	TSECertificationID string  `json:"tse_certification_id"`
	TSEType            string  `json:"tse_type"`
	AcquiredOn         string  `json:"acquired_on"`
	CommissionedOn     *string `json:"commissioned_on"`
	DecommissionedOn   *string `json:"decommissioned_on"`
	CreatedAt          string  `json:"created_at"`
	UpdatedAt          string  `json:"updated_at"`
}

// FiscalRegisterDEStore persists §146a Abs. 4 AO till/TSE entries as JSON
// blobs in the plugin_storage KV table, namespaced under the German tax
// plugin's id (ADR-0072, ut-docs#1106) — the plugin owns the obligation's
// data (it vanishes with the plugin's uninstall housekeeping, DeleteStorage),
// while the page and its handlers stay in core. The caller passes the plugin
// id (internal/pages' taxDePluginID) rather than this package redefining the
// constant. At a shop's realistic volume (single digits to low tens of
// entries, ever) the KV scan replaces the old table's index comfortably;
// ADR-0072 explicitly flags this as NOT a pattern for row-count-growth data.
type FiscalRegisterDEStore struct {
	db       *sql.DB
	pos      *POSRepo
	plugin   *PluginRepo
	pluginID string
}

// NewFiscalRegisterDEStore builds the store over one *sql.DB — POSRepo and
// PluginRepo both wrap the same handle, so this is wiring, not a second
// connection.
func NewFiscalRegisterDEStore(db *sql.DB, pluginID string) *FiscalRegisterDEStore {
	return &FiscalRegisterDEStore{db: db, pos: NewPOSRepo(db), plugin: NewPluginRepo(db), pluginID: pluginID}
}

// Create records one till/TSE pairing. registerID must already exist — the
// old table's FK caught a typo'd/stale id at write time; plugin_storage has
// no FK onto registers, so the same guarantee is an explicit existence check
// here (no is_active filter: the FK never checked that either, and the
// page's picker is the UI-level active-only filter). created_at/updated_at
// are stamped now (RFC3339 UTC); the business dates stay whatever
// caller-supplied YYYY-MM-DD strings they were validated as upstream.
func (s *FiscalRegisterDEStore) Create(ctx context.Context, registerID, easType, easSoftware, easSerial,
	tseSerial, tseCertificationID, tseType, acquiredOn string, commissionedOn *string) (string, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM registers WHERE id = ?`, registerID).Scan(&n); err != nil {
		return "", fmt.Errorf("create fiscal register de: register %s: %w", registerID, err)
	}
	if n == 0 {
		return "", fmt.Errorf("create fiscal register de: register %s: not found", registerID)
	}

	id := uuid.NewString()
	now := time.Now().UTC().Format(time.RFC3339)
	rec := fiscalRegisterDERecord{
		ID: id, RegisterID: registerID,
		EasType: easType, EasSoftware: easSoftware, EasSerial: easSerial,
		TSESerial: tseSerial, TSECertificationID: tseCertificationID, TSEType: tseType,
		AcquiredOn: acquiredOn, CommissionedOn: commissionedOn,
		CreatedAt: now, UpdatedAt: now,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return "", fmt.Errorf("create fiscal register de: marshal: %w", err)
	}
	// StorageSet enforces the plugin-storage caps (ErrStorageTooLarge); the
	// page surfaces any create error through its one generic error key,
	// which reads fine for the cap too — no dedicated error path.
	if err := s.plugin.StorageSet(ctx, s.pluginID, FiscalRegisterDEKeyPrefix+id, raw); err != nil {
		return "", fmt.Errorf("create fiscal register de: %w", err)
	}
	return id, nil
}

// List returns every recorded entry with its register's name and (via the
// register's own location) its stock location's name and address joined in
// at read time. A register with no assigned location, or a location with no
// address on file yet, still appears — with empty location fields — rather
// than being silently dropped. Ordered exactly as the old SQL was: location
// name first (an entry whose register has NO location sorts last — the old
// CASE WHEN loc.name IS NULL; LocationID == "" is that same "no joined
// location row" condition, and a real location's genuinely-empty name still
// sorts first within the located group, matching SQL's ” < everything),
// then register name, then acquired_on. SliceStable keeps equal-key entries
// in ListStorageByPrefix's key order, so full ties stay deterministic.
func (s *FiscalRegisterDEStore) List(ctx context.Context) ([]FiscalRegisterDE, error) {
	entries, err := s.plugin.ListStorageByPrefix(ctx, s.pluginID, FiscalRegisterDEKeyPrefix)
	if err != nil {
		return nil, fmt.Errorf("list fiscal register de: %w", err)
	}
	regs, err := s.pos.ListRegisterLocations(ctx)
	if err != nil {
		return nil, fmt.Errorf("list fiscal register de: %w", err)
	}
	byRegister := make(map[string]RegisterLocationRow, len(regs))
	for _, r := range regs {
		byRegister[r.RegisterID] = r
	}

	out := make([]FiscalRegisterDE, 0, len(entries))
	for _, e := range entries {
		var rec fiscalRegisterDERecord
		if err := json.Unmarshal(e.Value, &rec); err != nil {
			// Skip-and-log, not abort-the-whole-page (ADR-0072/ut-docs#1106
			// review finding S3): plugin_storage under this plugin's
			// namespace is also writable by the plugin's own WASM guest
			// code (hostStorageSet writes under the calling plugin's id),
			// so one malformed or maliciously-crafted key must not make
			// every other shop's genuine AO entry unreachable. Same
			// precedent as export_repo.go's unparseable-content_json skip.
			logging.L().Warnf("fiscal register de: list: skipping unparseable entry %s: %v", e.Key, err)
			continue
		}
		reg, ok := byRegister[rec.RegisterID]
		if !ok {
			// The old SQL INNER JOINed registers, silently dropping an entry
			// whose register was hard-deleted. Registers are soft-deleted
			// only, so this is unreachable in practice — preserved as a skip,
			// not promoted to an error (ADR-0072).
			continue
		}
		out = append(out, FiscalRegisterDE{
			ID: rec.ID, RegisterID: rec.RegisterID, RegisterName: reg.RegisterName,
			LocationID: reg.LocationID, LocationName: reg.LocationName,
			LocationStreet: reg.LocationStreet, LocationPostcode: reg.LocationPostcode, LocationCity: reg.LocationCity,
			EasType: rec.EasType, EasSoftware: rec.EasSoftware, EasSerial: rec.EasSerial,
			TSESerial: rec.TSESerial, TSECertificationID: rec.TSECertificationID, TSEType: rec.TSEType,
			AcquiredOn: rec.AcquiredOn, CommissionedOn: rec.CommissionedOn, DecommissionedOn: rec.DecommissionedOn,
			CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if aNoLoc, bNoLoc := a.LocationID == "", b.LocationID == ""; aNoLoc != bNoLoc {
			return bNoLoc // located entries before no-location ones
		}
		if a.LocationName != b.LocationName {
			return a.LocationName < b.LocationName
		}
		if a.RegisterName != b.RegisterName {
			return a.RegisterName < b.RegisterName
		}
		return a.AcquiredOn < b.AcquiredOn
	})
	return out, nil
}

// UnregisteredRegisters returns the ACTIVE registers (ListRegisters, name
// order) that no in-service entry (DecommissionedOn == nil) names. Read-only;
// a decommissioned-only register counts as unregistered (ut-docs#8212).
func (s *FiscalRegisterDEStore) UnregisteredRegisters(ctx context.Context) ([]Register, error) {
	entries, err := s.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("unregistered registers: %w", err)
	}
	inService := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.DecommissionedOn == nil {
			inService[e.RegisterID] = true
		}
	}
	regs, err := s.pos.ListRegisters(ctx)
	if err != nil {
		return nil, fmt.Errorf("unregistered registers: %w", err)
	}
	var out []Register
	for _, r := range regs {
		if !inService[r.ID] {
			out = append(out, r)
		}
	}
	return out, nil
}

// Decommission stamps decommissioned_on on one entry and bumps updated_at.
// It never deletes the key — the AO record must stay visible after the till
// goes out of service (migration 059's own "destroys nothing" discipline,
// reaffirmed by ADR-0072: decommission is an update, never a delete), so the
// page above this only ever flips a status, never removes the entry.
func (s *FiscalRegisterDEStore) Decommission(ctx context.Context, id, decommissionedOn string) error {
	key := FiscalRegisterDEKeyPrefix + id
	raw, err := s.plugin.StorageGet(ctx, s.pluginID, key)
	if errors.Is(err, ErrStorageNotFound) {
		// Same shape as the old zero-rows-UPDATE error.
		return fmt.Errorf("decommission fiscal register de: %s not found", id)
	}
	if err != nil {
		return fmt.Errorf("decommission fiscal register de: %w", err)
	}
	var rec fiscalRegisterDERecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return fmt.Errorf("decommission fiscal register de: unmarshal %s: %w", id, err)
	}
	rec.DecommissionedOn = &decommissionedOn
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	updated, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("decommission fiscal register de: marshal %s: %w", id, err)
	}
	if err := s.plugin.StorageSet(ctx, s.pluginID, key, updated); err != nil {
		return fmt.Errorf("decommission fiscal register de: %w", err)
	}
	return nil
}
