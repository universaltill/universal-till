package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// Voucher liability (ut-docs#1008): a multi-purpose voucher's issue is a 0%
// VAT liability, not revenue — VAT arises only at redemption, against the
// redeemed goods' own rates. These tables deliberately carry NO foreign key
// to sales (only soft, informational sale ids), and are deliberately NOT in
// reset_archive_repo.go's resetArchiveTables: a transaction-history reset
// (ADR-0042) archives the sale a voucher was issued in, but the voucher's
// outstanding balance is a real liability to a real customer that must
// survive the reset — same soft-reference reasoning as
// worker_allocations.source_id (ADR-0063).
//
// Two kinds of voucher share these tables (ut-docs#1037, migration 036):
//
//   - purpose 'multi_purpose' (the default, ut-docs#1008): the 0% liability
//     above — VAT arises at redemption, which happens through the tender
//     path (DebitVoucherForRedemption from pos.CompleteSale).
//   - purpose 'single_purpose' (§3 Abs. 13-15 UStG): the good and its VAT
//     rate are known at issue, so the issuing sale is the taxable supply
//     (pos.computeSaleTotals taxes it at issue_vat_rate_bp). Redemption is
//     then the hand-over of an already-taxed good — RedeemSinglePurposeVoucher
//     drains the voucher in one step and records the event, with NO tax
//     event and no sale row. Because that tax has already been declared,
//     the tender path must never accept a single-purpose voucher as
//     payment (it would tax the same consideration twice against the
//     goods' rates) — DebitVoucherForRedemption refuses one with
//     ErrVoucherNotMultiPurpose, and the single-purpose path refuses a
//     multi-purpose voucher with ErrVoucherNotSinglePurpose. The two never
//     cross.
//
// vouchers.voucher_type is vestigial since migration 036 (always
// 'multi_purpose'); `purpose` is the column that carries meaning.

// Voucher purposes (vouchers.purpose, migration 036). Shared with
// internal/pos and internal/pages so the string never appears twice.
const (
	VoucherPurposeMulti  = "multi_purpose"
	VoucherPurposeSingle = "single_purpose"
)

// ErrVoucherNotFound is returned when a voucher id has no vouchers row.
var ErrVoucherNotFound = errors.New("voucher not found")

// ErrVoucherNotSinglePurpose is returned by RedeemSinglePurposeVoucher when
// the voucher is not purpose 'single_purpose' — a multi-purpose voucher is
// redeemed as PAYMENT through the tender path, never drained here.
var ErrVoucherNotSinglePurpose = errors.New("voucher is not a single-purpose voucher")

// ErrVoucherNotMultiPurpose is the double-tax guard (ut-docs#1037): the
// tender path's DebitVoucherForRedemption refuses a 'single_purpose'
// voucher, because its VAT was already declared at issue — accepting it as
// payment for goods would tax the same consideration a second time at the
// goods' own rates. Hard reject even under force (journal replay): no till
// running this schema can journal such a redemption in the first place.
var ErrVoucherNotMultiPurpose = errors.New("voucher is a single-purpose voucher and cannot be used as payment")

// ErrVoucherIDExists is returned by CreateVoucher when the id is already
// taken (vouchers.id is the operator-supplied TEXT PRIMARY KEY -- ut-docs#1127,
// ADR-0065). Distinct sentinel, same isUniqueViolation pattern already used
// for ErrPromotionCodeExists (pos_repo.go), so a caller (applyJournal's LAN-
// sync journal replay, in particular -- two tills can issue the same
// operator-typed code offline) can classify this as a permanent, non-retryable
// failure rather than surfacing a raw "UNIQUE constraint failed" string.
var ErrVoucherIDExists = errors.New("voucher id already exists")

// ErrVoucherNotActive is returned when a redemption targets a voucher whose
// status is not 'active' (already fully redeemed, or voided).
var ErrVoucherNotActive = errors.New("voucher is not active")

// ErrVoucherInsufficientBalance is returned when a redemption would take the
// voucher's balance negative — overspend is rejected outright (ut-docs#1008
// explicitly defers partial-voucher/partial-cash split logic).
var ErrVoucherInsufficientBalance = errors.New("voucher balance does not cover the tendered amount")

// ErrVoucherRedemptionAlreadyRecorded is returned by RecordVoucherTransaction
// when a 'redemption' row already exists for the same (voucher_id, sale_id)
// — the ux_voucher_tx_redemption_once partial unique index (migration 012,
// ADR-0084 Decision 2) refusing a second application of one sale's
// redemption of one voucher. Every in-tree writer pre-checks with
// VoucherRedemptionRecorded inside the same transaction, so reaching this
// sentinel means a writer bypassed that check; it is classified as a
// permanent (non-retryable) failure, same as ErrVoucherIDExists.
var ErrVoucherRedemptionAlreadyRecorded = errors.New("voucher redemption already recorded for this sale")

// ErrVoucherRedemptionAmountMismatch is returned by ReserveVoucherRedemption
// when a retried reservation for an already-recorded (voucher_id, sale_id)
// names a DIFFERENT amount than the one first recorded (independent review
// finding, ADR-0084: /redeem is an externally-reachable endpoint, and
// CLAUDE.md requires validating all external input — not reachable from
// this repo's own client, which always sends the same amount for a given
// sale id across retries, but a caller claiming otherwise must not be
// treated as a safe idempotent no-op). Fail-closed: the caller must abort,
// same as the other definitive refusal sentinels.
var ErrVoucherRedemptionAmountMismatch = errors.New("voucher redemption already recorded for this sale at a different amount")

// ErrVoucherRedeemedCannotVoid is returned when voiding a sale whose issued
// voucher has already been partly or fully redeemed elsewhere (ut-docs#1008
// review, blocker F2): the void is refused outright — fail-closed — because
// unwinding a liability someone has already spent against needs a human
// decision, not invented semantics.
var ErrVoucherRedeemedCannotVoid = errors.New("voucher issued in this sale has already been redeemed; the sale cannot be voided")

// Voucher is one vouchers row — the per-voucher outstanding liability, keyed
// by the stable voucher identifier a shop prints on the physical voucher.
// JSON tags are snake_case per this repo's API convention; amounts are raw
// minor units at this DB/DTO boundary (internal/money.Money everywhere else).
type Voucher struct {
	ID                  string `json:"id"`
	HolderLabel         string `json:"holder_label"`
	OriginalAmountMinor int64  `json:"original_amount"`
	BalanceMinor        int64  `json:"balance"`
	Currency            string `json:"currency"`
	VoucherType         string `json:"voucher_type"`
	// Purpose is VoucherPurposeMulti or VoucherPurposeSingle (migration
	// 036, ut-docs#1037). CreateVoucher defaults an empty value to multi.
	Purpose string `json:"purpose"`
	// IssueVATRateBP is the basis-point rate a single-purpose voucher was
	// taxed at when issued; nil for a multi-purpose voucher. A pointer
	// because a real 0% rate must stay distinguishable from "no rate".
	IssueVATRateBP *int   `json:"issue_vat_rate_bp"`
	Status         string `json:"status"`
	IssuedSaleID   string `json:"issued_sale_id"`
	CreatedAt      string `json:"created_at"`
}

// VoucherTransaction is one voucher_transactions row — a single issue,
// redemption, manager adjustment or top-up event against a voucher's balance.
type VoucherTransaction struct {
	ID          string `json:"id"`
	VoucherID   string `json:"voucher_id"`
	SaleID      string `json:"sale_id"`
	Type        string `json:"type"`   // "issue" | "redemption" | "adjustment" | "top_up"
	AmountMinor int64  `json:"amount"` // signed for an "adjustment" (new − old)
	CreatedAt   string `json:"created_at"`
	// ActorUserID / Reason (ut-docs#4253, migration 074) are set only on an
	// "adjustment" — the manager who corrected the balance and why.
	ActorUserID string `json:"actor_user_id,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// CreateVoucher writes one vouchers row. tx may be nil (direct exec) or the
// caller's open transaction — pos.CompleteSale passes its sale transaction so
// the liability lands atomically with the sale that issued it.
func (r *POSRepo) CreateVoucher(ctx context.Context, tx *sql.Tx, v Voucher) error {
	if v.ID == "" {
		return fmt.Errorf("create voucher: id is required")
	}
	if v.OriginalAmountMinor <= 0 {
		return fmt.Errorf("create voucher: amount must be > 0")
	}
	if v.VoucherType == "" {
		v.VoucherType = "multi_purpose"
	}
	if v.Purpose == "" {
		v.Purpose = VoucherPurposeMulti
	}
	if v.Status == "" {
		v.Status = "active"
	}
	_, err := r.exec(tx).ExecContext(ctx, `
INSERT INTO vouchers (id, holder_label, original_amount, balance, currency, voucher_type, purpose, issue_vat_rate_bp, status, issued_sale_id, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, v.ID, nullIfEmpty(v.HolderLabel), v.OriginalAmountMinor, v.BalanceMinor, v.Currency, v.VoucherType, v.Purpose, nullableInt(v.IssueVATRateBP), v.Status, nullIfEmpty(v.IssuedSaleID), v.CreatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("create voucher %q: %w", v.ID, ErrVoucherIDExists)
		}
		return fmt.Errorf("create voucher: %w", err)
	}
	return nil
}

// RecordVoucherTransaction writes one voucher_transactions row (an issue, a
// redemption or — ut-docs#4252, migration 080 — a top-up). It records the
// event only — debiting the balance is DebitVoucherForRedemption's job and
// crediting it TopUpVoucher's, so the two must be called together (in the
// same transaction). An 'adjustment' is never written here: it carries an
// actor and a reason (AdjustVoucherBalance).
func (r *POSRepo) RecordVoucherTransaction(ctx context.Context, tx *sql.Tx, t VoucherTransaction) error {
	if t.Type != "issue" && t.Type != "redemption" && t.Type != "top_up" {
		return fmt.Errorf("record voucher transaction: invalid type %q", t.Type)
	}
	if t.AmountMinor <= 0 {
		return fmt.Errorf("record voucher transaction: amount must be > 0")
	}
	_, err := r.exec(tx).ExecContext(ctx, `
INSERT INTO voucher_transactions (id, voucher_id, sale_id, type, amount, created_at)
VALUES (?, ?, ?, ?, ?, ?)
`, t.ID, t.VoucherID, nullIfEmpty(t.SaleID), t.Type, t.AmountMinor, t.CreatedAt)
	if err != nil {
		// The partial unique index names its own columns in SQLite's
		// message ("UNIQUE constraint failed: voucher_transactions.voucher_id,
		// voucher_transactions.sale_id"), which is how this is told apart
		// from a collision on the row's own PRIMARY KEY id.
		if isUniqueViolation(err) && strings.Contains(err.Error(), "voucher_transactions.voucher_id") {
			return fmt.Errorf("record voucher transaction %q/%q: %w", t.VoucherID, t.SaleID, ErrVoucherRedemptionAlreadyRecorded)
		}
		return fmt.Errorf("record voucher transaction: %w", err)
	}
	return nil
}

