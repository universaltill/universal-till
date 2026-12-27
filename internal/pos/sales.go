package pos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/money"
)

// ServiceChargeKey is core's own key for the merchant-rate service-charge
// item (ADR-0062 Decision 3) — the one charge a till's Settings configure.
// A plugin's policy answer may not declare it (rejected at
// internal/pages/charge_hook.go's validateChargePolicy).
const ServiceChargeKey = "service_charge"

// ChargeBaseNetLines is the only charge base core implements (ADR-0062
// Decision 1): the rate applies to the sale's lines-only, post-discount net
// subtotal. "net_lines_plus_prior_charges" is a reserved value with no code
// path yet.
const ChargeBaseNetLines = "net_lines"

// ChargeInput is one ALREADY-COMPUTED additive charge on a sale (ADR-0062
// Decision 1) — see SaleInput.Charges.
type ChargeInput struct {
	// Key is a stable id, e.g. ServiceChargeKey or "municipality_tax".
	Key string
	// Label is the receipt/journal display text; "" on core's own
	// ServiceChargeKey item means core's default service-charge copy.
	Label string
	// Amount is persisted verbatim and never recomputed on replay.
	Amount money.Money
	// TaxBasisBP: 0 = apportion at the sale's own per-line rates
	// (ADR-0061 Decision 2); > 0 = one flat rate on this charge alone.
	TaxBasisBP int
	// Base is ChargeBaseNetLines (the only implemented value).
	Base string
}

// ChargesTotal is the sum of every charge's Amount — what
// sales.service_charge_amount persists and what display/reconciliation
// callers (the flat fiscal service_charge field, receipts) show. Never
// derive tax from this sum: tax is per charge (ApportionChargesTax).
func (in *SaleInput) ChargesTotal() money.Money {
	return SumCharges(in.Charges)
}

// derivedChargeTaxBasisBP is sales.service_charge_tax_basis_bp (ADR-0062
// Decision 2): the charge's own TaxBasisBP when the sale has exactly one
// charge — so every one-charge sale persists byte-identically to
// pre-ADR-0062 — else 0. One deliberate difference: a zero-amount charge is
// dropped by BuildCharges, so a sale whose charge computed to 0 now stores
// basis 0 where it used to store the policy's basis (no reader uses a basis
// with a zero amount). Retained for schema compatibility only; with 2+
// charges no single basis is meaningful, and no reader may derive tax from
// the sum + this basis (read sale_charges instead).
func derivedChargeTaxBasisBP(charges []ChargeInput) int {
	if len(charges) == 1 {
		return charges[0].TaxBasisBP
	}
	return 0
}

// saleChargeRows converts the charge list to its persisted rows — money to
// minor units only here, at the DB boundary.
func saleChargeRows(charges []ChargeInput) []data.SaleCharge {
	if len(charges) == 0 {
		return nil
	}
	rows := make([]data.SaleCharge, 0, len(charges))
	for _, c := range charges {
		rows = append(rows, data.SaleCharge{
			Key:        c.Key,
			Label:      c.Label,
			Amount:     c.Amount.Minor(),
			TaxBasisBP: c.TaxBasisBP,
			Base:       c.Base,
		})
	}
	return rows
}

// SumCharges is the sum of a charge list's amounts (see ChargesTotal).
func SumCharges(charges []ChargeInput) money.Money {
	var sum money.Money
	for _, c := range charges {
		sum = sum.Add(c.Amount)
	}
	return sum
}

// SaleInput captures the data needed to persist a sale (or return).
type SaleInput struct {
	SaleType     string // sale|return
	SaleID       string
	RegisterID   string
	CashierID    string
	CustomerID   string
	Currency     string
	TaxInclusive bool
	SaleDiscount money.Money // fixed discount (minor units) applied to whole sale
	// Charges (ADR-0062 Decision 1, ut-docs#985) is the sale's ordered list
	// of ALREADY-COMPUTED additive charges — the till-set service charge
	// (Key ServiceChargeKey) and any plugin-declared statutory levy — each
	// added to the total. Deliberately fixed amounts, same shape as
	// SaleDiscount, NOT rates: the live checkout builds them with
	// BuildCharges from the currently configured rate/policy, and a
	// synced/replayed or refunded sale passes the ORIGINAL amounts straight
	// through — a rate stored here instead would silently recompute against
	// whatever happens to be configured at replay time, which is wrong for
	// history (ADR-0061 Decision 4). Unlike PaymentInput.TipAmount
	// (metadata, excluded from the sale total), a charge is revenue the
	// customer owes and DOES participate in netPayments' payment-sufficiency
	// check. Each item is taxed independently (ApportionChargesTax): at its
	// own TaxBasisBP when > 0, else apportioned across the sale's per-line
	// rates (the fail-closed default). CompleteSale persists every item as a
	// sale_charges row and derives sales.service_charge_amount (the sum) /
	// service_charge_tax_basis_bp (the one item's basis, 0 unless exactly
	// one charge) from this same list, so the two can never drift.
	Charges []ChargeInput
	// OrderType is the sale's SUMMARY order type (ADR-0073 Decision 1):
	// "" (all dine-in), pos.OrderTypeTakeaway (all takeaway) or
	// pos.OrderTypeMixed. CompleteSale DERIVES it from the lines'
	// own SaleLineInput.OrderType and ignores a caller-supplied value,
	// with one legacy exception: a "takeaway" header whose lines all carry
	// no order type (a pre-ADR-0073 peer's journal, or an old held sale)
	// means every line was takeaway, so those lines are filled in first.
	OrderType string
	// TableID (ut-docs#820, ADR-0054) is the dining table this sale was
	// served at, or "" when none was assigned -- whatever the checkout's
	// basket already carries (Service.TableID), persisted so a completed
	// sale's receipt/journal/kitchen ticket can show it after the fact,
	// same convention as OrderType above.
	TableID        string
	Lines          []SaleLineInput
	Payments       []PaymentInput
	OriginalSaleID string // for returns; creates sale_links entry when set
	// RefundAttemptID (ut-docs#7846): for a return, the refund form's attempt
	// id; recorded in this sale's tx so a resubmit is refused. "" = none.
	RefundAttemptID string
	Note            string
	ReceiptNo       string
	// DisplayNo (ut-docs#1817) is the short, customer-facing order number --
	// an ADDITIONAL identity, never a substitute for ReceiptNo above. Same
	// pre-allocated-vs-empty convention as ReceiptNo: "" (the live checkout
	// path) means CompleteSale allocates one via displayNoAllocator; a
	// non-empty value (a synced/replayed journal, sync_sales.go) is used
	// AS GIVEN so a replica reproduces the exact number the original
	// customer/kitchen ticket already showed, rather than independently
	// re-deriving a possibly-different one.
	DisplayNo string
	// TillID and CreatedAt (ut-docs#5074 S0b) are a journaled sale's
	// provenance: the enrolled till it was rung on and its own creation
	// time. The journal replay (sync_sales.go's applyJournal) sets both so
	// they are written by the sale's own INSERT, in the sale's transaction,
	// and no reader ever sees the sale as this till's own at the replay
	// time. "" (every live checkout path) means this till's own sale, now.
	// completed_at stays the time this till recorded the sale.
	TillID    string
	CreatedAt string
	ActorID   string
	// AllowNegativeInventory, when false, makes CompleteSale reject any sale
	// line that would take THIS till's local stock copy negative. It is a
	// PRIMARY-only policy (ADR-0036, amending ADR-0011 §3 — ut-docs#404):
	// stock has exactly one owner, the primary/back-office till, so the
	// shop's pos.allow_negative_inventory setting governs only the primary's
	// own direct sales. A replica's direct-sale paths ALWAYS pass true (its
	// local figure is a cache the 30s sync tick cannot keep current, so the
	// gate would pass/fail against legitimately stale data), and journal
	// replay on the primary ALWAYS passes true (the remote sale already
	// happened) — the till that owns stock then surfaces any resulting
	// negative level as a back-office Problem instead of blocking a sale.
	//
	// ADR-0036's own consequences note says the replica-side gate "should
	// be removed [on that path], not just skipped" so a future change
	// can't accidentally restore a stale-data gate. This field stays and
	// is force-true instead, deliberately: it is ALSO the primary's own
	// policy switch (pos.allow_negative_inventory), so splitting "gate
	// disabled by shop policy" from "gate bypassed because this till
	// doesn't own the number" into two fields is a real field/callers
	// refactor across every CompleteSale caller, not a one-line change —
	// out of proportion to this fix. The callers that force it true
	// (internal/pages/pos_api.go, self_order_shop.go on a replica;
	// sync_sales.go's applyJournal always) each carry an explicit ADR-0036
	// comment of their own, so the "why" is visible at every call site
	// even though the field itself wasn't split.
	AllowNegativeInventory bool
	// AllowVoucherOverdraft (ut-docs#1053), when true, lets a tracked
	// voucher redemption debit past the voucher's balance (the balance goes
	// negative) instead of failing ErrVoucherInsufficientBalance. It is set
	// true ONLY by the LAN-sync journal replay path
	// (internal/pages/sync_sales.go's applyJournal) — the exact
	// AllowNegativeInventory precedent above: on a genuine offline
	// double-spend of the same multi-purpose voucher across two tills, the
	// money already moved at the remote till, so the replay must record the
	// sale and surface the overdraft as a back-office Problem rather than
	// poison that replica's journal forever. A voided/nonexistent voucher
	// still hard-rejects even with this set (see
	// data.DebitVoucherForRedemption). Every direct-sale path leaves it
	// false — the live balance gate is unchanged.
	AllowVoucherOverdraft bool
	// ForceVoucherTopUps (ut-docs#4416), when true, books every top-up line
	// (VoucherIssueInput.TopUp) even if the voucher has been voided or the
	// credit takes it above MaxVoucherIssueAmount since the top-up was
	// rung: the money already moved at the till that took it, so the sale
	// must be recorded and the credit applied rather than refused (a void
	// voucher is credited but stays void; applyJournal then surfaces it as
	// a back-office Problem). An unknown voucher and a single-purpose one
	// still refuse (data.TopUpVoucher). Set true ONLY by the LAN-sync
	// journal replay (internal/pages/sync_sales.go's applyJournal) and by
	// an additional till's own tender (internal/pages/pos_api.go
	// completeTender) — the AllowVoucherOverdraft precedent above; the
	// main till's own sale leaves it false and keeps the live checks.
	ForceVoucherTopUps bool
	// LegacyTipCoverage (ut-docs#2975), when true, counts a payment's tip
	// toward covering the total (coverage = Amount - ChangeGiven) instead of
	// the strict Amount - ChangeGiven - TipAmount every live tender path
	// uses. Set true ONLY by the LAN-sync journal replay path
	// (internal/pages/sync_sales.go's applyJournal), same precedent as
	// AllowNegativeInventory/AllowVoucherOverdraft above: the remote sale
	// already happened, and a replica older than ut-docs#2571 stored a
	// reader-reported tip OUTSIDE Amount, so the strict rule would refuse
	// that replay and stall the replica's journal cursor on a poison entry.
	LegacyTipCoverage bool
	Offline           bool
	// HeldOriginID (ADR-0138 D2, ut-docs#3310) is the id of the held order
	// this sale's basket was resumed from (Service.HeldOrigin().ID of the
	// engine actually being tendered — a held/table order's held sale id, or
	// a pay-at-counter order's id, which is also its held sale id); "" for a
	// walk-up sale, a refund/return, or a replayed journal. In-memory only:
	// CompleteSale never persists it. internal/pages reads it to correlate
	// the tender's fiscal.sign.start/fiscal.sign.ask dispatches with the
	// order's earlier fiscal.order.start capture (order_id).
	HeldOriginID string
	// VoucherIssues (ut-docs#1008) are multi-purpose vouchers sold in this
	// sale. A voucher is NOT an article: it never becomes a sale_lines row
	// (the CHECK constraint there requires a catalog identity, and a fake
	// catalog item would count the issue as article revenue — the exact bug
	// this field exists to avoid). Each issue is a 0% VAT liability: its
	// amount is EXCLUDED from subtotal/tax_total (and therefore from every
	// sale_lines-derived figure — departments, per-rate VAT bands) but
	// INCLUDED in total, since the customer pays for it. Persisted as one
	// vouchers row + one voucher_transactions 'issue' row in the same
	// transaction as the sale, same precedent as sale_charges (ADR-0062).
	// The LAN-sync journal carries these since contract 1.3.0
	// (ut-docs#1053): data.SaleDetail.VoucherIssues rides the wire and
	// applyJournal reconstructs this field on replay. An entry with TopUp
	// (ut-docs#4252) credits an existing voucher instead of issuing one —
	// same 0% liability, a 'top_up' ledger row, no vouchers row.
	VoucherIssues []VoucherIssueInput
	// AgeVerifications (ut-docs#3340) are the ID-check outcomes the cashier
	// recorded during this sale (Service.AgeChecks) — one
	// age_verifications row each, written in the SAME transaction as the
	// sale row and keyed by its real id, so a verification is never
	// recorded for a sale that never happened. An empty CashierID falls back
	// to the sale's own CashierID. Every outcome is validated
	// (ValidAgeVerificationOutcome) before the transaction starts. Only the
	// live cashier tender path sets this; the kiosk, refunds and LAN-sync
	// journal replay leave it empty (the log is this till's own record —
	// it is not carried on the sync journal in this slice).
	AgeVerifications []AgeCheck
	// LegRequestIDs (ut-docs#6653, ADR-0136 Decision 8) are the authorize
	// request ids of this sale's electronic payment legs. CompleteSale marks
	// each leg settled in the payment-leg journal inside the sale's own
	// transaction, so a sale exists if and only if its legs are settled. An
	// id with no journal row is skipped; a failed write rolls the sale back.
	LegRequestIDs []string
	// LegReason is written on those settled rows; "" but for a refund a manager
	// confirmed (data.LegReasonManagerRefunded).
	LegReason string
	// ReturnAudit is an audit row that must exist if and only if this sale or
	// return does (ut-docs#8978: who confirmed a refund made by hand; #8985: a
	// card payment entered by hand). nil for none.
	ReturnAudit *ReturnAudit
}

