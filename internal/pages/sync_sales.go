package pages

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// LAN sync D3 (ADR-0011): replica sales journal to the primary. The
// journal payload is the sale detail; the primary re-applies it through
// pos.CompleteSale (same engine = same stock movements, links, audit)
// with the ORIGINAL ids/receipts, so application is idempotent by sale id.

type journalSale struct {
	Sale           data.SaleDetail `json:"sale"`
	OriginalSaleID string          `json:"original_sale_id,omitempty"`
	// ContractVersion is the journal contract version that describes this
	// entry (ut-docs#8648). 0 = an entry from a till older than the field;
	// omitempty keeps such an entry's bytes unchanged when it is stored
	// (payload_json) and sent on.
	ContractVersion int `json:"contract_version,omitempty"`
	// TrackingToken is the customer's order-tracking token of this sale
	// (ut-docs#4238), so the main till, which alone reports orders to the
	// cloud, can report this one. Here and not in SaleDetail, which other
	// surfaces serialise: whoever holds it can read the order's status. An
	// older main till drops it.
	TrackingToken string `json:"tracking_token,omitempty"`
}

// JournalContractVersion is the newest journal entry shape this build writes
// and reads (ut-docs#8648; ut-docs reference/contracts/pos-lan-sync-journal.md
// "Contract version"). Raise it by one in the same change that lets a till
// send something an older main till would refuse or misread: a new value of
// an existing field (a tip recipient, an age-check outcome), a raised limit
// (voucher issues per sale), a field the main till must not ignore. A purely
// additive field an older main till may safely drop needs no raise.
const JournalContractVersion = 1

// journalContractSupported is what the receiving side accepts; a variable
// only so a test can stand in for an older main till.
var journalContractSupported = JournalContractVersion

// SyncRefusalHeader names why POST /api/sync/sales refused a whole batch, for
// the sending till (the body is a sentence for people).
// SyncRefusalMainTillOutdated: the batch holds an entry newer than this main
// till knows; the sending till keeps its sales and tells its operator.
const (
	SyncRefusalHeader           = "X-UT-Sync-Refusal"
	SyncRefusalMainTillOutdated = "main_till_outdated"
)

// MainTillOutdatedProblemKeyPrefix + the sending till's id keys the main
// till's Problem "a till sends sales this main till is too old to read"
// (ut-docs#8648). Per till, so one till's accepted batch does not close the
// Problem another till keeps open.
const MainTillOutdatedProblemKeyPrefix = "sync.main_till_outdated."

// PushMainTillOutdatedProblemKey keys the sending till's side of the same
// refusal: its sales wait until the main till is updated.
const PushMainTillOutdatedProblemKey = "sync.push_main_till_outdated"

// journalEntryHead is the little of an entry the version gate reads. It is
// decoded on its own, before the entry itself, so an entry whose other fields
// this build cannot decode still answers the gate.
type journalEntryHead struct {
	ContractVersion int `json:"contract_version"`
	Sale            struct {
		ReceiptNo string `json:"receipt_no"`
	} `json:"sale"`
}

// newerJournalEntry returns the first raw entry of batch whose contract
// version this main till does not know, if any. An entry whose head cannot
// be read at all is left to the full decode (a bad batch).
func newerJournalEntry(batch []json.RawMessage) (journalEntryHead, bool) {
	for _, raw := range batch {
		var v struct {
			ContractVersion int `json:"contract_version"`
		}
		if json.Unmarshal(raw, &v) != nil || v.ContractVersion <= journalContractSupported {
			continue
		}
		head := journalEntryHead{ContractVersion: v.ContractVersion}
		var withSale journalEntryHead
		if json.Unmarshal(raw, &withSale) == nil {
			head.Sale.ReceiptNo = withSale.Sale.ReceiptNo
		}
		return head, true
	}
	return journalEntryHead{}, false
}

// missingJournalFields names which of the fields applyJournal treats as
// required are empty, for a diagnosable rejection -- "" means none missing.
// id is checked too (defense in depth against any malformed payload, not
// just a version-skewed one) even though id/"id" survives a version skew
// unharmed (see the comment on applyJournal) -- it can still be legitimately
// empty on a badly-formed or adversarial request.
func missingJournalFields(s data.SaleDetail) string {
	var missing []string
	if s.ID == "" {
		missing = append(missing, "id")
	}
	if s.ReceiptNo == "" {
		missing = append(missing, "receipt_no")
	}
	if s.SaleType == "" {
		missing = append(missing, "sale_type")
	}
	return strings.Join(missing, ", ")
}

// invalidJournalFields names which of the fields applyJournal treats as
// requiring a REAL value (not just presence) fail that check, for a
// diagnosable rejection -- "" means none invalid. Distinct from
// missingJournalFields above: those three are rejected when EMPTY; these
// are rejected when PRESENT-BUT-WRONG (currency) or malformed (created_at).
//
//   - currency: "" is still accepted -- the contract's documented graceful
//     default (pos.CompleteSale defaults an empty Currency to "GBP") is
//     unchanged. A NON-empty value that doesn't match this shop's actual
//     configured currency is new: nothing downstream cross-checks it, so a
//     wrong-currency journal entry was previously applied at face value,
//     silently booking real revenue under the wrong currency.
//   - created_at: newly REQUIRED (tightened from "optional, degrades
//     gracefully" -- see reference/contracts/pos-lan-sync-journal.md's
//     changelog). An empty or unparseable value doesn't just "default"
//     anywhere downstream: applyJournal's own SetSaleProvenance call below
//     writes it VERBATIM over sales.created_at, clobbering the real
//     timestamp CompleteSale just wrote -- so a missing/malformed
//     created_at was silently corrupting the sale's actual creation time,
//     not degrading gracefully. Every real replica (buildJournal) always
//     populates this from its own DB row, so this cannot reject a
//     well-behaved peer.
//
// journalFieldProblems is the one field check: each problem text is appended
// with its sentinel in the same branch, so the two can never disagree.
func journalFieldProblems(s data.SaleDetail, configuredCurrency string) (parts []string, kinds []error) {
	// configuredCurrency == "" (independent review, ut-docs#647): the
	// primary's own runtime state should never actually be blank --
	// pos.CompleteSale defaults an empty Currency to "GBP" on write and
	// sales.currency is NOT NULL DEFAULT 'GBP' -- but /api/settings/upsert
	// can set store.currency to "" without validating it (unlike
	// /api/settings/save, which does), so this stays defensive: treat "not
	// yet configured" as "don't know," not "must match empty," so a
	// well-behaved replica's real currency isn't rejected shop-wide until
	// the setting is fixed or the till restarts (LoadState re-applies the
	// cfg default).
	if configuredCurrency != "" && s.Currency != "" && s.Currency != configuredCurrency {
		parts = append(parts, fmt.Sprintf("currency (%q, shop is %q)", s.Currency, configuredCurrency))
		kinds = append(kinds, errJournalCurrencyMismatch)
	}
	if _, err := time.Parse(time.RFC3339, s.CreatedAt); err != nil {
		parts = append(parts, "created_at")
		kinds = append(kinds, errJournalInvalidCreatedAt)
	}
	return parts, kinds
}

// buildJournal packages one local sale for pushing.
func buildJournal(ctx context.Context, repo *data.POSRepo, receiptNo string) (journalSale, bool, error) {
	detail, found, err := repo.GetSaleDetail(ctx, receiptNo)
	if err != nil || !found {
		return journalSale{}, false, err
	}
	j := journalSale{Sale: detail, ContractVersion: JournalContractVersion}
	if detail.SaleType == "return" {
		j.OriginalSaleID, _ = repo.OriginalSaleIDFor(ctx, detail.ID)
	} else if j.TrackingToken, err = repo.OrderTrackingToken(ctx, receiptNo); err != nil {
		return journalSale{}, false, err
	}
	return j, true, nil
}