// voucherRedemptionRow finds the single 'redemption' voucher_transactions row
// for (voucherID, saleID) — at most one can exist (ux_voucher_tx_redemption_once).
// found=false with a nil error when there is none. Shared by
// VoucherRedemptionRecorded, ReserveVoucherRedemption's idempotent-retry
// branch and ReleaseVoucherRedemption, so all three agree on exactly what
// "already recorded" means.
func (r *POSRepo) voucherRedemptionRow(ctx context.Context, tx *sql.Tx, voucherID, saleID string) (id string, amountMinor int64, found bool, err error) {
	if voucherID == "" || saleID == "" {
		return "", 0, false, nil
	}
	err = r.exec(tx).QueryRowContext(ctx, `
SELECT id, amount FROM voucher_transactions
WHERE voucher_id = ? AND sale_id = ? AND type = 'redemption'
LIMIT 1`, voucherID, saleID).Scan(&id, &amountMinor)
	if err == sql.ErrNoRows {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("voucher redemption row: %w", err)
	}
	return id, amountMinor, true, nil
}

// VoucherRedemptionRecorded reports whether a 'redemption' transaction
// already exists for this exact (voucherID, saleID) pair — the idempotency
// check both ReserveVoucherRedemption and pos.CompleteSale's own redemption
// step use to recognize a debit already applied elsewhere (ut-docs#1716,
// ADR-0084 Decision 2). The pair is the key: the same voucher redeemed in a
// DIFFERENT sale is a different redemption and reports false. tx may be nil
// for a direct read, or the caller's open transaction — pos.CompleteSale
// passes its sale transaction so the check and the debit it guards can never
// observe different states.
func (r *POSRepo) VoucherRedemptionRecorded(ctx context.Context, tx *sql.Tx, voucherID, saleID string) (bool, error) {
	_, _, found, err := r.voucherRedemptionRow(ctx, tx, voucherID, saleID)
	return found, err
}

// ReserveVoucherRedemption is the atomic, idempotent primary-side debit
// behind POST /api/sync/vouchers/{id}/redeem (ADR-0084 Decision 1/2). Inside
// the caller's ONE transaction (tx must be non-nil — sync_vouchers.go owns
// begin/commit, so the pre-check and the debit below are serialized against
// every other writer by this database's BEGIN IMMEDIATE):
//
//   - A 'redemption' row already exists for (voucherID, saleID): this is a
//     retry of an already-applied reservation (the replica's first response
//     was lost) — debit NOTHING and return the same pre-debit snapshot the
//     first call returned (current balance + the recorded amount, status
//     'active'), so the caller cannot tell the retry from the original.
//   - Otherwise: DebitVoucherForRedemption(force=false) — the same
//     predicate-guarded UPDATE that makes a single till's local redemption
//     race-safe, now run on the primary's database for every online
//     cross-till redemption, which is the entire mechanism that closes the
//     two-till race (whichever of two concurrent reservations commits second
//     sees the reduced balance and loses `balance >= ?` cleanly) — then
//     RecordVoucherTransaction(type='redemption', SaleID=saleID). The
//     fail-closed sentinels (ErrVoucherNotFound / ErrVoucherNotActive /
//     ErrVoucherInsufficientBalance) propagate as-is.
//
// The returned Voucher is the PRE-debit snapshot (read under this same
// transaction, immediately before the debit), never the post-debit row: the
// replica hands it to EnsureVoucherLocalRow to seed its own local mirror,
// and its own imminent forced local debit (pos.CompleteSale with
// VoucherPreauthorized) then reduces that mirror by the same amount — handing
// it the already-debited number would double-count the reduction locally
// (brief addendum, correction 5). saleID is the idempotency key and must be
// non-empty.
func (r *POSRepo) ReserveVoucherRedemption(ctx context.Context, tx *sql.Tx, voucherID, saleID string, amountMinor int64, now string) (Voucher, error) {
	if tx == nil {
		return Voucher{}, fmt.Errorf("reserve voucher redemption: a transaction is required")
	}
	if voucherID == "" || saleID == "" {
		return Voucher{}, fmt.Errorf("reserve voucher redemption: voucher id and sale id are required")
	}
	if amountMinor <= 0 {
		return Voucher{}, fmt.Errorf("reserve voucher redemption: amount must be > 0")
	}
	_, recordedAmount, recorded, err := r.voucherRedemptionRow(ctx, tx, voucherID, saleID)
	if err != nil {
		return Voucher{}, fmt.Errorf("reserve voucher redemption: %w", err)
	}
	if recorded {
		if recordedAmount != amountMinor {
			return Voucher{}, fmt.Errorf("reserve voucher redemption %q for sale %s (recorded %d, retried at %d): %w",
				voucherID, saleID, recordedAmount, amountMinor, ErrVoucherRedemptionAmountMismatch)
		}
		v, err := r.GetVoucherBalance(ctx, tx, voucherID)
		if err != nil {
			return Voucher{}, err
		}
		// Reconstruct the pre-debit snapshot: this reservation only ever
		// succeeds against an 'active' voucher, and the recorded amount is
		// exactly what the first application took off the balance.
		v.BalanceMinor += recordedAmount
		v.Status = "active"
		return v, nil
	}
	before, err := r.GetVoucherBalance(ctx, tx, voucherID)
	if err != nil {
		return Voucher{}, err
	}
	if err := r.DebitVoucherForRedemption(ctx, tx, voucherID, amountMinor, false); err != nil {
		return Voucher{}, err
	}
	if err := r.RecordVoucherTransaction(ctx, tx, VoucherTransaction{
		ID:          uuid.NewString(),
		VoucherID:   voucherID,
		SaleID:      saleID,
		Type:        "redemption",
		AmountMinor: amountMinor,
		CreatedAt:   now,
	}); err != nil {
		return Voucher{}, err
	}
	return before, nil
}

// ReleaseVoucherRedemption is ReserveVoucherRedemption's inverse, behind
// POST /api/sync/vouchers/{id}/release (ADR-0084 Decision 3): the replica
// unwinds a reservation when a LATER payment in the same tender is refused
// or its own local pos.CompleteSale fails — synchronously, in the same
// request, before any local sale row exists, so there is never a journal
// entry for a released attempt that could race this. Inside the caller's ONE
// transaction (tx must be non-nil): no 'redemption' row for (voucherID,
// saleID) means nothing to release (already released, or never reserved —
// the refused-reservation case) and is a no-op success, never an error,
// which is what makes it safe to fire for every voucher a tender touched.
// Found: delete that row, credit the balance back by its amount, and flip a
// fully-drained 'redeemed' voucher back to 'active'. A 'void' voucher is
// never resurrected: only its bookkeeping row is dropped, balance and status
// stay exactly as the void set them (a void is a different, worse problem
// than a reservation being unwound, same reasoning as DebitVoucherForRedemption's
// force path). In practice a reserved voucher cannot be voided mid-flight —
// VoidVouchersIssuedInSale refuses once balance != original_amount — so this
// is defence in depth, not a reachable path.
func (r *POSRepo) ReleaseVoucherRedemption(ctx context.Context, tx *sql.Tx, voucherID, saleID string) error {
	if tx == nil {
		return fmt.Errorf("release voucher redemption: a transaction is required")
	}
	rowID, amountMinor, found, err := r.voucherRedemptionRow(ctx, tx, voucherID, saleID)
	if err != nil {
		return fmt.Errorf("release voucher redemption: %w", err)
	}
	if !found {
		return nil
	}
	if _, err := r.exec(tx).ExecContext(ctx, `DELETE FROM voucher_transactions WHERE id = ?`, rowID); err != nil {
		return fmt.Errorf("release voucher redemption %q/%q: delete: %w", voucherID, saleID, err)
	}
	// Guarded on status the same way the debit is: 'void' is excluded from
	// the credit entirely (see the doc comment). n == 0 here can only mean
	// void, since the row just found references a vouchers row by FK.
	if _, err := r.exec(tx).ExecContext(ctx, `
UPDATE vouchers
SET balance = balance + ?,
    status = CASE WHEN status = 'redeemed' THEN 'active' ELSE status END
WHERE id = ? AND status IN ('active', 'redeemed')`, amountMinor, voucherID); err != nil {
		return fmt.Errorf("release voucher redemption %q/%q: credit: %w", voucherID, saleID, err)
	}
	return nil
}

// GetVoucherBalance returns one voucher's row — the outstanding liability
// (BalanceMinor) plus the stable identifier and holder label the acceptance
// criteria require to be queryable. ErrVoucherNotFound for an unknown id. tx
// may be nil for a direct read (every pre-ut-docs#1668 caller) or the
// caller's open transaction — needed by the cross-till redemption
// write-through (sync_vouchers.go, ut-docs#1668), which must read the
// PRE-debit snapshot under the SAME transaction DebitVoucherForRedemption
// then validates and debits, so the two can never observe different values.
func (r *POSRepo) GetVoucherBalance(ctx context.Context, tx *sql.Tx, id string) (Voucher, error) {
	var v Voucher
	var holder, issuedSale sql.NullString
	var rate sql.NullInt64
	err := r.exec(tx).QueryRowContext(ctx, `
SELECT id, holder_label, original_amount, balance, currency, voucher_type, purpose, issue_vat_rate_bp, status, issued_sale_id, created_at
FROM vouchers WHERE id = ?`, id).
		Scan(&v.ID, &holder, &v.OriginalAmountMinor, &v.BalanceMinor, &v.Currency, &v.VoucherType, &v.Purpose, &rate, &v.Status, &issuedSale, &v.CreatedAt)
	if err == sql.ErrNoRows {
		return v, fmt.Errorf("voucher %q: %w", id, ErrVoucherNotFound)
	}
	if err != nil {
		return v, fmt.Errorf("get voucher balance: %w", err)
	}
	v.HolderLabel = holder.String
	v.IssuedSaleID = issuedSale.String
	if rate.Valid {
		bp := int(rate.Int64)
		v.IssueVATRateBP = &bp
	}
	return v, nil
}