// ReturnAudit is one audit_log row of a return, written in its transaction under
// the return's receipt number.
type ReturnAudit struct {
	Action, ActorID, BlockedActorID string
	Payload                         map[string]any
}

// VoucherIssueInput is one voucher sold in a sale (ut-docs#1008).
type VoucherIssueInput struct {
	// VoucherID is the stable voucher identifier/code. Empty means
	// CompleteSale generates one (a uuid); a caller may supply its own
	// (e.g. a preprinted card's code), which must be unique.
	VoucherID string
	// HolderLabel optionally names who the voucher is for (free text).
	HolderLabel string
	// Amount is the voucher's face value (minor units), > 0. It becomes
	// both original_amount and the opening balance (the liability).
	Amount money.Money
	// Purpose (ut-docs#1037) is data.VoucherPurposeMulti (the default —
	// "" is treated identically, so every pre-#1037 caller is unchanged)
	// or data.VoucherPurposeSingle. A single-purpose voucher is a taxable
	// supply AT ISSUE (§3 Abs. 13-15 UStG): computeSaleTotals taxes Amount
	// at VATRateBasisPoints like a line of the sale (into subtotal/
	// taxTotal/total and the sale's per-rate VAT bands), NOT into the 0%
	// multi-purpose liability (voucherIssueTotal). Amount is in the sale's
	// own pricing mode, same as SaleLineInput.UnitPrice: gross under
	// inclusive pricing, net (tax added on top) under exclusive.
	Purpose string
	// VATRateBasisPoints is the rate a single-purpose voucher is taxed at
	// (1900 = 19%; 0 is a legitimate zero-rated good, not "unset"), 0..10000.
	// Must be 0 for a multi-purpose voucher — a rate there is a caller bug
	// and is rejected rather than silently dropped.
	VATRateBasisPoints int
	// TopUp (ut-docs#4252): Amount is ADDED to the existing voucher
	// VoucherID (which must exist, be multi-purpose and not void) instead
	// of issuing a new one — data.TopUpVoucher in the sale's transaction,
	// one 'top_up' ledger row, never CreateVoucher. Priced exactly like a
	// multi-purpose issue: a 0% liability in voucher_issue_total, never in
	// a VAT band. VoucherID may not be empty, Purpose must be multi ("" or
	// data.VoucherPurposeMulti) and VATRateBasisPoints 0.
	TopUp bool
}

type SaleLineInput struct {
	ItemID             string
	VariantID          string
	SKU                string
	Barcode            string
	Name               string
	Qty                float64     // REAL; supports weighed items
	UnitPrice          money.Money // minor units, before discount; already includes any modifier price deltas (ADR-0020)
	TaxRateBasisPoints int
	LineDiscount       money.Money // fixed minor units
	LocationID         string      // stock movement location
	Modifiers          []data.SelectedModifier
	// OrderType (ut-docs#1181, ADR-0073): this line's own consumption
	// mode, "" (dine-in) or OrderTypeTakeaway. Anything else (including
	// OrderTypeMixed) is clamped to dine-in at the CompleteSale choke point.
	// TaxRateBasisPoints is still the money authority -- the tender path
	// resolved it through the tax plugin for THIS mode -- this field is the
	// provenance that travels with it (receipt, kitchen, journal, sync,
	// refund, sale.completed).
	OrderType string
	// RefundOfLineID (ut-docs#1560): for a RETURN line, the original
	// sale_lines.id (data.SaleDetailLine.ID) it was refunded against; ""
	// for a normal sale line. Lets the refund double-refund-discount guard
	// track cumulative discount per ORIGINAL line instead of per fungible
	// RefundLineKey pool, which is only exact when every line sharing a
	// key applies the same discount rate.
	RefundOfLineID string
	// PluginRef / PluginRefBy (ut-docs#7206): the opaque per-line ref a page
	// plugin attached from the sell-screen overlay and that plugin's id, "" for
	// an ordinary line. Stored on the sale line and echoed on sale.completed.
	PluginRef   string
	PluginRefBy string
	// StaffID / StaffName (ut-docs#7941): who did this line, id plus a name
	// snapshot. Stored on the sale line; a refund line copies them.
	StaffID   string
	StaffName string
}

// json tags (independent review, ut-docs#543): PaymentInput is never
// JSON-decoded (the tender handler decodes into its own local request
// struct and maps fields across), only ever encoded -- once, in the
// /api/pos/tender JSON response. It shipped with no tags at all, so it
// serialised as bare Go PascalCase, against universal-till/CLAUDE.md's
// "JSON snake_case" rule and out of step with the identical wire
// vocabulary data.SaleDetailPayment already uses correctly.
type PaymentInput struct {
	MethodID    string      `json:"method_id"`
	Amount      money.Money `json:"amount"`
	Currency    string      `json:"currency,omitempty"`
	Reference   string      `json:"reference,omitempty"`
	ChangeGiven money.Money `json:"change_given"`
	// TipAmount is gratuity captured alongside a card-terminal payment
	// (docs/germany-pos-parity-backlog.md, "Tips: card reader -> till
	// auto-sync"). Core's one convention (ut-docs#2571): Amount INCLUDES
	// the tip and TipAmount is its breakdown, whether the tender request
	// carried the tip or a payment plugin reported it on authorize
	// (pages.applyPluginReportedTip). netPayments counts Amount - ChangeGiven
	// - TipAmount toward the total, so a tip never covers sale money
	// (ut-docs#2975). Zero for tenders with no tip (e.g. cash).
	TipAmount money.Money `json:"tip_amount"`
	// TipRecipient (ADR-0061 Decision 3) is whose money the tip is for tax
	// purposes: TipRecipientEmployee or TipRecipientBusiness. Persisted per
	// payment so a report built later (ut-docs#964) reads the recipient as
	// it actually was at capture time, never recomputed from a policy that
	// may have since changed. Empty defaults to employee at persistence —
	// the one default every researched market agrees on; the tender path
	// consults charge.policy.ask's tip_default_recipient before this ever
	// applies. Any other value is rejected (validate all external input).
	TipRecipient string `json:"tip_recipient,omitempty"`

	// Card-present reconciliation fields (ut-docs#543) -- optional,
	// provider-agnostic metadata a locally-attached card terminal (e.g. a
	// future ZVT integration, ut-docs#515) supplies. All empty for every
	// payment method today (cash, QR-pay, demo), except TraceID: a payment
	// plugin's authorize answer may carry `transaction_ref` (the provider's
	// payment or transaction id), which completeTender stores
	// here and returns on payment.<key>.refund as original_payments
	// (ut-docs#6438, ADR-0196). Never AuthCode: that is printed on receipts.
	//
	// MaskedPAN must NEVER be a full card number -- scheme + last 4
	// digits only (e.g. "VISA •••• 4242"). CompleteSale rejects anything
	// that looks like an unmasked PAN before it ever reaches persistence;
	// masking is the caller's responsibility before this field is set.
	MaskedPAN  string `json:"masked_pan,omitempty"`
	AuthCode   string `json:"auth_code,omitempty"` // terminal's auth/approval code
	TerminalID string `json:"terminal_id,omitempty"`
	TraceID    string `json:"trace_id,omitempty"` // terminal transaction/trace ID
	// ReceiptText is the payment plugin's plain-text slip from its approve
	// answer (sanitised, at most 4096 characters, never logged); printed under
	// the tender lines of the receipt. Empty = none.
	ReceiptText string `json:"receipt_text,omitempty"`

	// ReaderRowID is the card reader registry row (ut-docs#6566) the tender request
	// named for this leg; completeTender resolves it to ReaderRef/ReaderKind
	// before any authorize, and on approve writes ReaderRef to TerminalID.
	// Internal only: never decoded from or encoded to JSON.
	ReaderRowID string `json:"-"`
	ReaderRef   string `json:"-"`
	ReaderKind  string `json:"-"`

	// VoucherID (ut-docs#1008) marks this payment as a TRACKED voucher
	// redemption: it must ride MethodID "voucher" (the pre-existing default
	// payment method), and CompleteSale then validates the vouchers row's
	// balance covers Amount (overspend rejected — no partial split logic),
	// debits it, and records a voucher_transactions 'redemption' row
	// alongside the payments row. Empty keeps the generic, untracked
	// 'voucher' payment behavior exactly as it always was — redemption
	// tracking is recorded separately from that legacy payment type, and
	// historical voucher payments are deliberately not reinterpreted.
	// Redemption changes NOTHING about how the goods being paid for are
	// taxed — only the payment method differs.
	VoucherID string `json:"voucher_id,omitempty"`

	// VoucherPreauthorized (ut-docs#1668) marks a tracked voucher redemption
	// that has ALREADY been validated and debited on the shop's PRIMARY, via
	// the cross-till write-through (pages.voucherRedeemWriteThrough,
	// voucher_sync_proxy.go) — set by completeTender right before calling
	// CompleteSale, never by a client: deliberately no json tag, so a tender
	// request body can never set this itself. It forces THIS payment's local
	// debit past the balance/status check exactly like AllowVoucherOverdraft
	// does for journal replay (same "the money already moved elsewhere, so
	// rejecting here would be wrong" reasoning) — but scoped to this ONE
	// payment, not the whole sale: a sale can carry several tracked voucher
	// payments, and only the ones the primary actually pre-authorized may
	// skip the local check. A voucher payment whose primary call was
	// unreachable (offline, or this till IS primary) leaves this false and
	// goes through the normal, unforced local validation exactly as before.
	VoucherPreauthorized bool `json:"-"`
}