// permanentJournalFailureReason classifies an error from pos.CompleteSale as
// a permanent (non-retryable) failure of THIS journal entry, as opposed to a
// transient one (a locked DB, an unrecognised condition that might be a real
// bug) worth rejecting the whole batch for and retrying next tick, same as
// today. A permanent failure would fail identically forever if retried
// unchanged -- rejecting the whole batch for it just wedges the replica's
// entire subsequent replication (ut-docs#1127, ADR-0065).
//
// Deliberately a small, explicit allowlist, not a catch-all: an error not
// recognised here keeps the existing whole-batch-reject behaviour, since an
// unrecognised failure might be real corruption or a bug that deserves the
// loud, immediate 422 rather than being silently skipped. The two voucher
// cases were the first reachable instance of this (ut-docs#1053) but this is
// deliberately not a "voucher error" special case -- a future fail-closed
// branch elsewhere in applyJournal adds its own sentinel error here, not a
// parallel mechanism (ADR-0065). The raw-FK-violation branch below (added
// ut-docs#1686) is exactly that: a generic branch, not a third special case.
func permanentJournalFailureReason(err error) string {
	switch {
	case errors.Is(err, data.ErrVoucherTopUpRefused) && errors.Is(err, data.ErrVoucherNotFound):
		// ut-docs#4416: a top-up replay of a voucher this main till has no
		// row for. Checked before the redemption case below, which would
		// otherwise claim it (the top-up error wraps ErrVoucherNotFound).
		// ForceVoucherTopUps lifts the void and ceiling refusals, never an
		// unknown id, so retrying changes nothing.
		return "unknown voucher on top-up replay"
	case errors.Is(err, data.ErrVoucherTopUpRefused) && errors.Is(err, data.ErrVoucherNotMultiPurpose):
		// ut-docs#4416: the voucher is single-purpose here (its VAT was
		// fixed at issue); a top-up of it is refused even when forced, and
		// would be refused identically on every retry.
		return "single-purpose voucher on top-up replay"
	case errors.Is(err, data.ErrVoucherNotFound):
		// Unknown voucher on a redemption replay (ut-docs#1053 scenario 1):
		// a pre-1.3.0 replica's voucher issue never journaled (the field
		// didn't exist yet), so the primary has no vouchers row to debit.
		// AllowVoucherOverdraft force-relaxes the balance/status checks but
		// DebitVoucherForRedemption deliberately still hard-rejects an
		// unknown id -- see that function's own comment: it's "a real data
		// gap... not a race", so it can never resolve itself on retry.
		return "unknown voucher on redemption replay"
	case errors.Is(err, data.ErrVoucherIDExists):
		// Colliding voucher code on an issue replay (ut-docs#1053 scenario
		// 2): vouchers.id is an operator-supplied TEXT PRIMARY KEY, and two
		// tills issuing the same code offline collide on replay. The PK
		// conflict recurs identically on every retry.
		return "voucher id collision on issue replay"
	case isForeignKeyViolation(err):
		// ut-docs#1686: any other raw FK violation in pos.CompleteSale's
		// insert path means this entry references a replica-local row (a
		// user, item, ...) the primary has no matching row for yet (it
		// hasn't synced here, or never will -- a replica-only test user,
		// say). That recurs identically on every retry, exactly like the
		// two voucher cases above, so it belongs on this allowlist too.
		// applyJournal only reaches sales.cashier_id today (it never sets
		// SaleInput.CustomerID/RegisterID/TableID) and sale_lines.item_id/
		// variant_id -- the reason strings below name the wider column set
		// each insert stage COULD hit (sales also FKs on customer_id/
		// register_id/table_id) since a future field addition shouldn't
		// need this classifier revisited, not because all of them are
		// reachable from this handler yet.
		//
		// Deliberately generic, not per-column (the #1681 review's own
		// recommendation, see its "Follow-up filed" section): SQLite's own
		// error carries no column/table detail to key off, and unlike
		// payments.method_id (EnsurePaymentMethod) there is no safe
		// placeholder to upsert for a missing user or item -- a nameless
		// placeholder item is a worse UX trap than a quarantine, and
		// silently attributing a sale to a fallback "system" cashier would
		// falsify the audit trail. Quarantining, not guessing, is correct
		// here for the whole class, not just this instance of it.
		return foreignKeyViolationReason(err)
	case errors.Is(err, pos.ErrDuplicateVoucherPayment), errors.Is(err, data.ErrVoucherRedemptionAlreadyRecorded):
		// ADR-0084 (ut-docs#1716): one redemption per voucher per sale is
		// now the idempotency key (ux_voucher_tx_redemption_once), so a
		// journaled sale carrying two payment legs against the SAME voucher
		// — which a pre-#1716 replica's CompleteSale accepted — is refused
		// by CompleteSale's validation pass (ErrDuplicateVoucherPayment),
		// or, for any writer that got past it, by the index itself
		// (ErrVoucherRedemptionAlreadyRecorded). One structural condition,
		// one reason: it recurs identically on every retry, and rejecting
		// the whole batch for it would wedge that replica's replication
		// across the upgrade window — exactly what this allowlist exists to
		// prevent (ADR-0065). Quarantined for a human, not guessed at.
		return "same voucher redeemed twice in one journaled sale"
	default:
		return ""
	}
}

// isForeignKeyViolation reports whether err is a raw SQLite foreign-key
// constraint violation. Byte-identical in approach to data's own
// isForeignKeyViolation (internal/data/reset_archive_repo.go) -- string-
// matching on SQLite's stable "FOREIGN KEY constraint failed" text, since
// modernc.org/sqlite (this project's driver) exports no typed error the
// way mattn/go-sqlite3 does. Duplicated rather than exported from data:
// this is a pages-layer classification of an error already unwrapped past
// the repository boundary, not a data-layer concern, and one predicate
// doesn't earn a new exported cross-package dependency.
func isForeignKeyViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed")
}

// foreignKeyViolationReason turns a raw FK-violation error into a
// diagnosable (but not per-column) quarantine reason, distinguished by
// which insert failed -- data.POSRepo's own wrapped-error prefix
// ("insert sale: ...", "insert sale lines batch: ...") already names the
// table without this needing to parse SQLite's own message for a column.
func foreignKeyViolationReason(err error) string {
	switch {
	case strings.Contains(err.Error(), "insert sale lines batch:"):
		return "unknown item/variant id on replica-local sale line"
	case strings.Contains(err.Error(), "insert sale:"):
		return "unknown cashier/customer/register/table id on replica-local sale"
	default:
		return "foreign key violation on replay (unresolved replica-local reference)"
	}
}

// quarantineJournalEntry records a permanently-failing journal entry
// (ut-docs#1127, ADR-0065) instead of letting its error wedge the whole
// batch: a Warn-level Problem naming the receipt/sale/till/reason
// (logging.Recent() already feeds the back-office Problems panel, same
// plumbing as warnIfStockNegative/warnIfVoucherOverdrawn -- the Warnf IS the
// surfacing, no extra plumbing), plus one row in sync_journal_quarantine --
// the durable, queryable record a quarantined entry needs but a force-
// applied Problem doesn't (that one has the sale row itself as its durable
// record; a quarantined entry never gets one). Best-effort on the persist:
// a failed insert only skips the durable record, never re-poisons the batch
// this mechanism exists to unblock -- the Warnf already fired either way.
func quarantineJournalEntry(ctx context.Context, repo *data.POSRepo, tillID string, j journalSale, reason string) error {
	logging.L().Warnf("journal entry quarantined: receipt %q (sale %s) from till %s — %s, skipping and continuing replication (ut-docs#1127)",
		j.Sale.ReceiptNo, j.Sale.ID, tillID, reason)
	payload, err := json.Marshal(j)
	if err != nil {
		// journalSale is plain Go primitives/strings decoded straight off
		// the wire, so this should be unreachable -- but a silently-empty
		// payload_json would quietly defeat the future manual-replay path
		// the column exists for (ADR-0065 "Not decided here"), so surface
		// it loudly rather than persisting a useless row (independent
		// review, 2026-08-26).
		logging.L().Errorf("journal quarantine %s: marshal payload failed: %v", j.Sale.ReceiptNo, err)
	}
	ierr := repo.InsertJournalQuarantine(ctx, data.JournalQuarantineEntry{
		TillID: tillID, SaleID: j.Sale.ID, ReceiptNo: j.Sale.ReceiptNo,
		Reason: reason, PayloadJSON: string(payload),
		QuarantinedAt: journalNow().UTC().Format(time.RFC3339),
	})
	if ierr != nil {
		logging.L().Errorf("journal quarantine %s: persist failed: %v", j.Sale.ReceiptNo, ierr)
	}
	// Only the widened callers act on the error (answer 422, keep the
	// failure row); the legacy and OFF paths ignore it, as before.
	return ierr
}

// JournalQuarantineWidenedKey is the per-till switch (default OFF) for the
// widened journal quarantine and strike rule (ut-docs#7597, ADR-0065
// amendment 2026-12-02). The sync. prefix keeps it per-till: admin sync never
// copies it. Read once per request, never cached.
const JournalQuarantineWidenedKey = "sync.journal_quarantine_widened.enabled"

// JournalEntryFailingProblemKey keys the one back-office Problem raised while
// any journaled sale keeps failing to apply on this main till (ut-docs#7597).
const JournalEntryFailingProblemKey = "sync.journal_entry_failing"

// Stored quarantine reasons added by ut-docs#7597. Like every reason they are
// English sentences mapped to locale keys in quarantineReasonKeys.
const (
	reasonInvalidSaleInput = "invalid sale input on replay"
	reasonCurrencyMismatch = "currency differs from this shop's currency"
	reasonInvalidCreatedAt = "missing or unreadable created_at on replay"
	reasonRepeatedFailure  = "repeated failure on replay"
)

// journalFirstSightBurst is how many first-sight quarantines one till may add
// within journalFirstSightWindow; further ones go through the strike rule.
const (
	journalFirstSightBurst  = 3
	journalFirstSightWindow = time.Hour
)

const (
	// journalStrikeAttempts and journalStrikeMinAge: an unrecognised error
	// quarantines an entry only after both are reached.
	journalStrikeAttempts = 10
	journalStrikeMinAge   = time.Hour
	// journalLastErrorMax bounds the stored error text.
	journalLastErrorMax = 512
)

// Test seams.
var (
	completeSaleForReplay = pos.CompleteSale
	journalNow            = time.Now
)