// VouchersIssuedInSale returns every voucher saleID issued, in the order
// the sale wrote them (created_at, then insertion order — one sale's
// vouchers share a timestamp), void ones included: the printed receipt
// rebuilds its voucher block from this on every print and reprint
// (ut-docs#4224) and marks a void one rather than dropping it.
func (r *POSRepo) VouchersIssuedInSale(ctx context.Context, saleID string) ([]Voucher, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT id, holder_label, original_amount, balance, currency, status, created_at
FROM vouchers WHERE issued_sale_id = ? ORDER BY created_at, rowid`, saleID)
	if err != nil {
		return nil, fmt.Errorf("vouchers issued in sale: %w", err)
	}
	defer rows.Close()
	var out []Voucher
	for rows.Next() {
		v := Voucher{IssuedSaleID: saleID}
		var holder sql.NullString
		if err := rows.Scan(&v.ID, &holder, &v.OriginalAmountMinor, &v.BalanceMinor, &v.Currency, &v.Status, &v.CreatedAt); err != nil {
			return nil, fmt.Errorf("vouchers issued in sale: scan: %w", err)
		}
		v.HolderLabel = holder.String
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("vouchers issued in sale: %w", err)
	}
	return out, nil
}

// nullableInt maps a *int to the NULL-or-value shape a nullable INTEGER
// column wants (nil -> NULL), the *int counterpart of nullIfEmpty.
func nullableInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// RedeemSinglePurposeVoucher is the single-purpose redemption (ut-docs#1037):
// the hand-over of the specific, already-taxed good a 'single_purpose'
// voucher was sold for. Inside the caller's transaction (tx may be nil for a
// direct exec), fail-closed in order: unknown id -> ErrVoucherNotFound;
// purpose != 'single_purpose' -> ErrVoucherNotSinglePurpose (a multi-purpose
// voucher is PAYMENT and goes through DebitVoucherForRedemption from the
// tender path, never here); status != 'active' -> ErrVoucherNotActive
// (already redeemed, or voided). Then, in one guarded UPDATE (the same
// predicates-repeated-in-the-WHERE pattern DebitVoucherForRedemption uses,
// so a concurrent redemption between the read and this write loses cleanly
// with ErrVoucherNotActive rather than double-recording), the balance goes
// to 0 and status to 'redeemed' — all-or-nothing, a single-purpose voucher
// is never partly redeemed — and one 'redemption' voucher_transactions row
// is written for the FULL original_amount.
//
// saleID is optional and purely informational: the same soft, FK-less
// reference this file's header documents for every other sale_id here. No
// sales row is read or written and no tax figure moves — the VAT on this
// consideration was declared by the issuing sale (pos.computeSaleTotals),
// which is the whole point of the single-purpose kind. Returns the
// post-redemption row.
func (r *POSRepo) RedeemSinglePurposeVoucher(ctx context.Context, tx *sql.Tx, voucherID, saleID, now string) (Voucher, error) {
	if voucherID == "" {
		return Voucher{}, fmt.Errorf("redeem single-purpose voucher: id is required")
	}
	before, err := r.GetVoucherBalance(ctx, tx, voucherID)
	if err != nil {
		return Voucher{}, err
	}
	if before.Purpose != VoucherPurposeSingle {
		return Voucher{}, fmt.Errorf("voucher %q (purpose %s): %w", voucherID, before.Purpose, ErrVoucherNotSinglePurpose)
	}
	if before.Status != "active" {
		return Voucher{}, fmt.Errorf("voucher %q (status %s): %w", voucherID, before.Status, ErrVoucherNotActive)
	}
	res, err := r.exec(tx).ExecContext(ctx, `
UPDATE vouchers
SET balance = 0, status = 'redeemed'
WHERE id = ? AND status = 'active' AND purpose = 'single_purpose'`, voucherID)
	if err != nil {
		return Voucher{}, fmt.Errorf("redeem single-purpose voucher %q: %w", voucherID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Voucher{}, fmt.Errorf("redeem single-purpose voucher %q: rows affected: %w", voucherID, err)
	}
	if n != 1 {
		// The pre-read passed, so only a concurrent redemption/void between
		// the read and this write can get here.
		return Voucher{}, fmt.Errorf("voucher %q: %w", voucherID, ErrVoucherNotActive)
	}
	if err := r.RecordVoucherTransaction(ctx, tx, VoucherTransaction{
		ID:          uuid.NewString(),
		VoucherID:   voucherID,
		SaleID:      saleID,
		Type:        "redemption",
		AmountMinor: before.OriginalAmountMinor,
		CreatedAt:   now,
	}); err != nil {
		return Voucher{}, err
	}
	return r.GetVoucherBalance(ctx, tx, voucherID)
}

// EnsureVoucherLocalRow inserts v as this till's local mirror of a voucher it
// has never seen before — used when a replica is about to redeem a voucher
// that was just validated and debited on the PRIMARY (the cross-till
// write-through, ut-docs#1668) but has no local vouchers row at all yet (it
// was issued at a different till). INSERT OR IGNORE: if a local row already
// exists — this till issued the voucher itself, or has redeemed against it
// before — it is left completely untouched. This must only ever fill a
// genuine gap, never clobber this till's own more-recent local view, which
// is exactly the hazard ut-docs#1668 ruled out for a periodic primary-wins
// sync of this table. v.BalanceMinor/Status must be the PRE-redemption
// snapshot (GetVoucherBalance's "before" read) — the caller's own local
// DebitVoucherForRedemption call, right after this, performs the actual
// local debit against whatever row now exists (the just-inserted mirror, or
// this till's own untouched pre-existing row).
func (r *POSRepo) EnsureVoucherLocalRow(ctx context.Context, tx *sql.Tx, v Voucher) error {
	if v.ID == "" {
		return fmt.Errorf("ensure voucher local row: id is required")
	}
	if v.VoucherType == "" {
		v.VoucherType = "multi_purpose"
	}
	if v.Purpose == "" {
		v.Purpose = VoucherPurposeMulti
	}
	if v.Status == "" {
		v.Status = "active"
	}
	_, err := r.exec(tx).ExecContext(ctx, `
INSERT OR IGNORE INTO vouchers (id, holder_label, original_amount, balance, currency, voucher_type, purpose, issue_vat_rate_bp, status, issued_sale_id, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, v.ID, nullIfEmpty(v.HolderLabel), v.OriginalAmountMinor, v.BalanceMinor, v.Currency, v.VoucherType, v.Purpose, nullableInt(v.IssueVATRateBP), v.Status, nullIfEmpty(v.IssuedSaleID), v.CreatedAt)
	if err != nil {
		return fmt.Errorf("ensure voucher local row %q: %w", v.ID, err)
	}
	return nil
}

// CheckVoucherRedeemable is DebitVoucherForRedemption's non-forced refusal
// rule on its own, with no write: the same checks in the same order, against
// a row the caller already read (this till's, or the main till's answer).
// The tender path runs it BEFORE any payment plugin authorizes, so a voucher
// the sale would refuse never lets a card be charged first (ut-docs#8655).
// An early copy, never a replacement: the balance can change before the sale
// commits, and DebitVoucherForRedemption still decides there.
func CheckVoucherRedeemable(v Voucher, amountMinor int64) error {
	if v.Purpose != VoucherPurposeMulti {
		return fmt.Errorf("voucher %q (purpose %s): %w", v.ID, v.Purpose, ErrVoucherNotMultiPurpose)
	}
	if v.Status != "active" {
		return fmt.Errorf("voucher %q (status %s): %w", v.ID, v.Status, ErrVoucherNotActive)
	}
	if v.BalanceMinor < amountMinor {
		return fmt.Errorf("voucher %q (balance %d, tendered %d): %w", v.ID, v.BalanceMinor, amountMinor, ErrVoucherInsufficientBalance)
	}
	return nil
}

// DebitVoucherForRedemption validates and debits one voucher's balance by
// amountMinor inside the caller's transaction (tx may be nil for a direct
// exec, e.g. in tests). Fail-closed, in order: unknown id ->
// ErrVoucherNotFound; status == 'void' -> ErrVoucherNotActive; balance <
// amountMinor -> ErrVoucherInsufficientBalance (overspend rejected outright,
// never clamped). Draining the balance to exactly zero flips status to
// 'redeemed'.
//
// force (ut-docs#1053) relaxes the balance check AND, necessarily, the
// status check: when true, an overdraft debits anyway and the balance goes
// negative — the LAN-sync journal replay path's genuine-offline-double-spend
// case, where the money already moved at the remote till, so rejecting here
// would poison that replica's journal forever (same reasoning as
// pos.SaleInput.AllowNegativeInventory for stock). Under force, a voucher
// whose balance was already exactly drained by an earlier replay — status
// 'redeemed', the single most likely double-spend shape (a customer spending
// the whole face value at two tills before either synced) — is still
// debitable; only 'void' stays a hard reject even under force, since a
// voided voucher is a different, worse problem than a balance/status race
// caused by replay ordering. The caller surfaces the resulting negative
// balance as a back-office Problem. ErrVoucherNotFound always stays a hard
// reject: an unknown id under force still needs a real fix (a pre-1.3.0
// voucher never journaled, or a genuinely bad id), not a silent debit.
// Every non-replay caller passes force=false, where status != 'active' still
// rejects exactly as before (a redeemed/void voucher can't be redeemed
// again from a live till).
func (r *POSRepo) DebitVoucherForRedemption(ctx context.Context, tx *sql.Tx, voucherID string, amountMinor int64, force bool) error {
	if amountMinor <= 0 {
		return fmt.Errorf("debit voucher: amount must be > 0")
	}
	var balance int64
	var status, purpose string
	err := r.exec(tx).QueryRowContext(ctx, `SELECT balance, status, purpose FROM vouchers WHERE id = ?`, voucherID).Scan(&balance, &status, &purpose)
	if err == sql.ErrNoRows {
		return fmt.Errorf("voucher %q: %w", voucherID, ErrVoucherNotFound)
	}
	if err != nil {
		return fmt.Errorf("debit voucher: %w", err)
	}
	// Double-tax guard (ut-docs#1037): a single-purpose voucher's VAT was
	// declared by the sale that issued it, so it is never PAYMENT — see
	// ErrVoucherNotMultiPurpose. Checked before status/balance and
	// regardless of force, and repeated in both UPDATE predicates below.
	if purpose != VoucherPurposeMulti {
		return fmt.Errorf("voucher %q (purpose %s): %w", voucherID, purpose, ErrVoucherNotMultiPurpose)
	}
	// force widens the acceptable pre-read status from just 'active' to
	// 'active' or 'redeemed' — 'void' is excluded either way, both here and
	// in the UPDATE predicate below, so a genuinely voided voucher can never
	// be force-debited.
	statusOK := status == "active" || (force && status == "redeemed")
	if !statusOK {
		return fmt.Errorf("voucher %q (status %s): %w", voucherID, status, ErrVoucherNotActive)
	}
	if !force && balance < amountMinor {
		return fmt.Errorf("voucher %q (balance %d, tendered %d): %w", voucherID, balance, amountMinor, ErrVoucherInsufficientBalance)
	}
	// The guard predicates (balance >= ?, status = 'active') are repeated in
	// the UPDATE itself so a concurrent debit between the read above and this
	// write can never take the balance negative — the affected-rows check
	// turns a lost race into a clean refusal instead of a silent overdraw.
	// Under force the balance predicate is dropped (a negative balance is
	// the point) and the status predicate widens to ('active','redeemed')
	// to match the pre-read check above — 'void' stays excluded either way,
	// so a concurrent void between read and write still loses cleanly.
	query := `
UPDATE vouchers
SET balance = balance - ?,
    status = CASE WHEN balance - ? = 0 THEN 'redeemed' ELSE status END
WHERE id = ? AND status = 'active' AND balance >= ? AND purpose = 'multi_purpose'`
	args := []any{amountMinor, amountMinor, voucherID, amountMinor}
	if force {
		query = `
UPDATE vouchers
SET balance = balance - ?,
    status = CASE WHEN balance - ? = 0 THEN 'redeemed' ELSE status END
WHERE id = ? AND status IN ('active', 'redeemed') AND purpose = 'multi_purpose'`
		args = []any{amountMinor, amountMinor, voucherID}
	}
	res, err := r.exec(tx).ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("debit voucher: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		// A RowsAffected failure is a driver/DB fault, not evidence the
		// guard refused — reporting it as "insufficient balance" (the old
		// `_`-discard did exactly that) would mislabel an internal error as
		// a customer-facing business rejection (review minor F8).
		return fmt.Errorf("debit voucher: rows affected: %w", err)
	}
	if n != 1 {
		if force {
			// The only predicate left is status IN ('active','redeemed') —
			// a concurrent void won the race between the read and this
			// write (draining to 'redeemed' no longer excludes the row).
			return fmt.Errorf("voucher %q: %w", voucherID, ErrVoucherNotActive)
		}
		return fmt.Errorf("voucher %q: %w", voucherID, ErrVoucherInsufficientBalance)
	}
	return nil
}