// maxMaskedPANDigits bounds how many ASCII digits a MaskedPAN value may
// contain. A properly masked display (scheme + last 4 digits, e.g.
// "VISA •••• 4242") never has more than 4 real digits -- everything else
// is mask characters or scheme text. A real, unmasked PAN (12-19 digits,
// however it's grouped -- "4242424242424242" or "4242 4242 4242 4242")
// always has more, so this catches it regardless of grouping.
const maxMaskedPANDigits = 4

// validateMaskedPAN rejects a PaymentInput.MaskedPAN value that looks like
// an unmasked PAN. This is the persistence boundary (ut-docs#543): masking
// must happen here, not just at render time, since GetSaleDetail and the
// receipt template both trust whatever was stored.
func validateMaskedPAN(s string) error {
	digits := 0
	// unicode.IsDigit, not a bare '0'-'9' range: this product ships fa/ar
	// locales, so a full PAN written in Arabic-Indic or fullwidth digits
	// is a real input shape, not a theoretical one -- an ASCII-only check
	// let it straight through (independent review, ut-docs#543).
	for _, r := range s {
		if unicode.IsDigit(r) {
			digits++
			if digits > maxMaskedPANDigits {
				return fmt.Errorf("masked_pan must show at most the last %d digits (got a value that looks like an unmasked PAN)", maxMaskedPANDigits)
			}
		}
	}
	return nil
}

// MaxVoucherIssueAmount is the sanity ceiling for a single voucher's face
// value (minor units): 1,000,000.00 — the same 1,000,000-major-units ceiling
// the catalog cost/price handlers apply to external money input
// (universaltill/ut-docs#276), far beyond any real gift voucher yet small
// enough that no realistic count of vouchers summed into a sale total can
// approach int64 overflow (ut-docs#1008 review, major F3: two unbounded
// amounts near 2^62 wrapped `total` negative, trivially passing the
// payment-coverage check). Enforced both at the API boundary
// (internal/pages/pos_api.go) and in computeSaleTotals itself — the API is
// not CompleteSale's only caller.
const MaxVoucherIssueAmount money.Money = 100_000_000

// MaxVoucherIssuesPerSale (ut-docs#1052, follow-up from the ut-docs#1008
// review) caps how many vouchers a single sale may issue. MaxVoucherIssueAmount
// alone bounds each voucher's face value but not how many get summed
// together in computeSaleTotals's accumulation loop -- money.Money.Add is
// plain unchecked int64 arithmetic. Wrapping int64 at the ceiling needs
// ~9.2×10¹⁰ vouchers in one request (a multi-terabyte JSON body that would
// exhaust memory in json.Decode long before the running total could wrap),
// so the count was never truly unbounded, only incidentally so (verified by
// direct probe in the 2026-08-25 review round). This cap -- and the explicit
// overflow check in the loop below -- makes the guarantee asserted rather
// than accidental, at a threshold no real till gets near.
const MaxVoucherIssuesPerSale = 50

// ErrVoucherOvertender rejects a tracked voucher redemption whose amount
// exceeds what the sale still needs (ut-docs#1008 review, major F4): a
// voucher payment can never give change or carry a tip (netPayments), so
// accepting an over-tender would silently confiscate the excess from the
// voucher's balance instead of refusing. Exported so the tender handler's
// classifyTenderError can map it to its own toast via errors.Is.
var ErrVoucherOvertender = errors.New("voucher redemption exceeds the amount the sale still needs")

// ErrNegativeSaleDiscount is returned by CheckPaymentCoverage for a negative
// sale discount (ut-docs#7594): it would raise the total above the basket.
var ErrNegativeSaleDiscount = errors.New("sale discount cannot be negative")

// ErrDuplicateVoucherPayment rejects a sale carrying two payment legs against
// the same tracked voucher (ADR-0084 brief addendum, correction 2). Nothing
// used to stop this; with ut-docs#1716's idempotency key — ONE 'redemption'
// voucher_transactions row per (voucher_id, sale_id), enforced by
// ux_voucher_tx_redemption_once — a second leg would either trip that
// constraint as a raw error mid-transaction or, worse, be mistaken for an
// already-applied reservation and silently skipped. Refused up front instead,
// fail-closed, in the same validation pass as the issued-in-this-same-sale
// guard. Two legs against one voucher have no legitimate use: a single leg
// for the combined amount is the same tender.
var ErrDuplicateVoucherPayment = errors.New("the same voucher cannot be redeemed twice in one sale")

// ErrInvalidSaleInput marks a CompleteSale refusal that depends only on the
// SaleInput itself, before any database work: the same input fails the same
// way on every retry (ut-docs#7597, ADR-0065 amendment). LAN-sync replay uses
// it to quarantine one such entry instead of wedging the batch. Stock, receipt
// allocation and database errors never carry it, and neither does the payment
// coverage shortfall (PaymentsShortError): it depends on the re-derived total.
var ErrInvalidSaleInput = errors.New("invalid sale input")

// invalidSaleInputError keeps the wrapped error's text unchanged, so callers
// that show it are unaffected; only errors.Is(err, ErrInvalidSaleInput) is new.
type invalidSaleInputError struct{ err error }

func (e invalidSaleInputError) Error() string   { return e.err.Error() }
func (e invalidSaleInputError) Unwrap() []error { return []error{ErrInvalidSaleInput, e.err} }

// invalidSaleInput marks a pure validation error. nil stays nil;
// ErrVoucherOvertender and ErrDuplicateVoucherPayment keep their own
// classification and are returned as they are.
func invalidSaleInput(err error) error {
	if err == nil || errors.Is(err, ErrVoucherOvertender) || errors.Is(err, ErrDuplicateVoucherPayment) {
		return err
	}
	return invalidSaleInputError{err: err}
}

// DuplicateVoucherPaymentError reports ErrDuplicateVoucherPayment (naming the
// voucher) when two payments carry the same non-empty, trimmed VoucherID,
// else nil. CompleteSale applies it in its validation pass; completeTender
// (internal/pages/pos_api.go) applies it BEFORE reserving anything on the
// primary, so an invalid sale never round-trips to the primary at all.
func DuplicateVoucherPaymentError(payments []PaymentInput) error {
	seen := make(map[string]int, len(payments))
	for i, p := range payments {
		vid := strings.TrimSpace(p.VoucherID)
		if vid == "" {
			continue
		}
		if first, dup := seen[vid]; dup {
			return fmt.Errorf("payments %d and %d: voucher %q: %w", first+1, i+1, vid, ErrDuplicateVoucherPayment)
		}
		seen[vid] = i
	}
	return nil
}

const receiptRetryLimit = 5

var errReceiptConflictRetry = errors.New("receipt_conflict_retry")

const (
	syncStatusQueued = "queued"
	syncStatusSynced = "synced"
)

var receiptAllocator = func(ctx context.Context, tx *sql.Tx, repo *data.POSRepo) (string, error) {
	return repo.NextReceiptNo(ctx, tx)
}

// displayNoAllocator (ut-docs#1817) mirrors receiptAllocator exactly --
// same test-seam shape (a package var, overridable in tests), same
// signature. Deliberately does NOT share a retry loop with receiptNo: a
// display-no collision within the same trading period only happens if two
// tills ever share a prefix (already a misconfiguration NextReceiptNo
// itself doesn't guard against either), and unlike receipt_no there is no
// UNIQUE constraint on display_no to conflict against -- see migration 014.
var displayNoAllocator = func(ctx context.Context, tx *sql.Tx, repo *data.POSRepo) (string, error) {
	return repo.NextDisplayNo(ctx, tx)
}

// RemoteOrderNo (ADR-0259) is set by the pages layer on every till: on an
// additional till it asks the main till for the sale's order number BEFORE
// the sale's transaction opens (one LAN call, short timeout, never inside the
// write lock) and says how the number is to be issued; nil or a main till
// answer OrderNoLegacy. Overridable in tests.
var RemoteOrderNo func(ctx context.Context, saleID, registerID string) (data.OrderNoMode, string)

// allocateDisplayNoForSale is the live checkout's order number: the ADR-0259
// scheme when it is in force, else displayNoAllocator (the per-till block).
// A test that replaces displayNoAllocator keeps getting it.
func allocateDisplayNoForSale(ctx context.Context, tx *sql.Tx, repo *data.POSRepo, saleID, registerID string, mode data.OrderNoMode, remote string) (string, error) {
	if mode == data.OrderNoLegacy && !repo.OrderNoLocationActiveIn(ctx, tx) {
		return displayNoAllocator(ctx, tx, repo)
	}
	return repo.AllocateOrderNo(ctx, tx, saleID, registerID, mode, remote)
}