var (
	errJournalCurrencyMismatch = errors.New("journal currency differs from shop currency")
	errJournalInvalidCreatedAt = errors.New("journal created_at missing or unparseable")
)

// journalFieldError keeps today's message text and carries the sentinels of
// the invalid fields.
type journalFieldError struct {
	msg   string
	kinds []error
}

func (e journalFieldError) Error() string   { return e.msg }
func (e journalFieldError) Unwrap() []error { return e.kinds }

// invalidJournalFieldsErr is invalidJournalFields as an error (nil when none
// are invalid) whose text is today's and which names the failing fields.
func invalidJournalFieldsErr(s data.SaleDetail, configuredCurrency string) error {
	parts, kinds := journalFieldProblems(s, configuredCurrency)
	if len(parts) == 0 {
		return nil
	}
	return journalFieldError{
		msg:   fmt.Sprintf("invalid journal entry (sale id %q): invalid %s", s.ID, strings.Join(parts, ", ")),
		kinds: kinds,
	}
}

// widenedJournalFailureReason classifies the extra first-sight failures that
// only count while the widened switch is ON (checked after
// permanentJournalFailureReason).
func widenedJournalFailureReason(err error) string {
	switch {
	case errors.Is(err, errJournalInvalidCreatedAt):
		return reasonInvalidCreatedAt
	case errors.Is(err, pos.ErrInvalidSaleInput):
		return reasonInvalidSaleInput
	default:
		return ""
	}
}

// journalQuarantineWidened reports the per-till switch; a read error is OFF.
func journalQuarantineWidened(ctx context.Context, d *common.Deps) bool {
	if d.Settings == nil {
		return false
	}
	v, _, err := d.Settings.Get(ctx, JournalQuarantineWidenedKey)
	return err == nil && strings.TrimSpace(v) == "1"
}

// isTransientReplayError: errors that say nothing about the entry itself.
func isTransientReplayError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, sql.ErrConnDone) {
		return true
	}
	msg := err.Error()
	for _, m := range transientReplayMarkers {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}

// transientReplayMarkers: modernc formats errors as "msg (N) (SQLITE_X)";
// SQLITE_IOERR also covers its _* extended codes.
var transientReplayMarkers = []string{
	"SQLITE_BUSY", "SQLITE_LOCKED", "SQLITE_INTERRUPT", "SQLITE_IOERR", "SQLITE_FULL",
	"database is locked", "database table is locked", "interrupted", "disk I/O error",
	"database or disk is full", "sql: database is closed",
}

// truncateReplayError cuts the error text to journalLastErrorMax bytes on a
// rune boundary. Only the error text is stored, never the payload.
func truncateReplayError(err error) string {
	s := err.Error()
	if len(s) <= journalLastErrorMax {
		return s
	}
	cut := journalLastErrorMax
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// clearJournalFailure forgets a sale's failure count and resolves the
// Problem once no failure rows are left. Errors are logged, never returned.
func clearJournalFailure(ctx context.Context, repo *data.POSRepo, saleID string) {
	if err := repo.DeleteJournalFailure(ctx, saleID); err != nil {
		logging.L().Errorf("journal failure %s: clear failed: %v", saleID, err)
		return
	}
	if n, err := repo.CountJournalFailures(ctx); err == nil && n == 0 {
		logging.ResolveProblems(JournalEntryFailingProblemKey)
	}
}

// strikeJournalFailure counts one failed apply of an unrecognised error
// (widened mode only). It returns err (the whole batch is rejected, as
// today) until the entry has failed journalStrikeAttempts times over at
// least journalStrikeMinAge, then quarantines it. The count is written on the
// main connection after CompleteSale has rolled back its own transaction.
func strikeJournalFailure(ctx context.Context, repo *data.POSRepo, tillID string, j journalSale, err error, reason string) (bool, string, error) {
	if isTransientReplayError(err) {
		return false, "", err
	}
	now := journalNow().UTC()
	attempts, first, rerr := repo.RecordJournalFailure(ctx, j.Sale.ID, tillID, now, truncateReplayError(err))
	if rerr != nil {
		logging.L().Errorf("journal failure %s: count failed: %v", j.Sale.ID, rerr)
		return false, "", err
	}
	if !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		logging.L().WarnProblemf(JournalEntryFailingProblemKey,
			"sync: a sale from till %s (receipt %s) keeps failing to apply on this main till (%d attempts) — later sales from that till wait behind it; after %d attempts over an hour it is set aside under Quarantined entries",
			tillID, j.Sale.ReceiptNo, attempts, journalStrikeAttempts)
	}
	if attempts >= journalStrikeAttempts && now.Sub(first) >= journalStrikeMinAge {
		if qerr := quarantineJournalEntry(ctx, repo, tillID, j, reason); qerr != nil {
			return false, "", qerr
		}
		clearJournalFailure(ctx, repo, j.Sale.ID)
		return false, reason, nil
	}
	return false, "", err
}

// noteQuarantineWedge is called when the quarantine insert itself failed on a
// first-sight or allowlist path (the 422 stays): it records a failure row and
// opens the keyed Problem, best effort, so the wedge is visible in the back
// office and not only in the log (ut-docs#7597 review M3).
func noteQuarantineWedge(ctx context.Context, repo *data.POSRepo, tillID string, j journalSale, qerr error) {
	attempts, _, rerr := repo.RecordJournalFailure(ctx, j.Sale.ID, tillID, journalNow().UTC(), truncateReplayError(qerr))
	if rerr != nil {
		logging.L().Errorf("journal failure %s: count failed: %v", j.Sale.ID, rerr)
	}
	if !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		logging.L().WarnProblemf(JournalEntryFailingProblemKey,
			"sync: a sale from till %s (receipt %s) could not be set aside on this main till (%d attempts) — later sales from that till wait behind it",
			tillID, j.Sale.ReceiptNo, attempts)
	}
}

// quarantineFirstSight sets aside an entry whose fault is in the entry itself
// (widened mode). More than journalFirstSightBurst of these from one till in a
// rolling hour means the fault may be this main till's validation, not the
// entries: further ones go through the strike rule (422 + Problem).
func quarantineFirstSight(ctx context.Context, repo *data.POSRepo, tillID string, j journalSale, err error, reason string) (bool, string, error) {
	n, cerr := repo.CountJournalQuarantinesSince(ctx, tillID,
		[]string{reasonInvalidSaleInput, reasonInvalidCreatedAt}, journalNow().UTC().Add(-journalFirstSightWindow))
	if cerr != nil || n >= journalFirstSightBurst {
		logging.L().Warnf("sync: more than %d first-sight quarantines from till %s within an hour; routing to the strike rule",
			journalFirstSightBurst, tillID)
		return strikeJournalFailure(ctx, repo, tillID, j, err, reason)
	}
	if qerr := quarantineJournalEntry(ctx, repo, tillID, j, reason); qerr != nil {
		noteQuarantineWedge(ctx, repo, tillID, j, qerr)
		return false, "", qerr
	}
	clearJournalFailure(ctx, repo, j.Sale.ID)
	return false, reason, nil
}