// SaleHasVoucherIssueOrTopUp reports whether the sale issued a voucher or
// topped one up (a 'issue' or 'top_up' ledger row carries its sale_id). An
// additional till uses it to refuse voiding such a sale: the main till holds
// the value through the sales journal and never learns of a local void
// (ut-docs#5133).
func (r *POSRepo) SaleHasVoucherIssueOrTopUp(ctx context.Context, tx *sql.Tx, saleID string) (bool, error) {
	var has bool
	if err := r.exec(tx).QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM voucher_transactions WHERE sale_id = ? AND type IN ('issue','top_up'))`, saleID).Scan(&has); err != nil {
		return false, fmt.Errorf("sale voucher issue/top-up check: %w", err)
	}
	return has, nil
}

// VoidVouchersIssuedInSale voids every voucher whose 'issue' transaction
// belongs to saleID, inside the caller's transaction — the voucher side of
// voiding the sale that sold them (ut-docs#1008 review, blocker F2). For each
// such voucher, in one guarded UPDATE (the same predicates-repeated-in-the-
// WHERE pattern DebitVoucherForRedemption uses, so a concurrent redemption
// between read and write loses cleanly): a genuinely untouched voucher
// (status 'active', balance still == original_amount) becomes status 'void'
// with balance 0. A voucher already partly or fully redeemed — or one a
// concurrent redemption touches mid-void — fails the whole call with
// ErrVoucherRedeemedCannotVoid, rolling the sale void back. A voucher already
// 'void' (the sale was voided before) is skipped: re-voiding is idempotent.
//
// A sale can also have TOPPED UP existing vouchers (ut-docs#4252, 'top_up'
// rows): those vouchers are not voided — they existed before this sale —
// but the credit the sale added is taken back (reverseTopUpsInSale below).
func (r *POSRepo) VoidVouchersIssuedInSale(ctx context.Context, tx *sql.Tx, saleID string) error {
	if err := r.reverseTopUpsInSale(ctx, tx, saleID); err != nil {
		return err
	}
	rows, err := r.exec(tx).QueryContext(ctx, `
SELECT DISTINCT voucher_id FROM voucher_transactions WHERE sale_id = ? AND type = 'issue'`, saleID)
	if err != nil {
		return fmt.Errorf("void vouchers for sale: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("void vouchers for sale: scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("void vouchers for sale: %w", err)
	}
	rows.Close()

	for _, id := range ids {
		res, err := r.exec(tx).ExecContext(ctx, `
UPDATE vouchers
SET status = 'void', balance = 0
WHERE id = ? AND status = 'active' AND balance = original_amount`, id)
		if err != nil {
			return fmt.Errorf("void voucher %q: %w", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("void voucher %q: rows affected: %w", id, err)
		}
		if n == 1 {
			continue
		}
		// The guarded UPDATE refused — find out why. Already 'void' means a
		// previous void of this sale got here first: idempotent, skip.
		// Anything else ('redeemed', or 'active' with balance <
		// original_amount) means value has left this voucher — fail closed.
		var status string
		err = r.exec(tx).QueryRowContext(ctx, `SELECT status FROM vouchers WHERE id = ?`, id).Scan(&status)
		if err == sql.ErrNoRows {
			return fmt.Errorf("void voucher %q: %w", id, ErrVoucherNotFound)
		}
		if err != nil {
			return fmt.Errorf("void voucher %q: %w", id, err)
		}
		if status == "void" {
			continue
		}
		return fmt.Errorf("voucher %q (status %s): %w", id, status, ErrVoucherRedeemedCannotVoid)
	}
	return nil
}

// topUpReversalIDPrefix + the top_up row's own id is the id of the
// 'adjustment' row that takes that top-up back when its sale is voided.
const topUpReversalIDPrefix = "topup-void:"

// reverseTopUpsInSale takes back every top-up saleID made (ut-docs#4252),
// inside the caller's transaction: for each 'top_up' row of the sale, a
// guarded debit of its amount (the predicates-in-the-WHERE pattern
// DebitVoucherForRedemption uses: active, multi-purpose, balance >= amount)
// plus one 'adjustment' row of −amount carrying the voided sale's id, so the
// voucher's history still adds up to its balance and shows where the money
// went. A balance below the top-up — the customer has already spent some of
// what was added — refuses the whole void with ErrVoucherRedeemedCannotVoid,
// exactly like an issued voucher that has been spent; draining to 0 leaves
// the voucher 'redeemed' (Used up).
//
// Idempotency (a repeat void must never debit twice): the reversal row's id
// is DETERMINISTIC — topUpReversalIDPrefix + the top_up row's id — and is
// checked before the debit, so a second call finds the marker and skips.
// Why a ledger marker and not "only debit when the sale isn't already
// voided": the only caller, pos.UpdateSaleStatus, flips sales.status to
// 'voided' BEFORE calling this in the same transaction (and itself refuses
// voided → voided), so the sale's status can't tell a first void from a
// repeat one here; an issued voucher has its own 'void' status for that,
// but a topped-up voucher stays alive. The marker row is also the audit
// trail of the reversal, and it is an 'adjustment' (a signed balance
// change) rather than a new ledger type so migration 080's CHECK stays the
// four types the design names. The day-close never counts it: like the
// top_up row itself it carries the voided sale's id, and both range
// functions drop rows of a voided sale.
// A 'void' voucher is reversed too (ut-docs#4416): a forced top-up (journal
// replay, or an additional till's stale mirror) can credit a voided voucher,
// and voiding that paid sale must still take the credit back; it stays void.
func (r *POSRepo) reverseTopUpsInSale(ctx context.Context, tx *sql.Tx, saleID string) error {
	if saleID == "" {
		return nil
	}
	type topUpRow struct {
		id, voucherID string
		amount        int64
		created       string
	}
	rows, err := r.exec(tx).QueryContext(ctx, `
SELECT id, voucher_id, amount, created_at FROM voucher_transactions
WHERE sale_id = ? AND type = 'top_up' ORDER BY rowid`, saleID)
	if err != nil {
		return fmt.Errorf("reverse top-ups for sale: %w", err)
	}
	var tops []topUpRow
	for rows.Next() {
		var t topUpRow
		if err := rows.Scan(&t.id, &t.voucherID, &t.amount, &t.created); err != nil {
			rows.Close()
			return fmt.Errorf("reverse top-ups for sale: scan: %w", err)
		}
		tops = append(tops, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("reverse top-ups for sale: %w", err)
	}
	rows.Close()

	now := time.Now().UTC().Format(time.RFC3339)
	for _, t := range tops {
		reversalID := topUpReversalIDPrefix + t.id
		var one int
		err := r.exec(tx).QueryRowContext(ctx, `SELECT 1 FROM voucher_transactions WHERE id = ?`, reversalID).Scan(&one)
		if err == nil {
			continue // already reversed by an earlier void
		}
		if err != sql.ErrNoRows {
			return fmt.Errorf("reverse top-up %q: idempotency check: %w", t.id, err)
		}
		res, err := r.exec(tx).ExecContext(ctx, `
UPDATE vouchers
SET balance = balance - ?,
    status = CASE WHEN status = 'void' THEN 'void' WHEN balance - ? = 0 THEN 'redeemed' ELSE status END
WHERE id = ? AND status IN ('active', 'void') AND balance >= ? AND purpose = 'multi_purpose'`,
			t.amount, t.amount, t.voucherID, t.amount)
		if err != nil {
			return fmt.Errorf("reverse top-up of voucher %q: %w", t.voucherID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("reverse top-up of voucher %q: rows affected: %w", t.voucherID, err)
		}
		if n != 1 {
			var status string
			var balance int64
			err := r.exec(tx).QueryRowContext(ctx, `SELECT status, balance FROM vouchers WHERE id = ?`, t.voucherID).Scan(&status, &balance)
			if err == sql.ErrNoRows {
				return fmt.Errorf("reverse top-up of voucher %q: %w", t.voucherID, ErrVoucherNotFound)
			}
			if err != nil {
				return fmt.Errorf("reverse top-up of voucher %q: %w", t.voucherID, err)
			}
			return fmt.Errorf("voucher %q (status %s, balance %d, top-up %d): %w", t.voucherID, status, balance, t.amount, ErrVoucherRedeemedCannotVoid)
		}
		if _, err := r.exec(tx).ExecContext(ctx, `