func computeSaleTotals(in SaleInput) (subtotal, taxTotal, serviceCharge, voucherIssueTotal, total money.Money, err error) {
	// vatLines mirrors each line's recorded tax rate/gross/tax so taxTotal
	// below can be derived from the SAME VATBandsForSale apportionment the
	// invoice VAT table and day-close bands already use (eod_tax_bands.go,
	// invoice_page.go), rather than a second, independent accumulation that
	// can (and did, ut-docs#1035) silently drift from it: a flat per-line
	// sum here never reduced for in.SaleDiscount, while VATBandsForSale
	// correctly re-derives Tax per band for inclusive-priced sales.
	//
	// Known historical gap, deliberately not migrated (ut-docs#1114): a
	// sale row persisted by a PRE-#1035 build still carries the old flat
	// (undiscounted) tax_total for this one shape, so
	// sum(VATBandsForSale(...).Tax) for that row no longer equals its
	// stored tax_total once re-read by this fixed build — eod_tax_bands.go
	// documents the same gap at the identity it breaks. Not fixed by a
	// background UPDATE: for a German shop, a TSE-signed sale row is meant
	// to stay immutable together with its signed record (GoBD), so
	// silently rewriting a persisted tax_total after the fact is itself in
	// tension with that — arguably worse than the documented gap. Current
	// product-owner call (2026-08-27, no real shop live yet): leave
	// historical rows as-is unless concrete evidence surfaces that a real
	// filed VAT return was affected. Re-read ut-docs#1114 before adding a
	// reconciliation pass here.
	vatLines := make([]VATLine, 0, len(in.Lines)+len(in.VoucherIssues))
	for _, l := range in.Lines {
		if err := validateLine(l); err != nil {
			return 0, 0, 0, 0, 0, err
		}
		lineBase := AmountForQuantity(l.UnitPrice, l.Qty)
		if LineDiscountExceeds(l.UnitPrice, l.Qty, l.LineDiscount) {
			return 0, 0, 0, 0, 0, fmt.Errorf("invalid line discount for item %s", l.ItemID)
		}
		lineNet := lineBase.Sub(l.LineDiscount)
		// The second return is the line's GROSS amount either way (net+tax
		// exclusive, unchanged-i.e.-already-gross inclusive) -- exactly what
		// VATLine.LineTotal wants (see vat_breakdown.go's VATLine doc).
		lineTax, lineGross := ComputeTaxBasisPoints(lineNet, l.TaxRateBasisPoints, in.TaxInclusive)
		subtotal = subtotal.Add(lineNet)
		vatLines = append(vatLines, VATLine{RateBP: l.TaxRateBasisPoints, LineTotal: lineGross.Minor(), TaxAmount: lineTax.Minor()})
	}
	// Voucher issues, part 1 — validation and the single-purpose tax
	// (ut-docs#1008 / #1037). This runs BEFORE the VATBandsForSale call
	// below (it used to sit after the negative clamp, together with the
	// multi-purpose fold that is still down there) because a SINGLE-PURPOSE
	// voucher is itself a taxable line of this sale: its tax has to be in
	// vatLines for the banding to declare it, and its amount in subtotal so
	// the discount proration and the inclusive/exclusive identities treat it
	// exactly like a line (a single-purpose voucher is a supply of the good
	// at issue, §3 Abs. 14 UStG). The validation (count cap, amount > 0,
	// per-voucher ceiling) is shared by both kinds and is pure input
	// checking with no dependence on anything computed later, so moving it
	// up changes nothing for a multi-purpose issue except when its error
	// surfaces relative to a bad line — the multi-purpose fold itself stays
	// where it was, after the clamp, for the reason documented there.
	// ut-docs#1052: the per-voucher ceiling bounds each amount but not the
	// count, so cap that too rather than lean on the incidental
	// memory-exhaustion floor described on MaxVoucherIssuesPerSale.
	if len(in.VoucherIssues) > MaxVoucherIssuesPerSale {
		return 0, 0, 0, 0, 0, fmt.Errorf("sale issues %d vouchers, exceeding the maximum of %d per sale", len(in.VoucherIssues), MaxVoucherIssuesPerSale)
	}
	// chargeLines is the service-charge apportionment basis: the sale's
	// lines plus every single-purpose voucher, so the charge's tax is
	// weighted across the SAME set of rate bands VATBandsForSale will see
	// when the day-close/invoice re-derive this sale from its persisted
	// figures (they hand it the voucher as a line too) — otherwise the two
	// could disagree by a rounding unit on a sale carrying both.
	chargeLines := ChargeTaxLinesFromSale(in.Lines)
	for i, v := range in.VoucherIssues {
		if !v.Amount.IsPositive() {
			return 0, 0, 0, 0, 0, fmt.Errorf("voucher issue %d: amount must be > 0", i+1)
		}
		// Defense in depth for the int64-overflow coverage bypass (review
		// F3) — the same ceiling pos_api.go enforces at the HTTP boundary,
		// re-checked here because the API is not the only CompleteSale
		// caller (self-order, future plugin paths, journal replay).
		if v.Amount > MaxVoucherIssueAmount {
			return 0, 0, 0, 0, 0, fmt.Errorf("voucher issue %d: amount %d exceeds the maximum of %d minor units", i+1, v.Amount.Minor(), MaxVoucherIssueAmount.Minor())
		}
		// ut-docs#4252: a top-up adds to a multi-purpose voucher's
		// liability — never a taxable supply at issue.
		if v.TopUp && v.Purpose != "" && v.Purpose != data.VoucherPurposeMulti {
			return 0, 0, 0, 0, 0, fmt.Errorf("voucher issue %d: a top-up is always multi-purpose", i+1)
		}
		switch v.Purpose {
		case "", data.VoucherPurposeMulti:
			if v.VATRateBasisPoints != 0 {
				return 0, 0, 0, 0, 0, fmt.Errorf("voucher issue %d: a vat rate is only valid for a single-purpose voucher", i+1)
			}
		case data.VoucherPurposeSingle:
			if v.VATRateBasisPoints < 0 || v.VATRateBasisPoints > 10000 {
				return 0, 0, 0, 0, 0, fmt.Errorf("voucher issue %d: vat rate %d basis points is out of range (0-10000)", i+1, v.VATRateBasisPoints)
			}
			// Same call, same TaxInclusive flag as a line: Amount is gross
			// under inclusive pricing (tax carved out), net under exclusive
			// (tax on top) — no second inclusive/exclusive notion.
			lineTax, lineGross := ComputeTaxBasisPoints(v.Amount, v.VATRateBasisPoints, in.TaxInclusive)
			subtotal = subtotal.Add(v.Amount)
			vatLines = append(vatLines, VATLine{RateBP: v.VATRateBasisPoints, LineTotal: lineGross.Minor(), TaxAmount: lineTax.Minor(), SinglePurposeVoucher: true})
			chargeLines = append(chargeLines, ChargeTaxLine{RateBP: v.VATRateBasisPoints, Net: v.Amount})
		default:
			return 0, 0, 0, 0, 0, fmt.Errorf("voucher issue %d: unknown purpose %q", i+1, v.Purpose)
		}
	}
	// serviceCharge=0 here deliberately: VATBandsForSale's discount
	// apportionment never touches service-charge tax (it's added to bands
	// in a separate step, after this one, in VATBandsForSale itself), so
	// leaving it out keeps this call scoped to exactly the line+discount
	// figure and orthogonal to the chargeTax fold below -- no double count.
	for _, b := range VATBandsForSale(vatLines, in.SaleDiscount.Minor(), in.TaxInclusive, nil) {
		taxTotal = taxTotal.Add(money.FromMinor(b.Tax))
	}
	if taxTotal.IsNegative() {
		// An over-discount (SaleDiscount exceeding subtotal) can drive a
		// band's Gross negative -- total is already floored below for the
		// same reason; mirror that here so a persisted sale never carries a
		// negative tax_total.
		taxTotal = 0
	}
	discountedSubtotal := subtotal.Sub(in.SaleDiscount)
	// ADR-0062 Decision 1: validated PER ITEM — a negative charge is a
	// discount wearing a charge's clothes and would bypass the
	// sale_discounts audit trail, even when the list's sum stays positive.
	for i, c := range in.Charges {
		if c.Amount.IsNegative() {
			return 0, 0, 0, 0, 0, fmt.Errorf("charge %d (%s): amount must be >= 0", i+1, c.Key)
		}
	}
	serviceCharge = SumCharges(in.Charges)
	// ADR-0061 Decision 2 / ADR-0062 Decision 4: every charge is ALWAYS
	// taxed — at its own plugin-answered flat basis when one was threaded
	// through, else apportioned across the sale's own per-line rate bands
	// (the fail-closed default; no plugin subsystem exists in this package,
	// so nothing here can be asked — the untaxed path is unreachable by
	// construction). Inclusive pricing embeds each charge's tax inside its
	// amount (taxTotal declares it, total is unchanged); exclusive adds it
	// on top via the taxTotal fold below — the same split the lines get.
	chargeTax := ChargesTax(in.Charges, chargeLines, in.TaxInclusive)
	taxTotal = taxTotal.Add(chargeTax)
	total = discountedSubtotal.Add(serviceCharge)
	if !in.TaxInclusive {
		total = total.Add(taxTotal)
	}
	if total.IsNegative() {
		total = 0
	}
	// Voucher issues, part 2 — the MULTI-PURPOSE fold (ut-docs#1008): a 0%
	// liability the customer pays for — folded into total AFTER the
	// negative clamp (a sale discount must never eat into a voucher's face
	// value: the full amount is owed to the future bearer), and NEVER into
	// subtotal/taxTotal (it is not revenue and not a taxable supply; VAT
	// arises only at redemption, ut-docs#1008). The summed face value is
	// returned separately so CompleteSale can persist it on the sale header
	// (sales.voucher_issue_total, migration 069) — InferTaxInclusive needs
	// it on the other side of its identity. A single-purpose voucher
	// (ut-docs#1037) was already taxed into subtotal/vatLines in part 1
	// above and is skipped here: it is not a liability and must not reach
	// voucherIssueTotal, or InferTaxInclusive's identity would double-count
	// it. Validation (count, amount, ceiling) already ran in part 1.
	const maxMoney = money.Money(math.MaxInt64)
	for i, v := range in.VoucherIssues {
		if v.Purpose == data.VoucherPurposeSingle {
			continue
		}
		// ut-docs#1052: assert the running-total guarantee explicitly
		// instead of relying on the count/amount ceilings above making it
		// merely incidental -- this can't actually trip given those
		// ceilings (50 * 100,000,000.00 is nowhere near 2^63-1), but it
		// means the invariant is checked, not assumed.
		if voucherIssueTotal > maxMoney-v.Amount || total > maxMoney-v.Amount {
			return 0, 0, 0, 0, 0, fmt.Errorf("voucher issue %d: running total would overflow", i+1)
		}
		voucherIssueTotal = voucherIssueTotal.Add(v.Amount)
		total = total.Add(v.Amount)
	}
	return subtotal, taxTotal, serviceCharge, voucherIssueTotal, total, nil
}

// summarizeLineInputs is SummarizeOrderType over SaleLineInputs (no lines
// -> "" -- a persisted sale always has lines, validateLine rejects none).
func summarizeLineInputs(lines []SaleLineInput) string {
	dineIn, takeaway := false, false
	for _, l := range lines {
		if NormalizeLineOrderType(l.OrderType) == OrderTypeTakeaway {
			takeaway = true
		} else {
			dineIn = true
		}
	}
	switch {
	case dineIn && takeaway:
		return OrderTypeMixed
	case takeaway:
		return OrderTypeTakeaway
	default:
		return ""
	}
}

// netPayments validates the payment list and returns the sum that must cover
// `total` (the sale's computed total, passed in so a tracked voucher
// redemption can be capped at what the sale still needs at its point in the
// list — review F4).
//
// Coverage is Σ(Amount - ChangeGiven - TipAmount) (ut-docs#2975): Amount
// includes any tip (ut-docs#2571), and a tip is the customer's gratuity, not
// sale money, so it never covers the total — the same net the per-method
// tax-band queries in internal/data/pos_repo.go use. legacyTipCoverage
// (SaleInput.LegacyTipCoverage, journal replay only) keeps the pre-#2975
// Amount - ChangeGiven.
func netPayments(payments []PaymentInput, total money.Money, legacyTipCoverage bool) (money.Money, error) {
	var sum money.Money
	if len(payments) == 0 {
		// ut-docs#1561: a marginal (per-request) net can legitimately compute
		// to EXACTLY zero for an otherwise-valid partial refund of a heavily-
		// discounted line — the running per-key discount clamp in
		// refund_page.go (ut-docs#1531) can land a later partial request's
		// own line net at exactly 0 even though earlier and later requests
		// against the same original line are genuinely nonzero. A zero total
		// needs no payment at all (a stock-only return/adjustment); every
		// other (nonzero) total still requires at least one payment, same as
		// before this card.
		if total.IsZero() {
			return 0, nil
		}
		return 0, NoPaymentsError{Total: total}
	}
	for i, p := range payments {
		if p.MethodID == "" {
			return 0, fmt.Errorf("payment %d missing method", i+1)
		}
		if !p.Amount.IsPositive() {
			return 0, fmt.Errorf("payment %d amount must be > 0", i+1)
		}
		if p.ChangeGiven.IsNegative() {
			return 0, fmt.Errorf("payment %d change must be >= 0", i+1)
		}
		if p.ChangeGiven > p.Amount {
			return 0, fmt.Errorf("payment %d change cannot exceed amount", i+1)
		}
		if p.TipAmount.IsNegative() {
			return 0, fmt.Errorf("payment %d tip must be >= 0", i+1)
		}
		switch p.TipRecipient {
		case "", TipRecipientEmployee, TipRecipientBusiness:
		default:
			return 0, fmt.Errorf("payment %d tip recipient must be %q or %q", i+1, TipRecipientEmployee, TipRecipientBusiness)
		}
		if p.VoucherID != "" {
			// Tracked voucher redemption (ut-docs#1008): rides the existing
			// 'voucher' payment method only, and — fail-closed, this card
			// defers any split/change semantics for vouchers — never gives
			// change or carries a tip: the debited amount must be exactly
			// what the payments row records.
			if strings.ToLower(strings.TrimSpace(p.MethodID)) != "voucher" {
				return 0, fmt.Errorf("payment %d: voucher_id requires the voucher payment method", i+1)
			}
			if p.ChangeGiven.IsPositive() {
				return 0, fmt.Errorf("payment %d: a voucher redemption cannot give change", i+1)
			}
			if p.TipAmount.IsPositive() {
				return 0, fmt.Errorf("payment %d: a voucher redemption cannot carry a tip", i+1)
			}
			// Same identifier bounds the issue path and GET /api/vouchers/{id}
			// enforce (review minor F6) — one shared rule for every surface a
			// voucher id enters through.
			if err := validateVoucherID(p.VoucherID); err != nil {
				return 0, fmt.Errorf("payment %d: %w", i+1, err)
			}
			// Over-tender cap (review F4): with change and tips forbidden
			// above, any excess over what the sale still needs at this point
			// would be silently drained from the voucher's balance and lost
			// to the customer — refuse instead. `sum` is the coverage
			// contributed by the payments before this one.
			if outstanding := total.Sub(sum); p.Amount > outstanding {
				return 0, fmt.Errorf("payment %d (amount %d, outstanding %d): %w", i+1, p.Amount.Minor(), outstanding.Minor(), ErrVoucherOvertender)
			}
		}
		applied := p.Amount.Sub(p.ChangeGiven)
		if !legacyTipCoverage {
			if p.TipAmount > applied {
				return 0, fmt.Errorf("payment %d tip cannot exceed amount less change", i+1)
			}
			applied = applied.Sub(p.TipAmount)
		}
		if applied > money.FromMinor(math.MaxInt64).Sub(sum) {
			return 0, fmt.Errorf("payment %d amount overflows the payment total", i+1)
		}
		sum = sum.Add(applied)
	}
	return sum, nil
}