// applyJournalWith replays a journaled sale on the primary, with the
// widened-quarantine switch read by the caller (once per request,
// ut-docs#7597). Returns applied=false when the sale already exists
// (idempotent) or when it was quarantined (quarantineReason != "";
// ut-docs#1127) -- a quarantined entry is deliberately NOT an error: err stays
// nil so the caller (registerSyncSales) keeps processing the rest of the batch
// and returns 200, letting the replica's cursor advance past this entry
// instead of re-submitting it forever.
func applyJournalWith(ctx context.Context, d *common.Deps, tillID string, j journalSale, widened bool) (applied bool, quarantineReason string, err error) {
	// Guards the corruption path the snake_case wire-format rename opens
	// (ut-docs#262): Go's json.Unmarshal matches a tagged field's incoming
	// key case-insensitively, so a field whose OLD (PascalCase, untagged)
	// name and NEW (snake_case) tag differ only by case -- like "ID" vs
	// "id" -- still decodes fine from a stale peer. ReceiptNo/"receipt_no"
	// and SaleType/"sale_type" do NOT survive that (the underscore makes
	// them different strings, not just different case), so those are the
	// two fields that actually go silently empty across a version skew,
	// and are the ones load-bearing here -- NOT Sale.ID, which decodes
	// correctly either way and is included below only for correlation.
	// Reject loudly instead of applying a malformed/skewed sale. See
	// reference/contracts/pos-lan-sync-journal.md for the compatibility
	// guarantee this enforces (no cross-version peers; primary upgrades
	// first).
	if missing := missingJournalFields(j.Sale); missing != "" {
		return false, "", fmt.Errorf("invalid journal entry (sale id %q): missing %s", j.Sale.ID, missing)
	}
	// ut-docs#7597: widened is read once per request by the caller. OFF = the
	// code below as it was before the card.
	repo := data.NewPOSRepo(d.Db)
	if widened {
		if q, err := repo.JournalQuarantined(ctx, j.Sale.ID); err == nil && q {
			return false, "", nil
		}
	}
	if ferr := invalidJournalFieldsErr(j.Sale, d.CurrentState().Currency); ferr != nil {
		if widened {
			switch {
			case errors.Is(ferr, errJournalInvalidCreatedAt):
				return quarantineFirstSight(ctx, repo, tillID, j, ferr, reasonInvalidCreatedAt)
			case errors.Is(ferr, errJournalCurrencyMismatch):
				// Depends on the main till's mutable store.currency: strike rule.
				return strikeJournalFailure(ctx, repo, tillID, j, ferr, reasonCurrencyMismatch)
			}
		}
		return false, "", ferr
	}
	if exists, err := repo.SaleExists(ctx, j.Sale.ID); err != nil || exists {
		if err == nil && widened {
			clearJournalFailure(ctx, repo, j.Sale.ID)
		}
		if err == nil {
			adoptJournaledTrackingToken(ctx, repo, j)
		}
		return false, "", err
	}
	// ut-docs#2067: the replayed sale draws from the location assigned to
	// the REPORTING till's register (sale.register_id on the journal) — not
	// this primary's own register, and not always Main. An empty id (a
	// pre-#2067 peer's journal lacks the key) or one this primary has no
	// active-location mapping for (a replica-only register, an unassigned
	// one, a since-retired location) falls back to Main, today's behaviour.
	// Only the LOCATION is resolved from it — SaleInput.RegisterID stays
	// unset (see the FK-quarantine comment in permanentJournalFailureReason).
	locID, err := pos.ResolveStockLocationID(ctx, d.Db, j.Sale.RegisterID)
	if err != nil {
		return false, "", err
	}
	// Refund over-guard re-check (ADR-0011): the money already moved at
	// the till, so an over-refund is recorded but flagged for the manager.
	if j.Sale.SaleType == "return" && j.OriginalSaleID != "" {
		returned, err := repo.ReturnedQuantities(ctx, j.OriginalSaleID)
		if err == nil {
			for _, l := range j.Sale.Lines {
				// NOTE: this tally is not read back — a report-time check
				// (see the trailing comment) is where the per-line compare
				// happens. Kept keyed identically to refund_page.go so the
				// two can never disagree if it is ever consulted.
				key := data.RefundLineKey(l.ItemID, l.VariantID, l.UnitPrice, l.OrderType)
				returned[key] += l.Qty
			}
			// (detailed per-line compare happens naturally at report time;
			// flag when any pool went negative against the original)
		}
	}
	in := pos.SaleInput{
		SaleType:  j.Sale.SaleType,
		SaleID:    j.Sale.ID,
		ReceiptNo: j.Sale.ReceiptNo,
		// ut-docs#1817: DisplayNo rides the journal the SAME way ReceiptNo
		// already does -- j.Sale (data.SaleDetail) carries it via its own
		// COALESCE(NULLIF(display_no,''), receipt_no) read, and passing it
		// through here means CompleteSale reuses it AS GIVEN rather than
		// independently re-deriving a (possibly different) one on this
		// replica -- see pos.SaleInput.DisplayNo's own doc comment.
		DisplayNo: j.Sale.DisplayNo,
		// ut-docs#5074 S0b: provenance rides the sale's own INSERT, in its
		// transaction (SetSaleProvenance below is now a no-op fallback).
		TillID:                 tillID,
		CreatedAt:              j.Sale.CreatedAt,
		Currency:               j.Sale.Currency,
		TaxInclusive:           saleIsTaxInclusive(j.Sale),
		CashierID:              j.Sale.CashierID,
		ActorID:                j.Sale.CashierID,
		OrderType:              j.Sale.OrderType,
		OriginalSaleID:         j.OriginalSaleID,
		AllowNegativeInventory: true, // the remote sale already happened
		// ut-docs#2975: a pre-#2571 replica stored a reader tip OUTSIDE
		// amount, so the strict tip-excluding coverage rule would refuse
		// its replay and poison the journal cursor. The remote sale
		// already happened; the replica's own tender path enforced it.
		LegacyTipCoverage: true,
		// …and the same reasoning for a tracked voucher redemption
		// (ut-docs#1053): on a genuine offline double-spend of one voucher
		// across two tills, the second replay finds the balance already
		// spent — the money moved at that till regardless, so force the
		// debit (balance goes negative) and surface it as a Problem below
		// (warnIfVoucherOverdrawn) rather than poison this replica's
		// journal forever.
		AllowVoucherOverdraft: true,
		// ut-docs#4416: a top-up journaled from an additional till was
		// already paid for there; credit it even if the voucher was voided
		// (it stays void) or is over the ceiling since, and surface that
		// below (warnIfTopUpVoucherUnsound).
		ForceVoucherTopUps: true,
	}
	// Vouchers issued in the journaled sale (ut-docs#1053): reconstructed
	// with their ORIGINAL ids/labels/amounts so the primary books the same
	// liability rows (vouchers + voucher_transactions 'issue') the replica
	// did, and voucher_issue_total/total re-derive identically.
	// A single-purpose issue (ut-docs#1037, contract 1.10.0) carries its
	// purpose and rate so the primary taxes it at issue exactly as the
	// replica did; absent (every multi-purpose entry, and every pre-1.10.0
	// peer) reconstructs the 0% liability as before.
	for _, v := range j.Sale.VoucherIssues {
		vi := pos.VoucherIssueInput{
			VoucherID:   v.VoucherID,
			HolderLabel: v.HolderLabel,
			Amount:      money.FromMinor(v.Amount),
			Purpose:     v.Purpose,
			// ut-docs#4252: a top-up replays as a credit of the primary's
			// existing voucher, never as a second issue of the number.
			TopUp: v.TopUp,
		}
		if v.VATRateBP != nil {
			vi.VATRateBasisPoints = *v.VATRateBP
		}
		in.VoucherIssues = append(in.VoucherIssues, vi)
	}
	for _, l := range j.Sale.Lines {
		in.Lines = append(in.Lines, pos.SaleLineInput{
			ItemID: l.ItemID, VariantID: l.VariantID, SKU: l.SKU, Name: l.Name,
			Qty: l.Qty, UnitPrice: money.FromMinor(l.UnitPrice),
			TaxRateBasisPoints: l.TaxRateBP, LineDiscount: money.FromMinor(l.LineDiscount),
			LocationID: locID,
			// ADR-0073 / contract 1.5.0: the originating till's line mode
			// rides the journal verbatim; CompleteSale normalizes it (a bad
			// value becomes dine-in, never a 422 — ADR-0065) and fills omitted
			// lines from a legacy "takeaway" header. The tax rate above is
			// the originating one; the primary's tax plugin is never re-asked.
			OrderType: l.OrderType,
			// ut-docs#7947: who did the line (ut-docs#7941) rides the journal;
			// without it the main till counted every replayed line under
			// Nobody in its staff report and Z BY STAFF.
			StaffID: l.StaffID, StaffName: l.StaffName,
		})
	}
	if j.Sale.DiscountTotal > 0 {
		in.SaleDiscount = money.FromMinor(j.Sale.DiscountTotal)
	}
	if j.Sale.ServiceCharge > 0 {
		// The ORIGINAL amount, not recomputed from whatever rate the
		// primary happens to have configured right now (ut-docs#72) --
		// same reasoning as SaleDiscount above.
		//
		// ADR-0062: rebuilt as today's ONE-item service_charge list from the
		// derived scalar pair; rebuilding the itemized list from
		// j.Sale.Charges (with this as the pre-ADR-0062-peer fallback) is
		// ut-docs#986.
		in.Charges = []pos.ChargeInput{{
			Key:    pos.ServiceChargeKey,
			Amount: money.FromMinor(j.Sale.ServiceCharge),
			// ...and the ORIGINAL tax basis that amount was taxed at
			// (ADR-0061 Decision 4). computeSaleTotals re-derives the charge's
			// tax from this on replay, so it must be the basis the ORIGINATING
			// till used, never the primary's own policy: replaying a
			// plugin-answered flat basis (say 7%) under the primary's
			// apportioned default would compute a different tax, store totals
			// that disagree with the replica's, and -- when the re-derived
			// total lands higher -- be rejected outright as underpayment, so
			// the sale could never replicate. 0 (a pre-ADR-0061 peer's journal,
			// which has no such key) IS the apportioned default, which is
			// exactly what that peer computed, so it degrades correctly.
			TaxBasisBP: j.Sale.ServiceChargeTaxBasisBP,
			Base:       pos.ChargeBaseNetLines,
		}}
	}
	for _, p := range j.Sale.Payments {
		// Same FK-upsert the live tender path (pos_api.go) and the refund
		// path (refund_page.go) already do before inserting a payment --
		// payments.method_id has a real FK to payment_methods(id), and a
		// replica can complete a sale (e.g. voucher-tendered) using a
		// method the primary's payment_methods table has no row for yet.
		// Without this, that replica's journal entry fails the whole batch
		// on a raw FK violation instead of replaying (ut-docs#1681).
		//
		// Guarded on non-empty, unlike CompleteSale's own downstream
		// rejection of a missing method: EnsurePaymentMethod doesn't
		// validate its id, so an unguarded call on a malformed/malicious
		// peer's empty method would upsert a junk, nameless
		// payment_methods row (which then sorts into the cashier's live
		// tender list) before CompleteSale ever gets a chance to reject
		// the entry the way it always has. Skipping the ensure here
		// changes nothing about that rejection -- it still happens, just
		// without the side effect.
		if p.Method != "" {
			if err := repo.EnsurePaymentMethod(ctx, p.Method); err != nil {
				return false, "", err
			}
		}
		in.Payments = append(in.Payments, pos.PaymentInput{
			MethodID: p.Method, Amount: money.FromMinor(p.Amount),
			ChangeGiven: money.FromMinor(p.ChangeGiven),
			TipAmount:   money.FromMinor(p.TipAmount),
			// The recipient recorded at capture time (ADR-0061 Decision 3)
			// must survive a replica->primary replay verbatim -- empty (a
			// pre-ADR-0061 peer's journal) re-defaults to employee inside
			// CompleteSale, never re-derived from the primary's own policy.
			TipRecipient: p.TipRecipient,
			Currency:     j.Sale.Currency, Reference: p.Reference,
			// Card-present reconciliation fields (ut-docs#543) must
			// survive a replica->primary journal replay, same as every
			// other payment field -- the primary is where cross-till
			// reconciliation actually happens.
			MaskedPAN:   p.MaskedPAN,
			AuthCode:    p.AuthCode,
			TerminalID:  p.TerminalID,
			TraceID:     p.TraceID,
			ReceiptText: p.ReceiptText,
			// The tracked voucher this payment redeemed (ut-docs#1053) —
			// drives the primary-side balance debit + 'redemption' row on
			// replay. Empty (an untracked voucher payment, or a pre-1.3.0
			// peer's journal) keeps the generic behaviour unchanged.
			VoucherID: p.VoucherID,
		})
		if p.ByHand && p.Method == data.PaymentMethodCard {
			// Who confirmed it stays in the audit log of the till that sold.
			in.ReturnAudit = &pos.ReturnAudit{Action: data.AuditCardByHand, ActorID: in.ActorID, Payload: map[string]any{
				"amount_minor": p.Amount, "tip_minor": p.TipAmount, "currency": j.Sale.Currency, "confirmed_by": "manager", "from_till": tillID}}
		}
	}
	if _, err := completeSaleForReplay(ctx, d.Db, in); err != nil {
		// ut-docs#1127, ADR-0065: a permanent (non-retryable) failure of
		// THIS entry is quarantined -- skipped, not rejected -- so it can
		// never wedge the rest of the batch or the replica's cursor.
		// Anything not on the small allowlist keeps today's behaviour:
		// reject the whole batch, retry next tick.
		if reason := permanentJournalFailureReason(err); reason != "" {
			qerr := quarantineJournalEntry(ctx, repo, tillID, j, reason)
			if widened {
				if qerr != nil {
					noteQuarantineWedge(ctx, repo, tillID, j, qerr)
					return false, "", qerr
				}
				clearJournalFailure(ctx, repo, j.Sale.ID)
			}
			return false, reason, nil
		}
		if !widened {
			return false, "", err
		}
		// ut-docs#7597, ADR-0065 amendment: with the switch ON, a failure that
		// depends only on the entry is quarantined too, and any other error is
		// counted and quarantined after repeated failure.
		if reason := widenedJournalFailureReason(err); reason != "" {
			return quarantineFirstSight(ctx, repo, tillID, j, err, reason)
		}
		return strikeJournalFailure(ctx, repo, tillID, j, err, reasonRepeatedFailure)
	}
	if widened {
		clearJournalFailure(ctx, repo, j.Sale.ID)
	}
	// A replay is force-allowed to go negative (the remote sale already
	// happened), so the resulting level must surface as a visible Problem
	// here, not stay silent (ut-docs#404, ADR-0036). Guarded by the
	// SaleExists idempotency check above, so it fires at most once per sale.
	warnIfStockNegative(ctx, repo, in, "journaled sale "+j.Sale.ReceiptNo+" from till "+tillID)
	// Same shape for a force-applied voucher overdraft (ut-docs#1053): the
	// debit already happened, so surface the negative balance as a Problem.
	// Also guarded by the SaleExists idempotency check, so at most once per
	// sale.
	warnIfVoucherOverdrawn(ctx, repo, in, "journaled sale "+j.Sale.ReceiptNo+" from till "+tillID)
	// …and for a force-applied top-up (ut-docs#4416) of a voucher that is
	// void or over the ceiling by now.
	warnIfTopUpVoucherUnsound(ctx, repo, in, "journaled sale "+j.Sale.ReceiptNo+" from till "+tillID)
	// This node's stock genuinely changed when replaying the remote sale, so
	// mirror it to inventory connectors (best-effort, non-blocking). Guarded by
	// the SaleExists idempotency check above, so it fires at most once per sale.
	publishStockAdjustedForSale(ctx, d, in)
	// The cloud link's live view (ADR-0117 §4/§8, ut-docs#2894 AC2): a
	// replica's sale reaches the my. live panel too, attributed to the
	// REPORTING replica's till id (j.Sale carries the reporting till's own
	// SaleDetail — its TenderType/SaleType/Total are exactly what that
	// till completed; the cloud still attributes the FRAME itself to this,
	// the authenticated main device — see publishCloudLinkSale's own
	// comment). Guarded by the same SaleExists check above, so a retried
	// (already-applied) journal entry publishes at most once, never a
	// duplicate frame on the wire for a sale the my. panel already showed.
	publishJournaledSale(ctx, d, repo, j.Sale, tillID)
	adoptJournaledTrackingToken(ctx, repo, j)
	return true, "", repo.SetSaleProvenance(ctx, j.Sale.ID, tillID, j.Sale.CreatedAt)
}