INSERT INTO voucher_transactions (id, voucher_id, sale_id, type, amount, created_at)
VALUES (?, ?, ?, 'adjustment', ?, ?)`, reversalID, t.voucherID, saleID, -t.amount, now); err != nil {
			return fmt.Errorf("reverse top-up of voucher %q: record: %w", t.voucherID, err)
		}
	}
	return nil
}

// VoucherRangeSummary is the day-close voucher section (ut-docs#1008):
// how many vouchers were issued and redeemed in the window, and for how
// much (minor units) — reported DISTINCTLY from article revenue, never
// summed into it.
//
// ImportedCount/ImportedMinor (ut-docs#1834) is a separate bucket for
// opening-balance CSV imports (internal/pages/import_vouchers_page.go) —
// NOT folded into Issued. An import is a real liability but not a sale made
// at this till, so counting it as "Issued" would misrepresent the day's Z-
// report as if N vouchers were sold that day. Giving it its own bucket
// (rather than excluding it from the report entirely, as an earlier version
// of this fix did — review finding, ut-docs#1834) keeps the report
// internally consistent: every voucher_transactions row this till ever
// writes lands in EXACTLY one of Issued/Redeemed/Imported on SOME day's
// report, so summing every day's report still ties out to the liability
// actually on the books — an imported voucher later redeemed has a
// traceable origin in the report history, not a redemption with no
// matching issue anywhere.
type VoucherRangeSummary struct {
	IssuedCount   int   `json:"issued_count"`
	IssuedMinor   int64 `json:"issued"`
	RedeemedCount int   `json:"redeemed_count"`
	RedeemedMinor int64 `json:"redeemed"`
	ImportedCount int   `json:"imported_count"`
	ImportedMinor int64 `json:"imported"`
	// AdjustedCount/AdjustedMinor (ut-docs#4253): manager balance
	// corrections — no money moved, so never Issued/Redeemed and never in a
	// VAT band. AdjustedMinor is the SIGNED net of the window's corrections
	// (each row's amount is new − old), so the bucket still ties the day's
	// report out to the liability on the books.
	AdjustedCount int   `json:"adjusted_count"`
	AdjustedMinor int64 `json:"adjusted"`
}

// VouchersIssuedRedeemedForRange aggregates voucher_transactions over
// [from, to] inclusive of both ends, matched on the shop's LOCAL calendar day
// — the same date(created_at, 'localtime') BETWEEN date(?) AND date(?)
// convention dateRangeSummary and WorkerAllocationsSummary use (ut-docs#869:
// a bare UTC date() match silently aggregates the wrong calendar day on any
// non-UTC host, and this feature's pilot market — Germany — is non-UTC).
//
// A transaction whose own sale was VOIDED is excluded (ut-docs#1008 review,
// blocker F2): a voided sale drops out of the report's Gross/Net via the
// status filter, so still counting its voucher issue (or a redemption taken
// in a since-voided sale) here would report flows the till's takings no
// longer contain. LEFT JOIN, deliberately permissive on a MISSING sale row:
// sale_id is a soft reference with no FK (see the file header), and a sale
// archived by ResetTransactionHistory — physically gone from `sales` — was a
// real, non-voided sale whose voucher flows must keep counting; a void, by
// contrast, keeps its sales row (pos.UpdateSaleStatus never deletes), so
// `status = 'voided'` is reliably observable whenever it happened.
//
// A type='issue' row with sale_id IS NULL buckets as Imported, not Issued
// (ut-docs#1834): the only writer of such a row is
// internal/pages/import_vouchers_page.go's opening-balance CSV import — a
// migrating merchant's pre-existing voucher balance, not a sale made at
// this till. Every OTHER 'issue' row in this table (internal/pos/sales.go,
// the only other caller of RecordVoucherTransaction with type='issue')
// always carries a real, non-empty sale_id, so an imported row can never be
// misclassified as Issued, and a genuine sale-issued voucher can never be
// misclassified as Imported. See VoucherRangeSummary's own doc comment for
// why this is a separate bucket rather than an outright exclusion.
//
// Single-purpose vouchers (ut-docs#1037) are excluded ENTIRELY — issue and
// redemption rows alike (the `v.purpose = 'multi_purpose'` join below).
// This section is the LIABILITY reconciliation: eod_tax_bands.go's identity
// is sum(band.Gross) == Net − vouchers issued, and a single-purpose issue is
// revenue already inside a VAT band (taxed at issue), never a liability —
// counting it here would show its value twice on one Z-report and break
// that identity by exactly its amount. Its redemption is the hand-over of an
// already-taxed good with no money moving, so it is not a "Redeemed" flow
// either. The record of both stays in voucher_transactions itself.
func (r *POSRepo) VouchersIssuedRedeemedForRange(ctx context.Context, from, to string) (VoucherRangeSummary, error) {
	var out VoucherRangeSummary
	rows, err := r.db.QueryContext(ctx, `
SELECT vt.type, (vt.sale_id IS NULL), COUNT(*), COALESCE(SUM(vt.amount), 0)
FROM voucher_transactions vt
JOIN vouchers v ON v.id = vt.voucher_id AND v.purpose = 'multi_purpose'
LEFT JOIN sales s ON s.id = vt.sale_id
WHERE date(vt.created_at, 'localtime') BETWEEN date(?) AND date(?)
  AND (s.id IS NULL OR s.status != 'voided')
GROUP BY vt.type, (vt.sale_id IS NULL)`, from, to)
	if err != nil {
		return out, fmt.Errorf("vouchers issued/redeemed for range: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var txType string
		var isImported bool
		var count int
		var amount int64
		if err := rows.Scan(&txType, &isImported, &count, &amount); err != nil {
			return out, fmt.Errorf("vouchers issued/redeemed for range: scan: %w", err)
		}
		switch {
		case txType == "adjustment":
			// ut-docs#4253: an adjustment's sale_id is always NULL, so it
			// is matched on type first — before the NULL-sale Imported
			// case below could ever see it. Summed across both NULL/
			// non-NULL groups in case a future writer sets a sale id.
			out.AdjustedCount += count
			out.AdjustedMinor += amount
		case txType == "top_up":
			// ut-docs#4252: a top-up is a voucher SALE (the customer paid
			// for added value — a new 0% liability), so it is Issued, and
			// the eod_tax_bands identity (bands = Net − vouchers issued)
			// needs it there. Matched before the NULL-sale Imported case;
			// a top-up always carries its sale id. += because the issue
			// case below folds into the same bucket.
			out.IssuedCount += count
			out.IssuedMinor += amount
		case txType == "issue" && isImported:
			out.ImportedCount, out.ImportedMinor = count, amount
		case txType == "issue":
			out.IssuedCount += count
			out.IssuedMinor += amount
		case txType == "redemption":
			// A redemption always carries a real sale_id
			// (ReserveVoucherRedemption/pos.CompleteSale both require one
			// non-empty) — isImported is never true here in practice, but
			// the switch still only matches on txType for this case so a
			// future redemption-without-a-sale shape (none exists today)
			// would still count as Redeemed rather than silently vanish.
			out.RedeemedCount, out.RedeemedMinor = count, amount
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("vouchers issued/redeemed for range: %w", err)
	}
	return out, nil
}

// VouchersIssuedRedeemedForInstantWindow is VouchersIssuedRedeemedForRange's
// close-to-close sibling (ADR-0066 Decision 2, ut-docs#1140): the same
// issue/redemption/imported aggregation with the same voided-sale exclusion
// (LEFT JOIN, permissive on a MISSING sale row — see the range function's
// doc comment for why an archived-away sale must keep counting while a void
// must not) and the same Imported bucket (ut-docs#1834, see the range
// function's doc comment and VoucherRangeSummary's own), over a half-open
// [from, to) INSTANT window — see
// pos_repo.go's instantWindow for the comparison form and the zero-`from`
// (till's first-ever close) unbounded case. Called out explicitly by the
// ADR precisely because it lives in a different file than the fragments
// inside dateRangeSummaryInstant itself and is easy to miss. Same
// single-purpose exclusion as the range function (ut-docs#1037 — see its
// doc comment for why).
func (r *POSRepo) VouchersIssuedRedeemedForInstantWindow(ctx context.Context, from, to time.Time) (VoucherRangeSummary, error) {
	win, args := instantWindow("vt.created_at", from, to)
	var out VoucherRangeSummary
	rows, err := r.db.QueryContext(ctx, `
SELECT vt.type, (vt.sale_id IS NULL), COUNT(*), COALESCE(SUM(vt.amount), 0)
FROM voucher_transactions vt
JOIN vouchers v ON v.id = vt.voucher_id AND v.purpose = 'multi_purpose'
LEFT JOIN sales s ON s.id = vt.sale_id
WHERE `+win+`
  AND (s.id IS NULL OR s.status != 'voided')