// CheckPaymentCoverage runs CompleteSale's per-payment validation and
// coverage check (netPayments against the computed total) without touching
// the database — only those; CompleteSale's other checks (returns, voucher
// issues, duplicate voucher legs) still run where they always did — so a tender path can refuse a sale whose payments can't cover
// it BEFORE any payment plugin authorizes (charges) a card (ut-docs#2975).
// CompleteSale still runs the same check itself; this is an earlier copy of
// it, never a replacement.
func CheckPaymentCoverage(in SaleInput) error {
	// ut-docs#7594: refused here, not in computeSaleTotals, which journal
	// replay and refunds share and must keep accepting.
	if in.SaleDiscount.IsNegative() {
		return ErrNegativeSaleDiscount
	}
	total, err := coverageTotal(in)
	if err != nil {
		return err
	}
	return checkCoverage(in.Payments, total, in.LegacyTipCoverage)
}

// coverageTotal is the sale total CheckPaymentCoverage (and
// CheckNonCashOvertender) measure payments against.
func coverageTotal(in SaleInput) (money.Money, error) {
	// Same variant normalization CompleteSale applies before its own
	// computeSaleTotals (a variant line's ItemID is cleared), on a copy so
	// the caller's Lines are untouched.
	lines := make([]SaleLineInput, len(in.Lines))
	copy(lines, in.Lines)
	for i := range lines {
		if lines[i].VariantID != "" {
			lines[i].ItemID = ""
		}
	}
	in.Lines = lines
	_, _, _, _, total, err := computeSaleTotals(in)
	return total, err
}

// checkCoverage is the one coverage rule CompleteSale and
// CheckPaymentCoverage share.
func checkCoverage(payments []PaymentInput, total money.Money, legacyTipCoverage bool) error {
	netPaid, err := netPayments(payments, total, legacyTipCoverage)
	if err != nil {
		return err
	}
	if netPaid < total {
		return PaymentsShortError{NetPaid: netPaid, Total: total}
	}
	return nil
}

// PaymentsShortError is the coverage shortfall. It compares the re-derived
// total, which depends on the till doing the sale, so it is deliberately not
// ErrInvalidSaleInput (ut-docs#7597, ADR-0065 amendment).
type PaymentsShortError struct{ NetPaid, Total money.Money }

func (e PaymentsShortError) Error() string {
	return fmt.Sprintf("payments (%d) do not cover total (%d)", e.NetPaid, e.Total)
}

// NoPaymentsError is a nonzero re-derived total with no payment. Like
// PaymentsShortError it depends on the till doing the sale (a fully discounted
// sale rung with total 0 can re-derive above 0 on the main till), so it is
// deliberately not ErrInvalidSaleInput (ut-docs#7597, ADR-0065 amendment).
type NoPaymentsError struct{ Total money.Money }

func (e NoPaymentsError) Error() string { return "sale requires at least one payment" }

func deriveTenderType(payments []PaymentInput) string {
	if len(payments) == 0 {
		return "unknown"
	}
	method := strings.ToLower(strings.TrimSpace(payments[0].MethodID))
	if method == "" {
		method = "unknown"
	}
	for i := 1; i < len(payments); i++ {
		next := strings.ToLower(strings.TrimSpace(payments[i].MethodID))
		if next != method {
			return "split"
		}
	}
	return method
}

func isReceiptConflictErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "receipt_no") && strings.Contains(strings.ToLower(msg), "unique")
}

// insufficientStockError is the "refuse negative stock" rule, shared by
// CompleteSale's own transaction and CheckStockAvailable's early copy of it.
// Same semantics as the per-line loop it came from, deliberately: every line
// is checked independently against the same pre-sale quantity (a key absent
// from the map reads as 0, CurrentQty's found=false meaning). Two lines
// selling the same item are NOT checked against a running total: a
// pre-existing quirk, preserved; the batched check must not be stricter than
// the loop it replaced (ut-docs#1318).
func insufficientStockError(in SaleInput, currentQtys map[data.StockKey]float64, isUntracked func(SaleLineInput) bool) error {
	for _, l := range in.Lines {
		if isUntracked(l) {
			continue
		}
		cur := currentQtys[data.StockKey{LocationID: l.LocationID, ItemID: l.ItemID, VariantID: l.VariantID}]
		qtyDelta := l.Qty
		if in.SaleType == "sale" {
			qtyDelta = -qtyDelta
		}
		if cur+qtyDelta < 0 {
			return fmt.Errorf("insufficient stock for item %s at location %s (have %.2f, need %.2f)", valueOrDefault(l.ItemID, l.VariantID), l.LocationID, cur, l.Qty)
		}
	}
	return nil
}

// CheckStockAvailable runs CompleteSale's "refuse negative stock" rule on its
// own, outside any transaction, so a tender path can refuse a sale the shop
// has no stock for BEFORE any payment plugin authorizes (charges) a card
// (owner bug 2026-12-23: the card was charged, the sale then refused for
// stock, and the charge refunded). CompleteSale still runs the same rule
// inside its transaction; this is an earlier copy of it, never a replacement:
// stock can change between this read and the commit, and that later refusal
// is what the tender path's compensating reversal is for.
//
// Returns nil when the sale allows negative stock. A failed read is returned
// as an error (nothing has been charged yet, and CompleteSale needs the same
// rows).
func CheckStockAvailable(ctx context.Context, sqlDB *sql.DB, in SaleInput) error {
	if in.AllowNegativeInventory || len(in.Lines) == 0 {
		return nil
	}
	if in.SaleType == "" {
		in.SaleType = "sale"
	}
	// Same variant normalization CompleteSale applies (a variant line's
	// ItemID is cleared), on a copy so the caller's Lines are untouched.
	lines := make([]SaleLineInput, len(in.Lines))
	copy(lines, in.Lines)
	stockKeys := make([]data.StockKey, 0, len(lines))
	trackKeys := make([]data.StockTrackKey, 0, len(lines))
	for i := range lines {
		if lines[i].VariantID != "" {
			lines[i].ItemID = ""
		}
		l := lines[i]
		stockKeys = append(stockKeys, data.StockKey{LocationID: l.LocationID, ItemID: l.ItemID, VariantID: l.VariantID})
		if l.ItemID != "" || l.VariantID != "" {
			trackKeys = append(trackKeys, data.StockTrackKey{ItemID: l.ItemID, VariantID: l.VariantID})
		}
	}
	in.Lines = lines
	repo := data.NewPOSRepo(sqlDB)
	currentQtys, err := repo.CurrentQtyBatch(ctx, nil, stockKeys)
	if err != nil {
		return err
	}
	untracked, err := repo.UntrackedByKey(ctx, nil, trackKeys)
	if err != nil {
		return err
	}
	return insufficientStockError(in, currentQtys, func(l SaleLineInput) bool {
		if l.ItemID == "" && l.VariantID == "" {
			return false
		}
		return untracked[data.StockTrackKey{ItemID: l.ItemID, VariantID: l.VariantID}]
	})
}

// CompleteSale persists a sale (or return) with lines, payments, stock movements, discounts, and optional sale link.
// It enforces payment coverage, FK constraints, and uses a single transaction for integrity.
func CompleteSale(ctx context.Context, sqlDB *sql.DB, in SaleInput) (string, error) {
	return completeSale(ctx, sqlDB, in, false)
}

// errCheckedOnly rolls a checked sale back.
var errCheckedOnly = errors.New("checked only")

// CheckSale does everything CompleteSale does and takes it back, so that a sale
// the till cannot store is refused before it is signed (ut-docs#8926). It does
// not change in, and it asks no other till.
func CheckSale(ctx context.Context, sqlDB *sql.DB, in SaleInput) error {
	in.Lines = slices.Clone(in.Lines)
	in.Payments = slices.Clone(in.Payments)
	in.VoucherIssues = slices.Clone(in.VoucherIssues)
	_, err := completeSale(ctx, sqlDB, in, true)
	if errors.Is(err, errCheckedOnly) {
		return nil
	}
	return err
}