var journaledTrackingToken = regexp.MustCompile(`^[0-9a-f]{32}$`)

// adoptJournaledTrackingToken gives the main till's copy of a replica's sale
// the customer's tracking token (ut-docs#4238). Best-effort: a missing or
// malformed token costs the customer the status page, never the sale. No
// token in the log: it is the customer's capability.
func adoptJournaledTrackingToken(ctx context.Context, repo *data.POSRepo, j journalSale) {
	if !journaledTrackingToken.MatchString(j.TrackingToken) {
		return
	}
	if _, err := repo.AdoptOrderTrackingToken(ctx, j.Sale.ReceiptNo, j.TrackingToken); err != nil {
		logging.L().Warnf("order tracking: journaled sale %s could not adopt its tracking token: %v", j.Sale.ReceiptNo, err)
	}
}

// liveSaleMaxAge bounds which journaled replica sales count as live for the
// cloud link's live view: a replica replaying its backlog after an outage
// would otherwise show hours-old sales as if they had just happened and use
// up the sale-frame allowance ahead of the main till's own live sales
// (ut-docs#2894 review).
const liveSaleMaxAge = 10 * time.Minute

// publishJournaledSale sends a replica's journaled sale to the live view
// from the row this till actually stored (its recomputed totals, not the
// replica's own figures), and only when the sale is recent. Best-effort: a
// failed read or an old/future-dated sale just skips the frame.
func publishJournaledSale(ctx context.Context, d *common.Deps, repo *data.POSRepo, sent data.SaleDetail, tillID string) {
	if d.CloudLink == nil {
		return
	}
	at, err := time.Parse(time.RFC3339, sent.CreatedAt)
	if err != nil {
		return
	}
	if age := time.Since(at); age > liveSaleMaxAge || age < -2*time.Minute {
		return
	}
	stored, ok, err := repo.GetSaleDetailByID(ctx, sent.ID)
	if err != nil || !ok {
		return
	}
	publishCloudLinkSale(d, stored, tillID)
}

// warnIfStockNegative surfaces negative stock as a back-office Problem
// (ut-docs#404, ADR-0036 — whichever till's application of a movement takes
// shop-wide stock negative surfaces it): after a sale that was allowed past
// the stock gate, any line whose resulting level is negative gets one
// Warn-level line naming the item and the level. logging.Recent() already
// feeds the Problems panel (backoffice_page.go), so the Warnf IS the
// surfacing — no extra plumbing. Best-effort: the sale already committed, so
// a failed read only skips the warning, never the sale. Returns only add
// stock back, so they are skipped outright.
func warnIfStockNegative(ctx context.Context, repo *data.POSRepo, in pos.SaleInput, source string) {
	if in.SaleType != "sale" {
		return
	}
	for _, l := range in.Lines {
		// post is a post-commit snapshot, not necessarily the exact delta
		// THIS sale caused (it can race a concurrent sale/adjustment on the
		// same item) — acceptable for a best-effort log line. pre is
		// reconstructed rather than read a second time: this sale's own
		// delta on a "sale" is always -l.Qty (internal/pos/sales.go's gate
		// uses the identical formula), so pre = post + l.Qty exactly,
		// with no second read to race against.
		post, found, err := repo.CurrentQty(ctx, nil, l.LocationID, l.ItemID, l.VariantID)
		if err != nil || !found || post >= 0 {
			continue
		}
		pre := post + l.Qty
		if pre < 0 {
			// Already negative before this sale — already warned when it
			// first crossed. Warning again on every later sale of the same
			// chronically-negative item would flood the 50-entry Problems
			// ring (internal/logging.recentCap) with repeats, evicting
			// unrelated problems within ~50 sales. Only the transition
			// itself is news.
			continue
		}
		name := l.Name
		if name == "" {
			name = l.ItemID
			if name == "" {
				name = l.VariantID
			}
		}
		logging.L().Warnf("negative stock: %q went to %.2f (location %s) after %s (ADR-0036)",
			name, post, l.LocationID, source)
	}
}