GROUP BY vt.type, (vt.sale_id IS NULL)`, args...)
	if err != nil {
		return out, fmt.Errorf("vouchers issued/redeemed for instant window: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var txType string
		var isImported bool
		var count int
		var amount int64
		if err := rows.Scan(&txType, &isImported, &count, &amount); err != nil {
			return out, fmt.Errorf("vouchers issued/redeemed for instant window: scan: %w", err)
		}
		switch {
		case txType == "adjustment":
			// ut-docs#4253 — see VouchersIssuedRedeemedForRange.
			out.AdjustedCount += count
			out.AdjustedMinor += amount
		case txType == "top_up":
			// ut-docs#4252 — see VouchersIssuedRedeemedForRange.
			out.IssuedCount += count
			out.IssuedMinor += amount
		case txType == "issue" && isImported:
			out.ImportedCount, out.ImportedMinor = count, amount
		case txType == "issue":
			out.IssuedCount += count
			out.IssuedMinor += amount
		case txType == "redemption":
			out.RedeemedCount, out.RedeemedMinor = count, amount
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("vouchers issued/redeemed for instant window: %w", err)
	}
	return out, nil
}

// VoucherFilter narrows ListVouchers (the Gift vouchers page, ut-docs#4251).
// Query is a case-insensitive substring of the voucher number or the holder
// label, accented letters included (wildcard characters in it match
// themselves). The match is done in Go on SearchFold, not SQL LIKE, since
// SQLite's LIKE folds ASCII only (ut-docs#4257, #4650): Turkish dotless ı,
// final sigma, ß↔ss and an NFD paste meet too.
// Status is "" (all) or one of active / redeemed / void — anything else is
// refused rather than silently widened to "all". Limit <= 0 means unbounded (the CSV
// export); the page passes a bound.
type VoucherFilter struct {
	Query  string
	Status string
	Limit  int
}

// VoucherListRow is one vouchers row plus the receipt number of the sale
// that issued it — empty when there is no issuing sale (an imported
// opening balance) or that sale is no longer in `sales` (archived by a
// transaction-history reset; issued_sale_id is a soft reference, see this
// file's header), so the page links /journal/{receipt} only when one exists.
type VoucherListRow struct {
	Voucher
	IssuedReceiptNo string `json:"issued_receipt_no"`
}

// VoucherHistoryRow is one voucher_transactions row plus the receipt number
// of its sale (empty for an imported opening balance or an archived sale).
type VoucherHistoryRow struct {
	VoucherTransaction
	ReceiptNo string `json:"receipt_no"`
	// ActorName is the correcting manager's display name when this till
	// knows the user (empty otherwise).
	ActorName string `json:"actor_name"`
}

// ListVouchers lists vouchers newest first (created_at, then insertion
// order) for the Gift vouchers page and its CSV export (ut-docs#4251).
// Read-only. The status filter runs in SQL; the text search runs in Go,
// because SQLite's LIKE folds ASCII letters only, so "MÜLLER" would never
// find "Müller" (ut-docs#4257). Rows are scanned newest first and kept when
// the folded query is a substring of the folded voucher number or holder
// label (SearchFold, ut-docs#4650), so wildcard characters match
// only themselves. With a query, Limit is applied in Go once enough rows
// match; without one it is the SQL LIMIT. No migration or folded column: the
// vouchers table is small (a shop's gift vouchers), so one pass is cheap.
func (r *POSRepo) ListVouchers(ctx context.Context, f VoucherFilter) ([]VoucherListRow, error) {
	where := []string{"1=1"}
	var args []any
	switch f.Status {
	case "":
	case "active", "redeemed", "void":
		where = append(where, "v.status = ?")
		args = append(args, f.Status)
	default:
		return nil, fmt.Errorf("list vouchers: unknown status %q", f.Status)
	}
	q := SearchFold(f.Query)
	query := `
SELECT v.id, v.holder_label, v.original_amount, v.balance, v.currency, v.voucher_type, v.purpose,
       v.issue_vat_rate_bp, v.status, v.issued_sale_id, v.created_at, COALESCE(s.receipt_no, '')