func completeSale(ctx context.Context, sqlDB *sql.DB, in SaleInput, checkOnly bool) (string, error) {
	repo := data.NewPOSRepo(sqlDB)
	// A voucher-only sale (ut-docs#1008) is legitimate — a customer buying
	// just a gift voucher rings no article line at all.
	if len(in.Lines) == 0 && len(in.VoucherIssues) == 0 {
		return "", invalidSaleInput(errors.New("sale requires at least one line or voucher issue"))
	}
	if in.SaleType == "" {
		in.SaleType = "sale"
	}
	// Voucher flows are sale-only in this card (ut-docs#1008 non-goals):
	// issuing a voucher on a return, or refunding onto a tracked voucher,
	// are undesigned — fail closed rather than invent semantics here.
	if in.SaleType == "return" {
		if len(in.VoucherIssues) > 0 {
			return "", invalidSaleInput(errors.New("a return cannot issue vouchers"))
		}
		for i, p := range in.Payments {
			if p.VoucherID != "" {
				return "", invalidSaleInput(fmt.Errorf("payment %d: a return cannot redeem a tracked voucher", i+1))
			}
		}
	}
	// Normalize/generate voucher identifiers ONCE, before the receipt retry
	// loop below — a retried transaction must issue the SAME voucher codes
	// it would have on the first attempt.
	issuedIDs := make(map[string]bool, len(in.VoucherIssues))
	topUpIDs := make(map[string]bool)
	for i := range in.VoucherIssues {
		id := strings.TrimSpace(in.VoucherIssues[i].VoucherID)
		// ut-docs#4252: a top-up names the voucher it credits — never a
		// generated number — and one voucher is issued OR topped up at
		// most once per sale (a second line for it would be a basket
		// bug; the basket itself refuses a number already on a line).
		if in.VoucherIssues[i].TopUp {
			if id == "" {
				return "", invalidSaleInput(fmt.Errorf("voucher issue %d: a top-up needs the voucher number", i+1))
			}
			if issuedIDs[id] {
				return "", invalidSaleInput(fmt.Errorf("voucher issue %d: voucher %q is already in this sale", i+1, id))
			}
			topUpIDs[id] = true
		} else if topUpIDs[id] {
			return "", invalidSaleInput(fmt.Errorf("voucher issue %d: voucher %q is already in this sale", i+1, id))
		}
		if id == "" {
			id = uuid.NewString()
		}
		if err := validateVoucherID(id); err != nil {
			return "", invalidSaleInput(fmt.Errorf("voucher issue %d: %w", i+1, err))
		}
		in.VoucherIssues[i].VoucherID = id
		in.VoucherIssues[i].HolderLabel = strings.TrimSpace(in.VoucherIssues[i].HolderLabel)
		issuedIDs[id] = true
	}
	// Normalize each payment's redemption identifier the same way (review
	// minor F6 — the redemption path used to accept what the issue path
	// rejects), and refuse redeeming a voucher this SAME sale is issuing
	// (review major F5): CompleteSale writes the issue rows before the
	// payment loop runs, so without this guard a self-referencing sale
	// fabricated an issue+redemption pair — inflating both GUTSCHEINE
	// counters and Gross — with no real prior liability behind it. Same
	// fail-closed style as the SaleType == "return" guard above.
	for i := range in.Payments {
		vid := strings.TrimSpace(in.Payments[i].VoucherID)
		in.Payments[i].VoucherID = vid
		if vid == "" {
			continue
		}
		if issuedIDs[vid] {
			return "", invalidSaleInput(fmt.Errorf("payment %d: voucher %q is issued in this same sale and cannot also pay for it", i+1, vid))
		}
	}
	// …and refuse two payment legs against the SAME voucher (ADR-0084,
	// ut-docs#1716): the (voucher_id, sale_id) redemption idempotency key
	// admits exactly one redemption per voucher per sale. Checked after the
	// trim above so " GS-1 " and "GS-1" are recognized as the same voucher.
	if err := DuplicateVoucherPaymentError(in.Payments); err != nil {
		return "", invalidSaleInput(err)
	}
	// ut-docs#3340: refuse an unknown ID-check outcome up front, before
	// any transaction — never leave the schema CHECK as the only line of
	// defence (it would fail the whole sale mid-transaction instead).
	for i, c := range in.AgeVerifications {
		if !ValidAgeVerificationOutcome(string(c.Outcome)) {
			return "", invalidSaleInput(fmt.Errorf("age verification %d: invalid outcome %q", i+1, c.Outcome))
		}
	}
	if in.Currency == "" {
		in.Currency = "GBP"
	}
	// ADR-0073: normalize every LINE's order type at this one choke point
	// (cashier, kiosk, sync replay, refund, return all pass through here),
	// then DERIVE the header summary from the lines. A caller-supplied
	// header is only consulted for the legacy case -- "takeaway" with no
	// line carrying a value -- where it is the only record of the lines'
	// mode (pre-1.5.0 LAN journal, pre-ADR-0073 held sale). Anything else a
	// caller wrote in the header is discarded, so a mixed sale can never be
	// labelled "takeaway" and "mixed" can never land on a line.
	anyLineTyped := false
	for i := range in.Lines {
		in.Lines[i].OrderType = NormalizeLineOrderType(in.Lines[i].OrderType)
		if in.Lines[i].OrderType != "" {
			anyLineTyped = true
		}
	}
	if !anyLineTyped && in.OrderType == OrderTypeTakeaway {
		for i := range in.Lines {
			in.Lines[i].OrderType = OrderTypeTakeaway
		}
	}
	// A legacy RETURN (second-round review, ut-docs#1181): the pre-ADR-0073
	// refund path never set a header on a return, so an old-build peer's
	// journaled return arrives with header "" AND untyped lines — the
	// takeaway rule above cannot fire. Inherit each line's mode from the
	// ORIGINAL sale's persisted lines (matched the same way the refund
	// pool is keyed: item, variant, unit price) — the runtime twin of
	// migration 078's sale_links backfill — or the whole refund pool would
	// be keyed per mode while this return's lines sit under dine-in, and a
	// fully-refunded takeaway unit could be refunded again.
	if !anyLineTyped && in.SaleType == "return" && in.OriginalSaleID != "" {
		if orig, err := repo.ListSaleLineSnapshots(ctx, in.OriginalSaleID); err == nil && len(orig) > 0 {
			modeFor := map[string]string{}
			for _, o := range orig {
				if o.OrderType == OrderTypeTakeaway {
					modeFor[o.ItemID+"|"+o.VariantID+"|"+strconv.FormatInt(o.UnitPrice, 10)] = OrderTypeTakeaway
				}
			}
			for i := range in.Lines {
				l := in.Lines[i]
				k := l.ItemID + "|" + l.VariantID + "|" + strconv.FormatInt(l.UnitPrice.Minor(), 10)
				if l.VariantID != "" {
					k = "|" + l.VariantID + "|" + strconv.FormatInt(l.UnitPrice.Minor(), 10)
				}
				if m, ok := modeFor[k]; ok {
					in.Lines[i].OrderType = m
				}
			}
		}
	}
	in.OrderType = summarizeLineInputs(in.Lines)
	// ut-docs#744: a variant resolved by barcode carries BOTH ItemID and
	// VariantID upstream (ui.PriceResolverAdapter deliberately keeps ItemID
	// alongside VariantID on the live BasketLine -- internal/pages/tax_hook.go's
	// tax.rate.ask payload still needs it there for a variant line). But a
	// sale line's *persisted* identity must be exactly one of the two, same
	// as the sale_lines/inventory/stock_movements CHECK constraints already
	// require -- so normalize here, at the one choke point every caller
	// (cashier, kiosk, sync replay, refund, return) goes through, rather
	// than trusting every SaleLineInput{} construction site to get this
	// right individually. VariantID wins: it's the more specific identity.
	//
	// This mutates in.Lines[i] in place, and since in.Lines is a slice,
	// that mutation is visible to the caller's own backing array after
	// CompleteSale returns -- deliberately: publishStockAdjustedForSale
	// (pos_api.go) and warnIfStockNegative (sync_sales.go) both read
	// l.ItemID/l.VariantID from the same Lines slice post-completion, and
	// need the cleared form (CurrentQty's own query only matches when
	// exactly one is set, same as the CHECK constraints above). A caller
	// that passed a defensive copy of Lines would silently lose this and
	// read the wrong inventory row -- same fragility class already called
	// out for PaymentInput.TipAmount aliasing in pos_api.go.
	for i := range in.Lines {
		if in.Lines[i].VariantID != "" {
			in.Lines[i].ItemID = ""
		}
	}
	subtotal, taxTotal, serviceCharge, voucherIssueTotal, total, err := computeSaleTotals(in)
	if err != nil {
		return "", invalidSaleInput(err)
	}
	if err := checkCoverage(in.Payments, total, in.LegacyTipCoverage); err != nil {
		var ps PaymentsShortError
		var np NoPaymentsError
		if errors.As(err, &ps) || errors.As(err, &np) {
			return "", err
		}
		return "", invalidSaleInput(err)
	}
	saleID := in.SaleID
	if saleID == "" {
		saleID = uuid.NewString()
	}

	// ADR-0259: an additional till asks the main till for the order number
	// now, before any transaction is open.
	orderNoMode, orderNoRemote := data.OrderNoLegacy, ""
	if in.DisplayNo == "" && RemoteOrderNo != nil && !checkOnly {
		orderNoMode, orderNoRemote = RemoteOrderNo(ctx, saleID, in.RegisterID)
	}

	providedReceipt := in.ReceiptNo
	tenderType := deriveTenderType(in.Payments)

	for attempt := 0; attempt < receiptRetryLimit; attempt++ {
		in.ReceiptNo = providedReceipt

		err = db.WithTx(ctx, sqlDB, func(tx *sql.Tx) error {
			// ut-docs#1318: ONE batched inventory read for every line's stock
			// key, replacing the old per-line CurrentQty loop. The map also
			// feeds RecordStockMovementsBatch's has-row/needs-row split below,
			// so it is read even when the stock check itself is bypassed.
			stockKeys := make([]data.StockKey, 0, len(in.Lines))
			for _, l := range in.Lines {
				stockKeys = append(stockKeys, data.StockKey{LocationID: l.LocationID, ItemID: l.ItemID, VariantID: l.VariantID})
			}
			currentQtys, err := repo.CurrentQtyBatch(ctx, tx, stockKeys)
			if err != nil {
				return err
			}
			// ut-docs#1850: per-item stock tracking. An item/variant flagged
			// stock_untracked never gets a stock check or a stock movement,
			// regardless of the shop-wide AllowNegativeInventory switch (that
			// switch narrows back to "permit negatives on items you DO
			// track"). A line with neither ItemID nor VariantID (an ad-hoc,
			// non-catalog line) has no item to be untracked, so it's excluded
			// from the lookup and treated as tracked — unchanged behavior.
			trackKeys := make([]data.StockTrackKey, 0, len(in.Lines))
			for _, l := range in.Lines {
				if l.ItemID == "" && l.VariantID == "" {
					continue
				}
				trackKeys = append(trackKeys, data.StockTrackKey{ItemID: l.ItemID, VariantID: l.VariantID})
			}
			untrackedFlags, err := repo.UntrackedByKey(ctx, tx, trackKeys)
			if err != nil {
				return err
			}
			// isUntracked defaults false (tracked) for a line with no
			// catalog item, and fail-safe defaults false (tracked) for any
			// key UntrackedByKey's lookup didn't resolve (a missing key's
			// zero value is false) — never silently stop tracking stock
			// because a lookup came back empty.
			isUntracked := func(l SaleLineInput) bool {
				if l.ItemID == "" && l.VariantID == "" {
					return false
				}
				return untrackedFlags[data.StockTrackKey{ItemID: l.ItemID, VariantID: l.VariantID}]
			}
			if !in.AllowNegativeInventory {
				if err := insufficientStockError(in, currentQtys, isUntracked); err != nil {
					return err
				}
			}

			receiptNo := in.ReceiptNo
			now := time.Now().UTC().Format(time.RFC3339)
			syncStatus := syncStatusSynced
			syncNextAttemptAt := ""
			if in.Offline {
				syncStatus = syncStatusQueued
				syncNextAttemptAt = now
			}
			if receiptNo == "" {
				var err error
				receiptNo, err = receiptAllocator(ctx, tx, repo)
				if err != nil {
					return err
				}
			}
			// ut-docs#1817: same allocate-when-empty shape as receiptNo just
			// above, in the SAME transaction -- a synced/replayed journal
			// (sync_sales.go) always arrives with in.DisplayNo already set,
			// so this only ever allocates on the live checkout path.
			displayNo := in.DisplayNo
			if displayNo == "" {
				var err error
				displayNo, err = allocateDisplayNoForSale(ctx, tx, repo, saleID, in.RegisterID, orderNoMode, orderNoRemote)
				if err != nil {
					return err
				}
			}
			if err := repo.InsertSale(ctx, tx, data.InsertSaleParams{
				SaleID:                  saleID,
				ReceiptNo:               receiptNo,
				DisplayNo:               displayNo,
				SaleType:                in.SaleType,
				RegisterID:              in.RegisterID,
				CashierID:               in.CashierID,
				CustomerID:              in.CustomerID,
				Currency:                in.Currency,
				Subtotal:                subtotal.Minor(),
				DiscountTotal:           in.SaleDiscount.Minor(),
				TaxTotal:                taxTotal.Minor(),
				Total:                   total.Minor(),
				ServiceCharge:           serviceCharge.Minor(),
				ServiceChargeTaxBasisBP: derivedChargeTaxBasisBP(in.Charges),
				VoucherIssueTotal:       voucherIssueTotal.Minor(),
				TaxInclusive:            &in.TaxInclusive,
				Note:                    in.Note,
				CreatedAt:               valueOrDefault(in.CreatedAt, now),
				CompletedAt:             now,
				TillID:                  in.TillID,
				TenderType:              tenderType,
				OrderType:               in.OrderType,
				TableID:                 in.TableID,
				Offline:                 in.Offline,
				SyncStatus:              syncStatus,
				SyncAttempts:            0,
				SyncNextAttemptAt:       syncNextAttemptAt,
				SyncLastError:           "",
			}); err != nil {
				if in.ReceiptNo == "" && isReceiptConflictErr(err) {
					return errReceiptConflictRetry
				}
				return err
			}
			// ADR-0062 Decision 2: the itemized list, in the SAME
			// transaction and from the SAME []ChargeInput the derived sales
			// columns above came from, so the two can never drift. A sale
			// with no charges writes no rows.
			if err := repo.InsertSaleCharges(ctx, tx, saleID, saleChargeRows(in.Charges)); err != nil {
				return err
			}
			// ut-docs#3340: the ID-check log, in the SAME transaction as the
			// sale row it references (sales.id exists from InsertSale just
			// above), with the sale's own timestamp. A failure here rolls the
			// whole sale back — a restricted item is never sold with its
			// verification silently missing.
			for _, c := range in.AgeVerifications {
				cashier := c.CashierID
				if cashier == "" {
					cashier = in.CashierID
				}
				if err := repo.InsertAgeVerification(ctx, tx, saleID, c.ItemID, c.ItemName, string(c.Outcome), cashier, now, ""); err != nil {
					return err
				}
			}
			in.ReceiptNo = receiptNo
			in.DisplayNo = displayNo

			// ut-docs#1318: build every per-line row up front (line IDs are
			// caller-generated, same as before), then land them in a handful
			// of batched statements instead of ~5 statements per line. The
			// sale-level discount rides in the same discounts batch, as its
			// first row, so its relative order in sale_discounts is unchanged.
			lineRows := make([]data.SaleLineRow, 0, len(in.Lines))
			var modifierRows []data.SaleLineModifierRow
			var discountRows []data.SaleDiscountRow
			if in.SaleDiscount.IsPositive() {
				discountRows = append(discountRows, data.SaleDiscountRow{
					ID:     uuid.NewString(),
					SaleID: saleID,
					Type:   "fixed",
					Value:  in.SaleDiscount.Minor(),
					Amount: in.SaleDiscount.Minor(),
					Reason: "sale_discount",
				})
			}
			movements := make([]data.StockMovementInput, 0, len(in.Lines))
			for i, l := range in.Lines {
				lineID := uuid.NewString()
				lineBase := AmountForQuantity(l.UnitPrice, l.Qty)
				lineNet := lineBase.Sub(l.LineDiscount)
				lineTax, _ := ComputeTaxBasisPoints(lineNet, l.TaxRateBasisPoints, in.TaxInclusive)
				// Inclusive pricing: the ticket price already contains the
				// tax — after-tax IS the price, before-tax is net of it.
				// Exclusive: tax goes on top. (Was unconditionally on-top:
				// inflated total_after_tax + TopItems revenue for inclusive
				// shops; repaired by migration 012.)
				totalBeforeTax := lineNet
				totalAfterTax := lineNet.Add(lineTax)
				if in.TaxInclusive {
					totalBeforeTax = lineNet.Sub(lineTax)
					totalAfterTax = lineNet
				}

				lineRows = append(lineRows, data.SaleLineRow{
					ID:             lineID,
					SaleID:         saleID,
					LineNo:         i + 1,
					ItemID:         l.ItemID,
					VariantID:      l.VariantID,
					Name:           l.Name,
					SKU:            l.SKU,
					Barcode:        l.Barcode,
					Qty:            l.Qty,
					UnitPrice:      l.UnitPrice.Minor(),
					LineDiscount:   l.LineDiscount.Minor(),
					TaxRateBP:      l.TaxRateBasisPoints,
					TaxAmount:      lineTax.Minor(),
					TotalBeforeTax: totalBeforeTax.Minor(),
					TotalAfterTax:  totalAfterTax.Minor(),
					OrderType:      l.OrderType,
					RefundOfLineID: l.RefundOfLineID,
					PluginRef:      l.PluginRef,
					PluginRefBy:    l.PluginRefBy,
					StaffID:        l.StaffID,
					StaffName:      l.StaffName,
				})

				for _, m := range l.Modifiers {
					modifierRows = append(modifierRows, data.SaleLineModifierRow{
						ID:              uuid.NewString(),
						SaleLineID:      lineID,
						GroupID:         m.GroupID,
						OptionID:        m.OptionID,
						GroupName:       m.GroupName,
						OptionName:      m.OptionName,
						PriceDeltaMinor: m.PriceDeltaMinor,
					})
				}

				if l.LineDiscount.IsPositive() {
					discountRows = append(discountRows, data.SaleDiscountRow{
						ID:     uuid.NewString(),
						SaleID: saleID,
						LineID: lineID,
						Type:   "fixed",
						Value:  l.LineDiscount.Minor(),
						Amount: l.LineDiscount.Minor(),
						Reason: "line_discount",
					})
				}

				// Stock movement: negative for sale, positive for return.
				// ut-docs#1850: an untracked item/variant gets no
				// stock_movements row and no inventory row at all — skip it
				// entirely rather than recording a movement that would
				// otherwise drive its inventory row negative or into
				// existence for the first time.
				if isUntracked(l) {
					continue
				}
				qty := l.Qty
				if in.SaleType == "sale" {
					qty = -qty
				}
				movements = append(movements, data.StockMovementInput{
					ItemID:     l.ItemID,
					VariantID:  l.VariantID,
					LocationID: l.LocationID,
					SaleLineID: lineID,
					Type:       in.SaleType,
					Quantity:   qty,
					ActorID:    in.ActorID,
				})
			}

			// FK ordering: sale_line_modifiers.sale_line_id,
			// sale_discounts.line_id and stock_movements.sale_line_id all
			// reference sale_lines(id) — the lines batch MUST land first.
			if err := repo.InsertSaleLinesBatch(ctx, tx, lineRows); err != nil {
				return err
			}
			if err := repo.InsertSaleLineModifiersBatch(ctx, tx, modifierRows); err != nil {
				return err
			}
			if err := repo.InsertSaleDiscountsBatch(ctx, tx, discountRows); err != nil {
				return err
			}
			if _, err := repo.RecordStockMovementsBatch(ctx, tx, movements, currentQtys); err != nil {
				return err
			}

			// Voucher issues (ut-docs#1008): one vouchers row (the liability)
			// plus one 'issue' transaction row, inside the SAME transaction
			// as the sale — the sale_charges precedent (ADR-0062) for a
			// sale-level financial event that is not an article line.
			for _, v := range in.VoucherIssues {
				// ut-docs#4252: a top-up credits the EXISTING voucher
				// (fail-closed: unknown, void, single-purpose or over the
				// per-voucher ceiling refuses the whole sale) and writes
				// its own 'top_up' row — no vouchers row is created.
				if v.TopUp {
					if _, err := repo.TopUpVoucher(ctx, tx, v.VoucherID, saleID, v.Amount.Minor(), MaxVoucherIssueAmount.Minor(), in.ForceVoucherTopUps, now); err != nil {
						return err
					}
					continue
				}
				// A single-purpose voucher (ut-docs#1037) records the rate
				// it was taxed at (computeSaleTotals validated it) so the
				// day-close can band the issue at the sale's own rate; a
				// multi-purpose one carries NULL (CreateVoucher defaults
				// an empty Purpose to multi).
				var issueRate *int
				if v.Purpose == data.VoucherPurposeSingle {
					bp := v.VATRateBasisPoints
					issueRate = &bp
				}
				if err := repo.CreateVoucher(ctx, tx, data.Voucher{
					ID:                  v.VoucherID,
					HolderLabel:         v.HolderLabel,
					OriginalAmountMinor: v.Amount.Minor(),
					BalanceMinor:        v.Amount.Minor(),
					Currency:            in.Currency,
					Purpose:             v.Purpose,
					IssueVATRateBP:      issueRate,
					IssuedSaleID:        saleID,
					CreatedAt:           now,
				}); err != nil {
					return err
				}
				if err := repo.RecordVoucherTransaction(ctx, tx, data.VoucherTransaction{
					ID:          uuid.NewString(),
					VoucherID:   v.VoucherID,
					SaleID:      saleID,
					Type:        "issue",
					AmountMinor: v.Amount.Minor(),
					CreatedAt:   now,
				}); err != nil {
					return err
				}
			}

			for _, p := range in.Payments {
				if err := validateMaskedPAN(p.MaskedPAN); err != nil {
					return err
				}
				cardPresent := data.CardPresentFields{
					MaskedPAN:   p.MaskedPAN,
					AuthCode:    p.AuthCode,
					TerminalID:  p.TerminalID,
					TraceID:     p.TraceID,
					ReceiptText: p.ReceiptText,
				}
				if err := repo.InsertPayment(ctx, tx, uuid.NewString(), saleID, p.MethodID, p.Amount.Minor(), valueOrDefault(p.Currency, in.Currency), p.Reference, p.ChangeGiven.Minor(), p.TipAmount.Minor(), valueOrDefault(p.TipRecipient, TipRecipientEmployee), p.VoucherID, time.Now().UTC().Format(time.RFC3339), cardPresent); err != nil {
					return err
				}
				// Tracked voucher redemption (ut-docs#1008): debit the
				// voucher's balance (fail-closed on unknown/inactive/
				// insufficient — the whole sale rolls back) and record the
				// redemption event alongside the payments row. The goods'
				// own tax figures are untouched: only the payment method
				// differs from a cash sale. AllowVoucherOverdraft
				// (ut-docs#1053, journal replay only) forces the debit past
				// the balance check — unknown/inactive still roll back.
				if p.VoucherID != "" {
					// Idempotency against a primary-side reservation
					// (ADR-0084 Decision 2, ut-docs#1716): if a 'redemption'
					// row already exists for this exact (voucher, saleID)
					// pair, the debit was already applied on THIS database by
					// POST /api/sync/vouchers/{id}/redeem at tender time
					// (the replica reserved under the same sale id it then
					// journaled), and this is that sale's journal replay
					// arriving — skip the debit and the ledger row, keep the
					// payment row. This is exactly what closes the
					// double-debit that got the first mutating endpoint
					// reverted. On every other path (a live local tender, or
					// the primary's own direct tender) no such row can
					// pre-exist for a never-before-seen sale id, so behaviour
					// is unchanged there. Read under the sale's own
					// transaction, so the check and the debit it guards can
					// never observe different states.
					alreadyApplied, err := repo.VoucherRedemptionRecorded(ctx, tx, p.VoucherID, saleID)
					if err != nil {
						return err
					}
					if !alreadyApplied {
						// force: AllowVoucherOverdraft (sale-wide, journal
						// replay only) OR this ONE payment's own
						// VoucherPreauthorized (ut-docs#1668, cross-till
						// write-through — see its own doc comment on
						// PaymentInput). Never widen VoucherPreauthorized to
						// the whole sale: a different voucher payment in the
						// same sale whose primary call never happened (or was
						// refused) must still go through the normal, unforced
						// check right here.
						force := in.AllowVoucherOverdraft || p.VoucherPreauthorized
						if err := repo.DebitVoucherForRedemption(ctx, tx, p.VoucherID, p.Amount.Minor(), force); err != nil {
							return err
						}
						if err := repo.RecordVoucherTransaction(ctx, tx, data.VoucherTransaction{
							ID:          uuid.NewString(),
							VoucherID:   p.VoucherID,
							SaleID:      saleID,
							Type:        "redemption",
							AmountMinor: p.Amount.Minor(),
							CreatedAt:   now,
						}); err != nil {
							return err
						}
					}
				}
			}

			if in.SaleType == "return" && in.OriginalSaleID != "" {
				if err := repo.InsertSaleLink(ctx, tx, uuid.NewString(), saleID, in.OriginalSaleID, "return"); err != nil {
					return err
				}
				if in.RefundAttemptID != "" {
					if err := repo.InsertRefundAttemptTx(ctx, tx, in.OriginalSaleID, in.RefundAttemptID, saleID); err != nil {
						return err
					}
				}
			}

			// ut-docs#6653: the legs' settled rows, in this same transaction.
			// Idempotent per sale id, so the receipt-number retry that re-runs
			// the whole transaction never doubles them.
			if len(in.LegRequestIDs) > 0 {
				if err := data.NewPaymentLegJournalRepo(sqlDB).SettleLegsTx(ctx, tx, saleID, in.LegRequestIDs, in.LegReason); err != nil {
					return err
				}
			}
			if a := in.ReturnAudit; a != nil {
				if err := repo.InsertAuditElevated(ctx, tx, a.ActorID, a.BlockedActorID, "sale", receiptNo, a.Action, a.Payload, now, ""); err != nil {
					return err
				}
			}
			pluginVersions, err := repo.ListActivePluginVersions(ctx, tx)
			if err != nil {
				return err
			}
			plugins := make(map[string]string, len(pluginVersions))
			for _, p := range pluginVersions {
				plugins[p.ID] = p.Version
			}

			if err := repo.InsertAudit(ctx, tx, in.ActorID, "sale", saleID, auditAction(in.SaleType), map[string]any{
				"subtotal":      subtotal,
				"taxTotal":      taxTotal,
				"serviceCharge": serviceCharge,
				"total":         total,
				"action":        auditAction(in.SaleType),
				"reason":        in.Note,
				"offline":       in.Offline,
				"tender":        tenderType,
				"sync":          syncStatus,
				"plugins":       plugins,
				"ts":            time.Now().UTC().Format(time.RFC3339),
			}, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
				return err
			}
			if checkOnly {
				return errCheckedOnly
			}
			return nil
		})
		if err == nil {
			return saleID, nil
		}
		if errors.Is(err, errReceiptConflictRetry) {
			// The rolled-back transaction took the counter bump with it, so
			// re-seed the stored counter from the full scan (ut-docs#6663).
			if rerr := repo.ReseedReceiptCounter(ctx); rerr != nil {
				return "", rerr
			}
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("insert sale: unable to allocate receipt number")
}

// validateVoucherID applies the one shared identifier rule for every surface
// a voucher id enters through (issue input, a payment's redemption id — and
// mirroring GET /api/vouchers/{id}'s own bound): at most 64 characters, no
// control characters.
func validateVoucherID(id string) error {
	if len(id) > 64 {
		return errors.New("voucher id must be at most 64 characters")
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return errors.New("voucher id contains control characters")
		}
	}
	return nil
}

// ErrSaleStatusTransition is returned when a status change isn't allowed
// from the sale's current status (ut-docs#3368).
var ErrSaleStatusTransition = errors.New("sale status transition not allowed")

// ErrVoidVoucherSaleOnAdditionalTill is returned when an additional till is
// asked to void a sale that issued or topped up a gift voucher (ut-docs#5133).
// Nothing is changed.
var ErrVoidVoucherSaleOnAdditionalTill = errors.New("void of a voucher sale refused on an additional till")

// saleStatusTransitionAllowed is the one rule for POST /api/pos/sale/status
// (ut-docs#3368, UK electronic sales suppression rules — Finance Act 2022
// Sch 14). A sale still being rung up (open/parked) may move between
// open/parked or be voided. A completed sale may only be voided — audited,
// cascaded to its issued vouchers and counted as a cancellation — never sent
// back to open/parked, which would drop it out of every report and Z total
// that filters on status = 'completed'. "refunded" is never a valid target:
// a real refund inserts a sale_type='return' sale (refund_page.go), and a
// sale marked refunded is counted by no report, so setting it would hide the
// sale too. "completed" is never a valid target either: only tender
// completes a sale (payments, fiscal signing, receipt). voided — and any
// refunded row from older data — is terminal; an unknown current status
// fails closed.
func saleStatusTransitionAllowed(from, to string) bool {
	switch from {
	case "open", "parked":
		return to == "open" || to == "parked" || to == "voided"
	case "completed":
		return to == "voided"
	default:
		return false
	}
}

// SaleStatusTransitionAllowed reports whether a sale may move from -> to; the
// status handler asks it before a manager approval is prompted or spent, so
// an impossible move answers 409 without touching a PIN or a token.
func SaleStatusTransitionAllowed(from, to string) bool {
	return saleStatusTransitionAllowed(from, to)
}

// UpdateSaleStatusFrom updates sale.status and writes audit_log. Status expected:
// open|parked|voided|refunded|completed, and the move must be allowed from the
// sale's current status (saleStatusTransitionAllowed) — otherwise
// ErrSaleStatusTransition, with nothing changed and no audit row.
//
// Voiding a sale that ISSUED vouchers cascades to them (ut-docs#1008 review,
// blocker F2): each still-untouched voucher (balance == original_amount) is
// voided in the same transaction, so a voided sale can never leave behind a
// live, spendable voucher the till has no record of selling. If any of the
// sale's vouchers has already been (partly) redeemed elsewhere, the whole
// void FAILS with data.ErrVoucherRedeemedCannotVoid — fail-closed: what an
// already-spent voucher means for its voided issuing sale is a human
// decision, not semantics this code invents.
//
// blockedActorID is set only for a change a manager approved by PIN: actorID
// is then the approver and blockedActorID the session operator who was
// refused (audit_log.blocked_actor_id). "" is a plain, unelevated change.
//
// additionalTill says this till syncs to a main till. An additional
// till refuses to void a sale that issued or topped up a gift voucher with
// ErrVoidVoucherSaleOnAdditionalTill, writing nothing (ut-docs#5133): the
// voucher's value reached the main till through the sales journal, which
// never learns of a local void, so reversing it only here would leave the
// customer spendable value after getting their money back. The additional
// till cannot tell whether the sale was already pushed (push cursor, settle
// window, lost 200), so it refuses every such sale. Main/single till
// behaviour is unchanged. additionalTill is the till's current role, not
// where the sale was made: a till whose sync.primary_url were cleared would
// void its old voucher sales again (no code clears it today).
//
// expectedFrom is the status the caller's gate saw (ut-docs#7140): when it is
// not "" and the in-tx status differs → ErrSaleStatusTransition, nothing
// written. A manager approval is bound to that status, so it cannot be spent
// on a sale that changed since the prompt. "" skips the check.
func UpdateSaleStatusFrom(ctx context.Context, sqlDB *sql.DB, saleID, expectedFrom, status, actorID, blockedActorID, reason string, additionalTill bool) error {
	if saleID == "" {
		return errors.New("saleID required")
	}
	if status == "" {
		return errors.New("status required")
	}
	// refunded/completed are known values kept here only so a request for
	// them reaches saleStatusTransitionAllowed and gets the localized 409.
	switch status {
	case "open", "parked", "voided", "refunded", "completed":
	default:
		return fmt.Errorf("invalid status: %s", status)
	}
	repo := data.NewPOSRepo(sqlDB)
	err := db.WithTx(ctx, sqlDB, func(tx *sql.Tx) error {
		from, err := repo.SaleStatus(ctx, tx, saleID)
		if err != nil {
			return err
		}
		if expectedFrom != "" && from != expectedFrom {
			return fmt.Errorf("%w: %s changed to %s", ErrSaleStatusTransition, expectedFrom, from)
		}
		if !saleStatusTransitionAllowed(from, status) {
			return fmt.Errorf("%w: %s -> %s", ErrSaleStatusTransition, from, status)
		}
		if status == "voided" && additionalTill {
			has, err := repo.SaleHasVoucherIssueOrTopUp(ctx, tx, saleID)
			if err != nil {
				return err
			}
			if has {
				return ErrVoidVoucherSaleOnAdditionalTill
			}
		}
		if err := repo.UpdateSaleStatus(ctx, tx, saleID, from, status); err != nil {
			if errors.Is(err, data.ErrSaleStatusChanged) {
				return fmt.Errorf("%w: %v", ErrSaleStatusTransition, err)
			}
			return err
		}
		if status == "voided" {
			if err := repo.VoidVouchersIssuedInSale(ctx, tx, saleID); err != nil {
				return err
			}
		}
		now := time.Now().UTC().Format(time.RFC3339)
		payload := map[string]any{
			"reason":   reason,
			"status":   status,
			"from":     from,
			"ts":       now,
			"subtotal": 0,
			"taxTotal": 0,
			"total":    0,
		}
		if blockedActorID != "" {
			return repo.InsertAuditElevated(ctx, tx, actorID, blockedActorID, "sale", saleID, status, payload, now, "")
		}
		return repo.InsertAudit(ctx, tx, actorID, "sale", saleID, status, payload, now, "")
	})
	return err
}

func validateLine(l SaleLineInput) error {
	if l.ItemID == "" && l.VariantID == "" {
		return errors.New("line requires item_id or variant_id")
	}
	if l.ItemID != "" && l.VariantID != "" {
		return errors.New("line cannot have both item_id and variant_id")
	}
	if l.Qty <= 0 {
		return errors.New("quantity must be > 0")
	}
	if l.UnitPrice < 0 {
		return errors.New("unit price must be >= 0")
	}
	if l.LocationID == "" {
		return errors.New("location_id is required")
	}
	return nil
}

func valueOrDefault(val, def string) string {
	if val != "" {
		return val
	}
	return def
}

func auditAction(saleType string) string {
	if saleType == "return" {
		return "refund"
	}
	return "complete"
}

type PaymentFailure struct {
	SaleID   string
	ActorID  string
	Reason   string
	Payments []PaymentInput
	Lines    []SaleLineInput
	Total    int64
	Currency string
}

// RecordPaymentFailure logs a recoverable payment failure attempt for later retry/audit.
func RecordPaymentFailure(ctx context.Context, sqlDB *sql.DB, failure PaymentFailure) (string, error) {
	repo := data.NewPOSRepo(sqlDB)
	return repo.RecordPaymentFailure(ctx, data.PaymentFailure{
		SaleID:   failure.SaleID,
		ActorID:  failure.ActorID,
		Reason:   failure.Reason,
		Payments: toAnySlice(failure.Payments),
		Lines:    toAnySlice(failure.Lines),
		Total:    failure.Total,
		Currency: failure.Currency,
	})
}

func toAnySlice[T any](in []T) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

// SaleTaxTotal is the tax CompleteSale would record for in, computed by the
// same computeSaleTotals (ut-docs#7592): the tender handler uses it to refuse a
// 0.00 sale that would still carry tax.
func SaleTaxTotal(in SaleInput) (money.Money, error) {
	_, tax, _, _, _, err := computeSaleTotals(in)
	return tax, err
}