// warnIfVoucherOverdrawn surfaces a voucher balance a journal replay forced
// negative (ut-docs#1053) as a back-office Problem, mirroring
// warnIfStockNegative above: applyJournal replays with AllowVoucherOverdraft
// = true (the remote sale already happened), so a genuine offline
// double-spend lands here with the voucher's balance below zero — one
// Warn-level line naming the voucher, the resulting balance, and the source
// (receipt + till). logging.Recent() already feeds the Problems panel, so
// the Warnf IS the surfacing. Best-effort: the sale already committed, so a
// failed read only skips the warning, never the sale. No transition
// suppression (unlike stock's chronically-negative case): only a forced
// replay can overdraw at all, it fires at most once per replayed sale (the
// SaleExists idempotency guard), and each further forced overdraw of the
// same voucher is a distinct double-spend the manager should see.
func warnIfVoucherOverdrawn(ctx context.Context, repo *data.POSRepo, in pos.SaleInput, source string) {
	warnIfVoucherOverdrawnReason(ctx, repo, in, source, "offline double-spend force-applied (ut-docs#1053)")
}

// warnIfTopUpVoucherUnsound surfaces a force-applied top-up (ut-docs#4416)
// whose voucher ended up void (the credit landed, the voucher stays void) or
// above pos.MaxVoucherIssueAmount, as a back-office Problem naming the
// voucher — same Warnf-is-the-surfacing plumbing as warnIfVoucherOverdrawn.
// Best-effort: the sale already committed.
func warnIfTopUpVoucherUnsound(ctx context.Context, repo *data.POSRepo, in pos.SaleInput, source string) {
	for _, vi := range in.VoucherIssues {
		if !vi.TopUp {
			continue
		}
		v, err := repo.GetVoucherBalance(ctx, nil, vi.VoucherID)
		if err != nil {
			continue
		}
		switch {
		case v.Status == "void":
			logging.L().Warnf("voucher top-up on a void voucher: %q was topped up by %s after it was voided (status still void) — a manager should refund the customer or reissue the voucher",
				logging.MaskVoucher(vi.VoucherID), source)
		case v.BalanceMinor > pos.MaxVoucherIssueAmount.Minor():
			logging.L().Warnf("voucher top-up over the limit: %q is above the maximum voucher balance after %s — a manager should refund the customer or reissue the voucher",
				logging.MaskVoucher(vi.VoucherID), source)
		}
	}
}

// warnIfVoucherOverdrawnReason is warnIfVoucherOverdrawn generalized with an
// explicit reason suffix — ut-docs#1053's journal-replay callsite keeps its
// own wording via the wrapper above; pos_api.go's completeTender (ut-docs#1668)
// needs a DIFFERENT, accurate reason: a cross-till preauthorized redemption
// can still force a LOCAL debit past a STALE local balance (EnsureVoucherLocalRow
// only fills a genuinely missing row — it never overwrites this till's own
// existing, possibly-out-of-date one), and reusing the #1053 wording here
// would misattribute the cause.
func warnIfVoucherOverdrawnReason(ctx context.Context, repo *data.POSRepo, in pos.SaleInput, source, reason string) {
	for _, p := range in.Payments {
		if p.VoucherID == "" {
			continue
		}
		v, err := repo.GetVoucherBalance(ctx, nil, p.VoucherID)
		if err != nil || v.BalanceMinor >= 0 {
			continue
		}
		logging.L().Warnf("voucher overdrawn: %q went below zero after %s — %s",
			logging.MaskVoucher(p.VoucherID), source, reason)
	}
}

// registerSyncSales mounts the primary-side journal endpoint.
func registerSyncSales(mux *http.ServeMux, d *common.Deps) {
	tills := data.NewTillsRepo(d.Db)
	posRepo := data.NewPOSRepo(d.Db)

	mux.HandleFunc("POST /api/sync/sales", func(w http.ResponseWriter, r *http.Request) {
		till, ok := syncTill(w, r, tills)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "unauthorized"})
			return
		}
		// ut-docs#5058: a replaced main till's sales reach no one; refused,
		// they stay queued on the till that rang them (cursor unmoved).
		if refuseIfReplaced(w, r, d) {
			return
		}
		// ut-docs#8648: the batch is first read as raw entries, so the version
		// gate below can answer for an entry whose shape this build cannot
		// even decode (a newer till changed a field's type), instead of a
		// plain "bad batch".
		var rawBatch []json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&rawBatch); err != nil || len(rawBatch) > 100 {
			common.LocalizedError(w, r, http.StatusBadRequest, "sync.error.bad_batch")
			return
		}
		// ut-docs#8648 (owner decision 2026-12-23, ADR-0065 note of that
		// date): the version gate comes before every other check and before
		// any entry is applied. An entry newer than this main till knows is
		// not "invalid input": this build cannot judge it, so it is never
		// quarantined and never counted towards the strike rule, with the
		// widened switch on or off. The whole batch is refused; the sales
		// stay queued on the till that rang them until this till is updated.
		problemKey := MainTillOutdatedProblemKeyPrefix + till.ID
		newer, found := newerJournalEntry(rawBatch)
		if found {
			if !logging.HasOpenProblem(problemKey) {
				logging.L().WarnProblemf(problemKey,
					"sync: till %s runs a newer version and sent a sale (receipt %s, journal version %d) that this main till (journal version %d) cannot read — update this main till; that till's sales wait on it until then, nothing is lost or set aside",
					till.ID, newer.Sale.ReceiptNo, newer.ContractVersion, journalContractSupported)
				_ = posRepo.InsertAudit(r.Context(), nil, "system", "till", till.ID, "sales_sync_refused_newer_version",
					map[string]any{"entry_version": newer.ContractVersion, "supported_version": journalContractSupported, "batch": len(rawBatch)},
					time.Now().UTC().Format(time.RFC3339), "")
			} else {
				logging.L().Infof("sync: batch from %s refused again: journal version %d is newer than this main till's %d", till.ID, newer.ContractVersion, journalContractSupported)
			}
			w.Header().Set(SyncRefusalHeader, SyncRefusalMainTillOutdated)
			common.LocalizedError(w, r, http.StatusUnprocessableEntity, "sync.error.main_till_outdated")
			return
		}
		batch := make([]journalSale, len(rawBatch))
		for i, raw := range rawBatch {
			if err := json.Unmarshal(raw, &batch[i]); err != nil {
				common.LocalizedError(w, r, http.StatusBadRequest, "sync.error.bad_batch")
				return
			}
		}
		if logging.ResolveProblems(problemKey) > 0 {
			logging.L().Infof("sync: till %s's sales are readable again on this main till", till.ID)
		}
		// ut-docs#7597: a keyed Problem never ages out, so one left open when
		// the switch went OFF is resolved here (in memory only).
		widened := journalQuarantineWidened(r.Context(), d)
		if logging.HasOpenProblem(JournalEntryFailingProblemKey) {
			if !widened {
				logging.ResolveProblems(JournalEntryFailingProblemKey)
			} else if n, err := posRepo.CountJournalFailures(r.Context()); err == nil && n == 0 {
				// An orphan: no failure row is left (ut-docs#7597 F5).
				logging.ResolveProblems(JournalEntryFailingProblemKey)
			}
		}
		applied, skipped, quarantined := 0, 0, 0
		for _, j := range batch {
			ok, quarantineReason, err := applyJournalWith(r.Context(), d, till.ID, j, widened)
			if err != nil {
				logging.L().Errorf("sync apply %s from %s: %s", j.Sale.ReceiptNo, till.ID, errorTextWithMoney(err, j.Sale.Currency))
				common.LocalizedError(w, r, http.StatusUnprocessableEntity, "sync.error.apply_failed")
				return
			}
			switch {
			// ut-docs#1127, ADR-0065: a quarantined entry is neither applied
			// nor a plain idempotent skip -- it counts on its own, and (unlike
			// a rejected batch) still lets the response reach 200 below, so
			// the replica's cursor advances past it instead of re-submitting
			// it forever.
			case quarantineReason != "":
				quarantined++
			case ok:
				applied++
			default:
				skipped++
			}
		}
		if applied > 0 {
			// Another till's sales moved the shop-wide stock and the
			// orders board every linked till reads (ADR-0114 §2).
			d.NudgeLink(fleetlink.ScopeStock, fleetlink.ScopeOrders)
			// ut-docs#5074 M4: those sales are in the sales copy's change
			// log now; tell the other tills at once, not at the next 1 s look.
			d.PokeSalesMirrorNudge()
		}
		if applied > 0 || quarantined > 0 {
			_ = posRepo.InsertAudit(r.Context(), nil, "system", "till", till.ID, "sales_synced",
				map[string]any{"applied": applied, "skipped": skipped, "quarantined": quarantined},
				time.Now().UTC().Format(time.RFC3339), "")
		}
		resp := map[string]any{"applied": applied, "skipped": skipped, "quarantined": quarantined}
		epoch, cut := mainJournalEpochAdvert(r.Context(), d) // ut-docs#7598
		putJournalEpoch(resp, epoch, cut)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": resp, "error": nil})
	})
}