FROM vouchers v
LEFT JOIN sales s ON s.id = v.issued_sale_id
WHERE ` + strings.Join(where, " AND ") + `
ORDER BY v.created_at DESC, v.rowid DESC`
	if f.Limit > 0 && q == "" {
		query += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list vouchers: %w", err)
	}
	defer rows.Close()
	var out []VoucherListRow
	for rows.Next() {
		var row VoucherListRow
		var holder, issuedSale sql.NullString
		var rate sql.NullInt64
		if err := rows.Scan(&row.ID, &holder, &row.OriginalAmountMinor, &row.BalanceMinor, &row.Currency, &row.VoucherType,
			&row.Purpose, &rate, &row.Status, &issuedSale, &row.CreatedAt, &row.IssuedReceiptNo); err != nil {
			return nil, fmt.Errorf("list vouchers: scan: %w", err)
		}
		row.HolderLabel = holder.String
		if q != "" && !strings.Contains(SearchFold(row.ID), q) && !strings.Contains(SearchFold(row.HolderLabel), q) {
			continue
		}
		row.IssuedSaleID = issuedSale.String
		if rate.Valid {
			bp := int(rate.Int64)
			row.IssueVATRateBP = &bp
		}
		out = append(out, row)
		if q != "" && f.Limit > 0 && len(out) >= f.Limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list vouchers: %w", err)
	}
	return out, nil
}

// VoucherTransactions returns one voucher's issue/redemption/adjustment/top-up history in time
// order (created_at, then insertion order) for the voucher detail page
// (ut-docs#4251). ErrVoucherNotFound when no such voucher exists, so the
// page can tell "unknown number" from "no history yet".
func (r *POSRepo) VoucherTransactions(ctx context.Context, voucherID string) ([]VoucherHistoryRow, error) {
	var exists int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM vouchers WHERE id = ?`, voucherID).Scan(&exists)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("voucher %q: %w", voucherID, ErrVoucherNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("voucher transactions: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT vt.id, vt.voucher_id, COALESCE(vt.sale_id, ''), vt.type, vt.amount, vt.created_at, COALESCE(s.receipt_no, ''),
       COALESCE(vt.actor_user_id, ''), COALESCE(vt.reason, ''), COALESCE(u.display_name, '')
FROM voucher_transactions vt
LEFT JOIN sales s ON s.id = vt.sale_id
LEFT JOIN users u ON u.id = vt.actor_user_id
WHERE vt.voucher_id = ?
ORDER BY vt.created_at, vt.rowid`, voucherID)
	if err != nil {
		return nil, fmt.Errorf("voucher transactions: %w", err)
	}
	defer rows.Close()
	var out []VoucherHistoryRow
	for rows.Next() {
		var h VoucherHistoryRow
		if err := rows.Scan(&h.ID, &h.VoucherID, &h.SaleID, &h.Type, &h.AmountMinor, &h.CreatedAt, &h.ReceiptNo,
			&h.ActorUserID, &h.Reason, &h.ActorName); err != nil {
			return nil, fmt.Errorf("voucher transactions: scan: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("voucher transactions: %w", err)
	}
	return out, nil
}

// Manager balance correction (ut-docs#4253). A correction moves no money:
// it records a signed 'adjustment' voucher_transactions row (migration 074)
// with who made it and why, sets the voucher's balance, and writes an
// audit_log row — all in one transaction.

// maxVoucherAdjustmentReasonRunes bounds the operator-typed reason.
const maxVoucherAdjustmentReasonRunes = 200

// ErrVoucherAdjustmentInvalid is a correction the till refuses outright: a
// new balance below zero or above the till's item price ceiling
// (maxItemPriceMinor — the same bound a voucher's face value meets at
// issue), a missing adjustment/voucher id, or an adjustment id already used
// for something else (another voucher, another ledger type, or a different
// correction of the same voucher).
var ErrVoucherAdjustmentInvalid = errors.New("voucher adjustment is invalid")

// ErrVoucherAdjustmentReason is a correction without a usable reason: empty
// after trimming, or longer than 200 characters. Every correction is
// audited, so the reason is mandatory.
var ErrVoucherAdjustmentReason = errors.New("voucher adjustment needs a reason of 1 to 200 characters")

// ErrVoucherAdjustmentNoChange is a "correction" to the balance the voucher
// already has — nothing to record.
var ErrVoucherAdjustmentNoChange = errors.New("voucher adjustment does not change the balance")

// ErrVoucherBalanceChanged is the lost-update guard: the balance the
// manager saw (ExpectedBalanceMinor) is no longer the voucher's balance — a
// redemption or another correction landed in between — so the correction
// is refused rather than silently applied on top of a number nobody saw.
var ErrVoucherBalanceChanged = errors.New("voucher balance changed since it was read")

// VoucherAdjustment is one manager balance correction.
type VoucherAdjustment struct {
	// ID is the adjustment's voucher_transactions id, minted by the caller
	// (the page, or the replica that forwards it to the main till). It is
	// the idempotency key: a second call with the same ID and the same
	// request (delta new − expected, trimmed reason) applies nothing again
	// and answers the adjustment's own before/after; the same ID with a
	// different request → ErrVoucherAdjustmentInvalid.
	ID        string
	VoucherID string
	// ExpectedBalanceMinor is the balance the manager was looking at.
	ExpectedBalanceMinor int64
	NewBalanceMinor      int64
	Reason               string
	ActorUserID          string
	Now                  string
}

// AdjustVoucherBalance applies one manager correction (ut-docs#4253) and
// returns the voucher before and after it. tx may be the caller's open
// transaction; nil opens one here (BEGIN IMMEDIATE via the DSN) and commits.
//
// Fail-closed, in order: input checks (ids, 0 <= new balance <=
// maxItemPriceMinor, reason 1..200 runes after trimming) →
// ErrVoucherAdjustmentInvalid / ErrVoucherAdjustmentReason; an existing
// 'adjustment' row with this ID for this voucher and the same request →
// idempotent retry, nothing applied, answering that adjustment's own
// before (expected) / after (new) balance even if the live balance has
// moved since; the same ID with a different delta or reason →
// ErrVoucherAdjustmentInvalid; unknown voucher → ErrVoucherNotFound; 'void' →
// ErrVoucherNotActive; single-purpose → ErrVoucherNotMultiPurpose (its VAT
// was declared at issue — a value change would need a tax event, which a
// correction never is); balance != expected → ErrVoucherBalanceChanged;
// new == current → ErrVoucherAdjustmentNoChange.
//
// The row's amount is signed (new − old). Status follows the balance: 0 →
// 'redeemed' (Used up), > 0 → 'active' (re-opening a used-up voucher).
// original_amount never moves — it is what was sold.
func (r *POSRepo) AdjustVoucherBalance(ctx context.Context, tx *sql.Tx, in VoucherAdjustment) (before, after Voucher, err error) {
	in.ID = strings.TrimSpace(in.ID)
	in.VoucherID = strings.TrimSpace(in.VoucherID)
	in.Reason = strings.TrimSpace(in.Reason)
	if in.ID == "" || in.VoucherID == "" {
		return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher: adjustment id and voucher id are required: %w", ErrVoucherAdjustmentInvalid)
	}
	if in.NewBalanceMinor < 0 || in.NewBalanceMinor > maxItemPriceMinor {
		return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher %q: new balance %d out of range: %w", in.VoucherID, in.NewBalanceMinor, ErrVoucherAdjustmentInvalid)
	}
	if n := len([]rune(in.Reason)); n == 0 || n > maxVoucherAdjustmentReasonRunes {
		return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher %q: reason of %d characters: %w", in.VoucherID, n, ErrVoucherAdjustmentReason)
	}
	own := tx == nil
	if own {
		tx, err = r.db.BeginTx(ctx, nil)
		if err != nil {
			return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher: begin: %w", err)
		}
		defer func() {
			if err != nil {
				_ = tx.Rollback()
			}
		}()
	}

	// ut-docs#5831 (review B1): stamp AFTER the write lock is held (BeginTx),
	// so a row that waited behind a Z is never stamped before the Z's bound.
	if in.Now == "" {
		in.Now = time.Now().UTC().Format(time.RFC3339)
	}
	before, after, err = r.adjustVoucherBalanceTx(ctx, tx, in)
	if err != nil {
		return Voucher{}, Voucher{}, err
	}
	if own {
		if err = tx.Commit(); err != nil {
			return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher: commit: %w", err)
		}
	}
	return before, after, nil
}

func (r *POSRepo) adjustVoucherBalanceTx(ctx context.Context, tx *sql.Tx, in VoucherAdjustment) (before, after Voucher, err error) {
	// Idempotency: a row with this id already exists. A replay must be the
	// SAME request — same voucher, same delta (new − expected), same
	// trimmed reason — or it is refused: answering success for a different
	// correction would tell the manager something was applied that never
	// was (review MAJOR-1, ut-docs#4253).
	var gotVoucher, gotType, gotReason string
	var gotAmount int64
	err = tx.QueryRowContext(ctx, `SELECT voucher_id, type, amount, COALESCE(reason, '') FROM voucher_transactions WHERE id = ?`, in.ID).Scan(&gotVoucher, &gotType, &gotAmount, &gotReason)
	switch {
	case err == nil:
		if gotVoucher != in.VoucherID || gotType != "adjustment" {
			return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher %q: id %q already used: %w", in.VoucherID, in.ID, ErrVoucherAdjustmentInvalid)
		}
		if gotAmount != in.NewBalanceMinor-in.ExpectedBalanceMinor || gotReason != in.Reason {
			return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher %q: id %q already used for a different correction: %w", in.VoucherID, in.ID, ErrVoucherAdjustmentInvalid)
		}
		current, err := r.GetVoucherBalance(ctx, tx, in.VoucherID)
		if err != nil {
			return Voucher{}, Voucher{}, err
		}
		// Answer the adjustment's OWN result, not the live balance: a
		// redemption since then must not make the retry look like a
		// different correction (the replica mirrors this "after").
		before, after = current, current
		before.BalanceMinor = in.ExpectedBalanceMinor
		after.BalanceMinor = in.NewBalanceMinor
		before.Status, after.Status = voucherStatusForBalance(in.ExpectedBalanceMinor), voucherStatusForBalance(in.NewBalanceMinor)
		return before, after, nil
	case err != sql.ErrNoRows:
		return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher %q: idempotency check: %w", in.VoucherID, err)
	}

	before, err = r.GetVoucherBalance(ctx, tx, in.VoucherID)
	if err != nil {
		return Voucher{}, Voucher{}, err
	}
	if before.Status == "void" {
		return Voucher{}, Voucher{}, fmt.Errorf("voucher %q (status void): %w", in.VoucherID, ErrVoucherNotActive)
	}
	if before.Purpose != VoucherPurposeMulti {
		return Voucher{}, Voucher{}, fmt.Errorf("voucher %q (purpose %s): %w", in.VoucherID, before.Purpose, ErrVoucherNotMultiPurpose)
	}
	if before.BalanceMinor != in.ExpectedBalanceMinor {
		return Voucher{}, Voucher{}, fmt.Errorf("voucher %q (balance %d, expected %d): %w", in.VoucherID, before.BalanceMinor, in.ExpectedBalanceMinor, ErrVoucherBalanceChanged)
	}
	delta := in.NewBalanceMinor - before.BalanceMinor
	if delta == 0 {
		return Voucher{}, Voucher{}, fmt.Errorf("voucher %q: %w", in.VoucherID, ErrVoucherAdjustmentNoChange)
	}

	// The guards are repeated in the UPDATE (the predicates-in-the-WHERE
	// pattern DebitVoucherForRedemption uses): a write between the read
	// above and this one loses cleanly instead of being overwritten.
	res, err := tx.ExecContext(ctx, `
UPDATE vouchers
SET balance = ?,
    status = CASE WHEN ? = 0 THEN 'redeemed' ELSE 'active' END
WHERE id = ? AND balance = ? AND status IN ('active', 'redeemed') AND purpose = 'multi_purpose'`,
		in.NewBalanceMinor, in.NewBalanceMinor, in.VoucherID, before.BalanceMinor)
	if err != nil {
		return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher %q: %w", in.VoucherID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher %q: rows affected: %w", in.VoucherID, err)
	}
	if n != 1 {
		return Voucher{}, Voucher{}, fmt.Errorf("voucher %q: %w", in.VoucherID, ErrVoucherBalanceChanged)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO voucher_transactions (id, voucher_id, sale_id, type, amount, created_at, actor_user_id, reason)
VALUES (?, ?, NULL, 'adjustment', ?, ?, ?, ?)`,
		in.ID, in.VoucherID, delta, in.Now, nullIfEmpty(in.ActorUserID), in.Reason); err != nil {
		return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher %q: record: %w", in.VoucherID, err)
	}

	// audit_log.actor_id references users(id). On the main till a
	// correction forwarded by an additional till can name a user this till
	// has no row for; the id still lands in the payload, the column stays
	// NULL rather than failing the FK and losing the correction.
	auditActor := ""
	if in.ActorUserID != "" {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM users WHERE id = ?`, in.ActorUserID).Scan(&one)
		switch {
		case err == nil:
			auditActor = in.ActorUserID
		case err != sql.ErrNoRows:
			return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher %q: actor lookup: %w", in.VoucherID, err)
		}
	}
	if err := r.InsertAudit(ctx, tx, auditActor, "voucher", in.VoucherID, "adjust", map[string]any{
		"adjustment_id": in.ID,
		"old":           before.BalanceMinor,
		"new":           in.NewBalanceMinor,
		"delta":         delta,
		"reason":        in.Reason,
		"actor":         in.ActorUserID,
	}, in.Now, ""); err != nil {
		return Voucher{}, Voucher{}, fmt.Errorf("adjust voucher %q: %w", in.VoucherID, err)
	}

	after, err = r.GetVoucherBalance(ctx, tx, in.VoucherID)
	if err != nil {
		return Voucher{}, Voucher{}, err
	}
	return before, after, nil
}

// voucherStatusForBalance is the status a correction leaves a voucher in:
// 0 → 'redeemed' (Used up), anything else → 'active'.
func voucherStatusForBalance(balance int64) string {
	if balance == 0 {
		return "redeemed"
	}
	return "active"
}

// MirrorVoucherAdjustment brings an additional till's local row to the
// balance the MAIN till's correction produced (ut-docs#4253), inside the
// caller's transaction. It is deliberately not AdjustVoucherBalance: the
// main till already validated the correction on its ledger, so no range,
// purpose, status or expected-balance check runs here — a stale local void
// or single-purpose row, or a local lag, must not make the mirror fail
// silently (review MINOR-1). It sets balance and status to the main till's
// result and records an 'adjustment' row under the SAME id whose amount is
// the delta against THIS till's prior local balance (so local history adds
// up to the local balance); no row when nothing moves. Idempotent on the
// id: an existing row with it means the mirror already ran → no-op.
// ErrVoucherNotFound when the voucher has no local row (seed it first).
func (r *POSRepo) MirrorVoucherAdjustment(ctx context.Context, tx *sql.Tx, voucherID, adjustmentID string, newBalanceMinor int64, reason, actorUserID, now string) error {
	if tx == nil {
		return fmt.Errorf("mirror voucher adjustment: a transaction is required")
	}
	voucherID = strings.TrimSpace(voucherID)
	adjustmentID = strings.TrimSpace(adjustmentID)
	if voucherID == "" || adjustmentID == "" {
		return fmt.Errorf("mirror voucher adjustment: adjustment id and voucher id are required: %w", ErrVoucherAdjustmentInvalid)
	}
	if now == "" {
		now = time.Now().UTC().Format(time.RFC3339)
	}
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM voucher_transactions WHERE id = ?`, adjustmentID).Scan(&one)
	switch {
	case err == nil:
		return nil
	case err != sql.ErrNoRows:
		return fmt.Errorf("mirror voucher adjustment %q: idempotency check: %w", voucherID, err)
	}
	var old int64
	err = tx.QueryRowContext(ctx, `SELECT balance FROM vouchers WHERE id = ?`, voucherID).Scan(&old)
	if err == sql.ErrNoRows {
		return fmt.Errorf("voucher %q: %w", voucherID, ErrVoucherNotFound)
	}
	if err != nil {
		return fmt.Errorf("mirror voucher adjustment %q: %w", voucherID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE vouchers SET balance = ?, status = ? WHERE id = ?`,
		newBalanceMinor, voucherStatusForBalance(newBalanceMinor), voucherID); err != nil {
		return fmt.Errorf("mirror voucher adjustment %q: %w", voucherID, err)
	}
	delta := newBalanceMinor - old
	if delta == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO voucher_transactions (id, voucher_id, sale_id, type, amount, created_at, actor_user_id, reason)
VALUES (?, ?, NULL, 'adjustment', ?, ?, ?, ?)`,
		adjustmentID, voucherID, delta, now, nullIfEmpty(strings.TrimSpace(actorUserID)), strings.TrimSpace(reason)); err != nil {
		return fmt.Errorf("mirror voucher adjustment %q: record: %w", voucherID, err)
	}
	return nil
}

// Top-up as a sale (ut-docs#4252). A customer adds value to an existing
// multi-purpose voucher by buying it at the till: the sale's own transaction
// credits the voucher (TopUpVoucher, from pos.CompleteSale) and records one
// 'top_up' ledger row (migration 080) with the sale id. Voiding the sale
// takes the credit back (reverseTopUpsInSale). The day-close counts it as
// Issued.

// ErrVoucherTopUpInvalid is a top-up the till refuses outright: no voucher
// or sale id, or an amount that is not above zero.
var ErrVoucherTopUpInvalid = errors.New("voucher top-up is invalid")

// ErrVoucherTopUpRefused wraps every refusal TopUpVoucher returns for a
// voucher that can't take the top-up (unknown, void, single-purpose, over
// the ceiling), alongside the specific sentinel, so the tender handler can
// tell a failed top-up line from a failed voucher redemption (review m1).
var ErrVoucherTopUpRefused = errors.New("voucher top-up refused")

// ErrVoucherTopUpOverCeiling is a top-up that would take the voucher's
// balance above the till's per-voucher ceiling (pos.MaxVoucherIssueAmount,
// the same bound a voucher's face value meets at issue).
var ErrVoucherTopUpOverCeiling = errors.New("voucher top-up would exceed the maximum voucher balance")

// TopUpVoucher credits voucherID by amountMinor as part of sale saleID and
// returns the voucher after the credit. tx is required: the credit must land
// atomically with the sale that was paid for it.
//
// Fail-closed, in order: empty ids or amount <= 0 → ErrVoucherTopUpInvalid;
// unknown voucher → ErrVoucherNotFound; 'void' → ErrVoucherNotActive;
// single-purpose → ErrVoucherNotMultiPurpose (its VAT was fixed at issue —
// added value would be a new taxable supply of a different kind); balance +
// amount > maxBalanceMinor → ErrVoucherTopUpOverCeiling. The guards are
// repeated in the UPDATE (the predicates-in-the-WHERE pattern
// DebitVoucherForRedemption uses), so a void or a concurrent change between
// the read and the write loses cleanly. A 'redeemed' (Used up) voucher
// becomes 'active' again; original_amount never moves — it is what was
// first sold.
//
// force (ut-docs#4416) is the journal-replay and additional-till path: the
// top-up was already paid for at the till that rang it, so the credit must
// land whatever the voucher's state is by now — the void check and the
// ceiling check are skipped, in the reads and in the UPDATE. A void voucher
// is credited but STAYS 'void' (a replay never reactivates it; the caller
// surfaces it for a manager to refund or reissue). An unknown voucher and a
// single-purpose one still refuse, force or not. 'redeemed' → 'active' as
// without force.
func (r *POSRepo) TopUpVoucher(ctx context.Context, tx *sql.Tx, voucherID, saleID string, amountMinor, maxBalanceMinor int64, force bool, now string) (Voucher, error) {
	if tx == nil {
		return Voucher{}, fmt.Errorf("top up voucher: a transaction is required")
	}
	voucherID = strings.TrimSpace(voucherID)
	if voucherID == "" || strings.TrimSpace(saleID) == "" || amountMinor <= 0 {
		return Voucher{}, fmt.Errorf("top up voucher %q: %w", voucherID, ErrVoucherTopUpInvalid)
	}
	if now == "" {
		now = time.Now().UTC().Format(time.RFC3339)
	}
	before, err := r.GetVoucherBalance(ctx, tx, voucherID)
	if errors.Is(err, ErrVoucherNotFound) {
		return Voucher{}, fmt.Errorf("voucher %q: %w: %w", voucherID, ErrVoucherTopUpRefused, err)
	}
	if err != nil {
		return Voucher{}, err
	}
	if before.Status == "void" && !force {
		return Voucher{}, fmt.Errorf("voucher %q (status void): %w: %w", voucherID, ErrVoucherTopUpRefused, ErrVoucherNotActive)
	}
	if before.Purpose != VoucherPurposeMulti {
		return Voucher{}, fmt.Errorf("voucher %q (purpose %s): %w: %w", voucherID, before.Purpose, ErrVoucherTopUpRefused, ErrVoucherNotMultiPurpose)
	}
	// Written as a subtraction so a huge amount can't overflow the sum.
	if !force && before.BalanceMinor > maxBalanceMinor-amountMinor {
		return Voucher{}, fmt.Errorf("voucher %q (balance %d + %d > %d): %w: %w", voucherID, before.BalanceMinor, amountMinor, maxBalanceMinor, ErrVoucherTopUpRefused, ErrVoucherTopUpOverCeiling)
	}
	query := `
UPDATE vouchers
SET balance = balance + ?,
    status = 'active'
WHERE id = ? AND status IN ('active', 'redeemed') AND purpose = 'multi_purpose' AND balance <= ?`
	args := []any{amountMinor, voucherID, maxBalanceMinor - amountMinor}
	if force {
		// No void or ceiling predicate; a void row keeps its status.
		query = `
UPDATE vouchers
SET balance = balance + ?,
    status = CASE WHEN status = 'void' THEN 'void' ELSE 'active' END
WHERE id = ? AND purpose = 'multi_purpose'`
		args = args[:2]
	}
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return Voucher{}, fmt.Errorf("top up voucher %q: %w", voucherID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Voucher{}, fmt.Errorf("top up voucher %q: rows affected: %w", voucherID, err)
	}
	if n != 1 {
		return Voucher{}, fmt.Errorf("voucher %q: %w: %w", voucherID, ErrVoucherTopUpRefused, ErrVoucherNotActive)
	}
	if err := r.RecordVoucherTransaction(ctx, tx, VoucherTransaction{
		ID:          uuid.NewString(),
		VoucherID:   voucherID,
		SaleID:      saleID,
		Type:        "top_up",
		AmountMinor: amountMinor,
		CreatedAt:   now,
	}); err != nil {
		return Voucher{}, err
	}
	return r.GetVoucherBalance(ctx, tx, voucherID)
}

// VoucherTopUp is one top-up a sale made, as its receipt shows it.
type VoucherTopUp struct {
	VoucherID   string `json:"voucher_id"`
	HolderLabel string `json:"holder_label"`
	// AmountMinor is the value added.
	AmountMinor int64 `json:"amount"`
	// BalanceAfterMinor is the voucher's balance right after this top-up —
	// the ledger summed up to and including the top_up row — so a reprint
	// shows what the first print showed, whatever happened to the voucher
	// since.
	BalanceAfterMinor int64 `json:"balance_after"`
	// Reversed: the sale was voided and the credit taken back.
	Reversed bool `json:"reversed"`
	// VoucherVoid: the voucher's status is 'void' NOW (read time), whatever
	// happened to this top-up — a forced credit on a void voucher, a replica
	// mirror (ut-docs#5793). Distinct from Reversed (this top-up taken back).
	VoucherVoid bool `json:"voucher_void"`
	// CreatedAt is the top_up row's created_at (RFC3339 UTC, or legacy
	// datetime('now')); the slip's "Topped up <date>" (ut-docs#6179).
	CreatedAt string `json:"created_at"`
}

// VoucherTopUpsInSale returns every top-up saleID made, in the order the
// sale wrote them — the on-screen and printed receipt (first print and
// reprint) and the journal read it.
//
// The balance after each top-up is the signed sum of the voucher's ledger up
// to and including that row (issue/top_up add, redemption subtracts,
// adjustment is already signed). Every writer of a vouchers balance writes
// the matching ledger row in the same transaction (CreateVoucher+issue,
// DebitVoucherForRedemption+redemption, AdjustVoucherBalance, TopUpVoucher,
// ReleaseVoucherRedemption deleting the row it undoes), so on a till whose
// voucher row was created by its own ledger the sum is the balance. An
// additional till's mirror of a voucher issued elsewhere (EnsureVoucherLocalRow,
// ut-docs#4416) has no 'issue' row and starts from the main till's balance with
// no history, so there the balance after is read backwards instead: the
// voucher's current balance minus the signed effect of every later row. A void
// of the voucher itself sets balance 0 with no row, which is why the ledger
// sum stays the rule wherever the issue row is present.
func (r *POSRepo) VoucherTopUpsInSale(ctx context.Context, saleID string) ([]VoucherTopUp, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT t.voucher_id, COALESCE(v.holder_label, ''), t.amount,
       CASE WHEN EXISTS (SELECT 1 FROM voucher_transactions i WHERE i.voucher_id = t.voucher_id AND i.type = 'issue')
            THEN (SELECT COALESCE(SUM(CASE WHEN l.type = 'redemption' THEN -l.amount ELSE l.amount END), 0)
                    FROM voucher_transactions l
                   WHERE l.voucher_id = t.voucher_id AND l.rowid <= t.rowid)
            ELSE v.balance - (SELECT COALESCE(SUM(CASE WHEN l.type = 'redemption' THEN -l.amount ELSE l.amount END), 0)
                                FROM voucher_transactions l
                               WHERE l.voucher_id = t.voucher_id AND l.rowid > t.rowid)
       END,
       EXISTS (SELECT 1 FROM voucher_transactions x WHERE x.id = ? || t.id),
       v.status = 'void', t.created_at
FROM voucher_transactions t
JOIN vouchers v ON v.id = t.voucher_id
WHERE t.sale_id = ? AND t.type = 'top_up'
ORDER BY t.rowid`, topUpReversalIDPrefix, saleID)
	if err != nil {
		return nil, fmt.Errorf("voucher top-ups in sale: %w", err)
	}
	defer rows.Close()
	var out []VoucherTopUp
	for rows.Next() {
		var t VoucherTopUp
		if err := rows.Scan(&t.VoucherID, &t.HolderLabel, &t.AmountMinor, &t.BalanceAfterMinor, &t.Reversed, &t.VoucherVoid, &t.CreatedAt); err != nil {
			return nil, fmt.Errorf("voucher top-ups in sale: scan: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("voucher top-ups in sale: %w", err)
	}
	return out, nil
}

// voucherIDScanned is a test seam: called for every number VoucherIDsIn reads.
var voucherIDScanned = func() {}

// VoucherIDsIn returns the voucher numbers that occur in text, in any
// letter case. A bug report uses it to find the numbers its log lines must
// not carry (ut-docs#8773). On an error, such as the caller's time running
// out, it returns the numbers found so far with it.
//
// Compared here and not with SQL instr, which took a second for 20,000
// vouchers. The text is searched for a number only when it has every word of
// that number: searching it 20,000 times took 3 seconds with 50 panic stacks.
func (r *POSRepo) VoucherIDsIn(ctx context.Context, text string) ([]string, error) {
	text = strings.ToLower(text)
	notWord := func(c rune) bool { return !unicode.IsLetter(c) && !unicode.IsDigit(c) }
	words := map[string]struct{}{}
	for w := range strings.FieldsFuncSeq(text, notWord) {
		words[w] = struct{}{}
	}
	occurs := func(id string) bool {
		for w := range strings.FieldsFuncSeq(id, notWord) {
			if _, ok := words[w]; !ok {
				return false
			}
		}
		return strings.Contains(text, id)
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM vouchers WHERE id <> ''`)
	if err != nil {
		return nil, fmt.Errorf("voucher ids in text: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return out, fmt.Errorf("voucher ids in text: %w", err)
		}
		if occurs(strings.ToLower(id)) {
			out = append(out, id)
		}
		voucherIDScanned()
		if err := ctx.Err(); err != nil {
			return out, fmt.Errorf("voucher ids in text: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("voucher ids in text: %w", err)
	}
	return out, nil
}