// errMainTillOutdated: the main till refused a batch because it holds an entry
// newer than the main till knows (SyncRefusalMainTillOutdated, ut-docs#8648).
var errMainTillOutdated = errors.New("sync push refused: the main till runs an older version")

// noteMainTillOutdated tells this till's operator, once, that its sales wait
// for the main till to be updated. Like every push step it stands down if the
// till was promoted meanwhile (no Problem for a till that is no replica).
func noteMainTillOutdated(ctx context.Context, d *common.Deps, repo *data.POSRepo) {
	if !stillReplica(ctx, d) || logging.HasOpenProblem(PushMainTillOutdatedProblemKey) {
		return
	}
	queued, _ := countQueuedSales(ctx, repo)
	logging.L().WarnProblemf(PushMainTillOutdatedProblemKey,
		"sync push: the main till runs an older version than this till and cannot read its sales — update the main till; %d sale(s) stay on this till and are sent as soon as it is updated, nothing is lost",
		queued)
}

// StartSyncPush runs the replica-side journal loop: every 30s push local
// sales past the cursor to the primary. Failures just wait for the next
// tick — checkout never depends on it (ADR-0003). wg registers the loop with
// app.Run's shutdown drain (ut-docs#153) — the caller must pass bgCtx (not
// ctx), the same requirement StartCloudSync already has, so an early
// startup error still signals this loop to stop.
//
// The loop also listens on Deps.SyncPushNow (created here, fired by
// Deps.RequestSyncPush after a local sale — ut-docs#404, ADR-0036) so a
// completed sale reaches the primary immediately rather than up to 30s
// later; the ticker remains the retry/catch-up path. Serving the nudge
// inside this one loop (instead of a per-sale goroutine) keeps push
// attempts serialized on the cursor, bounded by bgCtx, and joined by wg —
// nothing can leak past the shutdown drain.
func StartSyncPush(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	client := lantls.NewPeerClient(30 * time.Second)
	if d.SyncPushNow == nil {
		d.SyncPushNow = make(chan struct{}, 1)
	}
	runSyncLoop(ctx, wg, d.SyncPushNow, func() { syncPushTick(ctx, d, client) })
}

// syncPushTick is one tick of the replica-side journal loop, extracted from
// StartSyncPush so it can be driven directly in tests instead of only via
// the real 30s ticker. It pushes the sales journal, then — whatever the
// sales push did, including having nothing to send — the no-sale journal
// (ut-docs#3562) and the cleared-basket journal (ut-docs#4711). No primary
// or bearer configured: none runs.
func syncPushTick(ctx context.Context, d *common.Deps, client *http.Client) {
	get := func(k string) string {
		v, _, _ := d.Settings.Get(ctx, k)
		return strings.TrimSpace(v)
	}
	primary, bearer := get("sync.primary_url"), get("sync.bearer")
	if primary == "" || bearer == "" {
		return
	}
	// A step that finds this till promoted mid-tick returns true: the tick
	// stops, so no later step POSTs to the old main (ut-docs#5922).
	if syncPushSales(ctx, d, client, primary, bearer) {
		return
	}
	if syncPushNoSales(ctx, d, client, primary, bearer) {
		return
	}
	// Owner 2026-12-20: comp/waste stock removals, the main till owns stock.
	if syncPushShrinkageStock(ctx, d, client, primary, bearer) {
		return
	}
	// Owner 2026-12-13: item photos taken on this till, for the main till.
	if syncPushItemPhotos(ctx, d, client, primary, bearer) {
		return
	}
	// ut-docs#3697: queued plugin records; a no-op (one outbox read) while
	// no plugin has forwarded any.
	if syncPushPluginRecords(ctx, d, client, primary, bearer) {
		return
	}
	if syncPushClearedBaskets(ctx, d, client, primary, bearer) {
		return
	}
	// ut-docs#5074 M7: this till's own day closes for the sales copy; a
	// no-op (settings reads only) while the copy is off.
	syncPushCloses(ctx, d, client, primary, bearer, lantls.PeerPinned)
}

// promotedMidPush logs the one INFO line of a push tick that a promote cut
// short (ut-docs#5922). INFO, never WARN: nothing is wrong.
func promotedMidPush() {
	logging.L().Infof("sync push: skipped, this till was promoted to main till during the push")
}

// recordPushIfReplica writes kv plus sync.last_contact_at and
// sync.last_push_at (both = at, RFC 3339 UTC) in one transaction, only while
// this till still has a sync.primary_url. data.ErrNotReplica is returned as
// is: nothing is written and the in-memory main contact is not marked. A real
// DB failure is logged and the contact is still marked (the main till did
// answer), as recordMainContactIfReplica does (ut-docs#5922).
func recordPushIfReplica(ctx context.Context, d *common.Deps, at time.Time, kv map[string]string) error {
	s := at.UTC().Format(time.RFC3339)
	all := map[string]string{"sync.last_contact_at": s, "sync.last_push_at": s}
	for k, v := range kv {
		all[k] = v
	}
	if err := d.Settings.SetIfReplica(ctx, all); err != nil {
		if errors.Is(err, data.ErrNotReplica) {
			return err
		}
		logging.L().Warnf("sync push: record push: %v", err)
	}
	d.MarkMainContact(at)
	return nil
}

// parseSalesPushCursor splits the stored sync.push_cursor, "<created_at>|<id>"
// (the same shape as the no-sale cursor). A legacy bare "<created_at>" — what
// db/replica.go seeds at join, or a till upgraded mid-queue — parses as
// (created_at, ""): the query then re-includes the sales at exactly that
// second once. That is intended: the primary's ingest is idempotent by sale id
// (SaleExists), and it recovers sales the pre-ut-docs#5090 bug left behind.
func parseSalesPushCursor(s string) (createdAt, id string) {
	return parseNoSalePushCursor(strings.TrimSpace(s))
}

// salesPushSettle keeps the push cursor this far behind "now". Sale ids are
// random UUIDs and created_at is stamped before the sale commits, so a sale
// can appear at an already-pushed second with a smaller id, or commit after a
// push passed its second. Sales inside the window are re-sent next tick; the
// primary skips them by id (SaleExists).
const salesPushSettle = 5 * time.Second

// salesPushNow is the clock for the settle window (a seam for tests).
var salesPushNow = time.Now

// salesPushRekick schedules one extra push-loop wake-up after `after` (a seam
// for tests). It nudges only the push loop, not the link (unlike
// RequestSyncPush).
var salesPushRekick = func(d *common.Deps, after time.Duration) {
	if d.SyncPushNow == nil {
		return
	}
	time.AfterFunc(after, func() {
		select {
		case d.SyncPushNow <- struct{}{}:
		default:
		}
	})
}

// countQueuedSales is the push-queue depth: this till's own completed sales
// the main till has not accepted (ut-docs#7596).
func countQueuedSales(ctx context.Context, repo *data.POSRepo) (int, error) {
	return repo.CountUnpushedLocalSales(ctx)
}

// ClockSteppedBackProblemKey keys the one back-office Problem raised when a
// sale is stamped earlier than sales already sent to the main till (ut-docs#7596).
const ClockSteppedBackProblemKey = "sync.clock_stepped_back"

// acceptedSalesMarks returns the settled sales of an accepted sub-batch (at
// or before cutoff; newer ones stay queued and are re-sent) and, when the
// high-water cursor moves, the sync.push_cursor value to store. The caller
// writes both under the replica guard (MarkSalesPushedIfReplica).
func acceptedSalesMarks(storedCursor string, sub []journalSale, cutoff string) (ids []string, cursor string) {
	maxAt, maxID := "", ""
	for _, j := range sub {
		if j.Sale.CreatedAt > cutoff {
			continue
		}
		ids = append(ids, j.Sale.ID)
		if j.Sale.CreatedAt > maxAt || (j.Sale.CreatedAt == maxAt && j.Sale.ID > maxID) {
			maxAt, maxID = j.Sale.CreatedAt, j.Sale.ID
		}
	}
	if len(ids) == 0 {
		return nil, ""
	}
	curAt, curID := parseSalesPushCursor(storedCursor)
	if maxAt > curAt || (maxAt == curAt && maxID > curID) {
		cursor = maxAt + "|" + maxID
	}
	return ids, cursor
}

// warnIfClockSteppedBack raises one keyed Problem (while open) when a queued
// sale is stamped earlier than the high-water cursor by more than the settle
// window: this till's clock went backwards. The sale is still sent. Never
// blocks checkout (ut-docs#7596). It reports whether the batch holds such a
// sale (also while the Problem is already open), so the caller can resolve
// the Problem once a fully accepted batch holds none.
func warnIfClockSteppedBack(batch []journalSale, cursor string) bool {
	hwAt, _ := parseSalesPushCursor(cursor)
	hw, err := time.Parse(time.RFC3339, hwAt)
	if err != nil {
		return false
	}
	for _, j := range batch {
		at, err := time.Parse(time.RFC3339, j.Sale.CreatedAt)
		if err != nil || !at.Before(hw.Add(-salesPushSettle)) {
			continue
		}
		if logging.HasOpenProblem(ClockSteppedBackProblemKey) {
			return true
		}
		logging.L().WarnProblemf(ClockSteppedBackProblemKey,
			"sync push: this till's clock went backwards — sale %s (receipt %s) is stamped %s, earlier than sales already sent to the main till (up to %s); it is still sent, but receipt times on this till may be wrong until the clock is corrected",
			j.Sale.ID, j.Sale.ReceiptNo, j.Sale.CreatedAt, hwAt)
		return true
	}
	return false
}

// syncPushSales is syncPushTick's sales-journal step: push the local sales the
// main till has not accepted and mark them on a 200.
//
// It reports true when this till turned out to be promoted mid-step, so the
// tick stops (ut-docs#5922).
func syncPushSales(ctx context.Context, d *common.Deps, client *http.Client, primary, bearer string) bool {
	repo := data.NewPOSRepo(d.Db)
	size := salesPushBatchSize(ctx, d)
	receipts, err := repo.UnpushedLocalSales(ctx, size)
	if err == nil && len(receipts) == 0 {
		// ut-docs#7598: everything re-queued after a main-till restore is sent.
		if logging.HasOpenProblem(MainRestoredResendingProblemKey) {
			logging.ResolveProblems(MainRestoredResendingProblemKey)
		}
		return false
	}
	if err != nil {
		return false
	}
	var batch []journalSale
	for _, rn := range receipts {
		j, found, err := buildJournal(ctx, repo, rn)
		if err != nil || !found {
			return false
		}
		batch = append(batch, j)
	}
	// The batch is ordered by (created_at, id). Each accepted sale at or
	// before the settle cutoff is marked pushed (sales_pushed; buildJournal
	// copies both fields from the DB row). Newer sales are still sent but
	// re-sent next tick. RFC3339 UTC strings compare chronologically.
	storedCursor, _, _ := d.Settings.Get(ctx, "sync.push_cursor")
	steppedBack := warnIfClockSteppedBack(batch, storedCursor)
	pushedAt := salesPushNow().UTC()
	cutoff := pushedAt.Add(-salesPushSettle).Format(time.RFC3339)
	url := strings.TrimSuffix(primary, "/") + "/api/sync/sales"
	var advEpoch, advCut string
	post := func(sub []journalSale) error {
		raw, _ := json.Marshal(sub)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := client.Do(req)
		if err != nil {
			logging.L().Infof("sync push: primary unreachable (%v) — will retry", err)
			return err
		}
		defer resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
			// ut-docs#7598: the main till's journal epoch rides on the 200. A
			// decode error is ignored: the 200 still counts.
			var body struct {
				Data struct {
					JournalEpoch    string `json:"journal_epoch"`
					JournalEpochCut string `json:"journal_epoch_cut"`
				} `json:"data"`
			}
			if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body) == nil && body.Data.JournalEpoch != "" {
				advEpoch, advCut = strings.TrimSpace(body.Data.JournalEpoch), strings.TrimSpace(body.Data.JournalEpochCut)
			}
			return nil
		case http.StatusRequestEntityTooLarge:
			return fmt.Errorf("%w: %s at %d sale(s)", errPayloadTooLarge, resp.Status, len(sub))
		}
		// ut-docs#8648: the main till is older than this till and cannot read
		// these sales. Nothing is marked sent; the operator is told once.
		if resp.Header.Get(SyncRefusalHeader) == SyncRefusalMainTillOutdated {
			return fmt.Errorf("%w: %s", errMainTillOutdated, resp.Status)
		}
		logging.L().Errorf("sync push rejected: %s", resp.Status)
		return fmt.Errorf("sync push rejected: %s", resp.Status)
	}
	// Sales are marked per accepted sub-batch, only those at or before the
	// settle cutoff, so a sale inside the settle window stays queued
	// (ut-docs#5428, #7596); the high-water cursor only feeds the clock check.
	held, _, _ := d.Settings.Get(ctx, salesPushHeldKey)
	held = strings.TrimSpace(held)
	contacted := false
	onAccepted := func(sub []journalSale) error {
		// One guarded transaction per accepted sub-batch: the sales marks, the
		// high-water cursor, the held-sale clear and (first time) the contact
		// stamps land together, or not at all once a promote cleared
		// sync.primary_url. postSalesHalving hands ErrNotReplica back
		// (ut-docs#5922).
		ids, cursor := acceptedSalesMarks(storedCursor, sub, cutoff)
		kv := map[string]string{}
		if cursor != "" {
			kv["sync.push_cursor"] = cursor
			storedCursor = cursor
		}
		clearHeld := false
		if held != "" {
			for _, j := range sub {
				if j.Sale.ID == held {
					kv[salesPushHeldKey] = ""
					clearHeld = true
					break
				}
			}
		}
		at := time.Now()
		if !contacted {
			stamp := at.UTC().Format(time.RFC3339)
			kv["sync.last_contact_at"], kv["sync.last_push_at"] = stamp, stamp
		}
		err := repo.MarkSalesPushedIfReplica(ctx, ids, salesPushNow(), kv)
		if errors.Is(err, data.ErrNotReplica) {
			return err
		}
		if err != nil {
			logging.L().Warnf("sync push: mark sales pushed: %v", err)
		}
		// The main till did answer: mark the in-memory contact once, even on
		// a real DB failure (as recordPushIfReplica does).
		if !contacted {
			contacted = true
			d.MarkMainContact(at)
		}
		if clearHeld && err == nil {
			logging.ResolveProblems(SalePushTooLargeProblemKey)
			held = ""
		}
		// ut-docs#8648: the main till reads this till's sales (again).
		logging.ResolveProblems(PushMainTillOutdatedProblemKey)
		return nil
	}
	// Re-check just before the first POST: a promote earlier in the tick
	// must not send to the old main. Narrows the race, cannot close it.
	if !stillReplica(ctx, d) {
		promotedMidPush()
		return true
	}
	sent, finalSize, big, err := postSalesHalving(batch, size, salesPushMaxRequests, post, onAccepted)
	if errors.Is(err, data.ErrNotReplica) {
		promotedMidPush()
		return true
	}
	if errors.Is(err, errMainTillOutdated) {
		noteMainTillOutdated(ctx, d, repo)
	}
	if advEpoch != "" {
		applyMainJournalEpoch(ctx, d, repo, advEpoch, advCut)
	}
	if big != nil {
		if errors.Is(holdOversizedSale(ctx, d, repo, big.Sale.ID, big.Sale.ReceiptNo), data.ErrNotReplica) {
			promotedMidPush()
			return true
		}
	}
	// A 413 earlier in the tick still shrinks the learned size when a later
	// request fails otherwise (review O2), so the next tick does not re-send
	// the refused body; only a fully accepted tick grows it.
	if errors.Is(storeSalesPushBatchSize(ctx, d, size, finalSize, err == nil && sent == len(batch) && big == nil), data.ErrNotReplica) {
		promotedMidPush()
		return true
	}
	if err != nil {
		return false
	}
	if big != nil || sent < len(batch) {
		return false // held or capped: the normal tick retries; no rekick on a 413
	}
	// A sale held inside the settle window is already on the primary but
	// still counts as queued; wake the push loop once the window has passed
	// so the queue chip and the D3b stock gate don't read a just-sent sale
	// as queued for a whole 30s tick. Not for a sale stamped in the future
	// (the clock stepped back): it won't settle in 6s, so kicking would
	// re-send the batch every 6s; the normal tick picks it up.
	pushedAtStr := pushedAt.Format(time.RFC3339)
	for _, j := range batch {
		if j.Sale.CreatedAt > cutoff && j.Sale.CreatedAt <= pushedAtStr {
			salesPushRekick(d, salesPushSettle+time.Second)
			break
		}
	}
	if !steppedBack {
		// Every queued sale is stamped at or after the high-water mark: the
		// clock is right again, so a later step back is reported anew.
		logging.ResolveProblems(ClockSteppedBackProblemKey)
	}
	logging.L().Infof("sync push: %d sale(s) journaled to the primary", sent)
	return false
}

// errorTextWithMoney is an error for the Problems list, where a raw amount
// of minor units would be read as money. The error itself keeps its raw text.
func errorTextWithMoney(err error, currency string) string {
	var short pos.PaymentsShortError
	switch {
	case errors.As(err, &short):
		return fmt.Sprintf("payments (%s) do not cover total (%s)", httpx.FormatMoneyCode(short.NetPaid.Minor(), currency), httpx.FormatMoneyCode(short.Total.Minor(), currency))
	case errors.Is(err, pos.ErrVoucherOvertender):
		return pos.ErrVoucherOvertender.Error()
	}
	return err.Error()
}
