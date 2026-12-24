package pages

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// Cross-till voucher lookup + redemption reservation, replica side.
//
// ut-docs#1668: a voucher issued at one till was, before that card, only
// ever queryable/redeemable at a till whose OWN local vouchers row already
// knew about it — GetVoucherBalance and DebitVoucherForRedemption both read
// purely local SQLite. On a REPLICA (sync.primary_url set), voucher_api.go's
// balance query tries fetchVoucherFromPrimary first, and pos_api.go's
// completeTender runs voucherRedeemWriteThrough for every tracked voucher
// payment. On ANY failure reaching the primary (not a replica, network
// error, timeout, 404, malformed body) both fall back — silently — to the
// existing local-only path, same fallback shape as fetchOrdersFromPrimary/
// claimTableWriteThrough. This till NOT being a replica, or being the
// primary itself, takes the exact same fallback branch — no change in
// behaviour for a single-till shop or the primary's own tender flow, and
// checkout is never blocked by the network (offline-first, ADR-0003).
//
// ADR-0084 (ut-docs#1716): the redemption side is now a real RESERVATION on
// the primary, not a read-only validation. voucherRedeemWriteThrough POSTs
// /api/sync/vouchers/{id}/redeem, which runs DebitVoucherForRedemption's
// predicate-guarded UPDATE on the PRIMARY's database under this sale's id —
// so two tills racing for one balance serialize there and the second loses
// cleanly. History matters here and is still true: #1668's FIRST draft did
// exactly this write-through and was reverted (round-2 review, 2026-09-07)
// because it double-debited every online redemption — the replica's own
// completed sale journaled the SAME debit up again via the unconditional
// sales-journal sync, which had no way to know the write-through already
// applied it (applyJournal forces the debit through via
// AllowVoucherOverdraft) — and orphaned a committed primary debit whenever a
// later payment in the same sale was refused. #1668 therefore shipped
// read-only, closing the "can't redeem at all" case but leaving the
// fully-simultaneous two-till race open. What changed is not the
// write-through but the two things it lacked (see the ADR for the full
// argument rather than re-deriving it here): (1) an idempotency key — the
// reservation is recorded on the primary as a 'redemption'
// voucher_transactions row for (voucher_id, sale_id), the SAME sale id this
// till's local sale and its journal will carry (completeTender mints it
// before reserving), and pos.CompleteSale skips its own debit when that row
// already exists, so the journal replay recognizes the reservation; (2) a
// release — completeTender unwinds every reservation it made
// (releaseReservedVouchers → POST .../release) when a later payment is
// refused or its local pos.CompleteSale fails, synchronously, before any
// local sale row exists, so there is never a journal entry for a released
// attempt. A crash between a successful reservation and the local sale
// committing is the accepted residual risk (ADR-0084 Decision 4) — a failed
// release is logged as a Problem for that reason, never swallowed.

// voucherProxyClient budget: this sits on the checkout/tender submit path
// (voucherRedeemWriteThrough) and the balance-lookup API (fetchVoucherFromPrimary)
// — both user-initiated taps, not a per-keystroke or per-render hot path
// like tables_sync_proxy.go's basket-picker span, but still something a
// cashier is standing at the till watching. 2s: longer than
// tablesProxyClient's 800ms (that one fires on every basket edit), shorter
// than orderProxyClient's 3s (a background 15s poll, not a blocking tap) —
// a blackholed primary must not make a voucher tender feel frozen for long,
// but a slow-not-dead LAN link should still get its answer.
var voucherProxyClient = lantls.NewPeerClient(2 * time.Second)

// voucherFromSyncRow converts the wire form back to data.Voucher.
func voucherFromSyncRow(row syncVoucherRow) data.Voucher {
	return data.Voucher{
		ID:                  row.ID,
		HolderLabel:         row.HolderLabel,
		OriginalAmountMinor: row.OriginalAmount,
		BalanceMinor:        row.Balance,
		Currency:            row.Currency,
		VoucherType:         row.VoucherType,
		Purpose:             row.Purpose,
		IssueVATRateBP:      row.IssueVATRateBP,
		Status:              row.Status,
		IssuedSaleID:        row.IssuedSaleID,
		CreatedAt:           row.CreatedAt,
	}
}

// fetchVoucherFromPrimary tries GET /api/sync/vouchers/{id} on the primary.
// ok=false on ANY failure — not a replica, network error, timeout, non-200
// (404 included: "primary doesn't have it either" collapses into the same
// "no answer" fallback as unreachable, since the caller's own local 404 is
// already the correct final answer in that case), malformed body — and the
// caller falls through to its own local read. Read-only, no side effect:
// voucher_api.go's plain balance lookup must never reserve anything.
func fetchVoucherFromPrimary(ctx context.Context, d *common.Deps, client *http.Client, id string) (data.Voucher, bool) {
	v, _, outcome := lookupVoucherOnPrimary(ctx, d, client, id)
	return v, outcome == primaryLookupAnswered
}

// primaryLookup is lookupVoucherOnPrimary's outcome: unlike
// fetchVoucherFromPrimary's single ok flag it keeps "the main till says it
// has no such voucher" apart from "no usable answer", which a replica top-up
// needs (ut-docs#4416).
type primaryLookup int

const (
	// primaryLookupNotReplica: this till has no main till to ask.
	primaryLookupNotReplica primaryLookup = iota
	// primaryLookupUnreachable: transport error, timeout, a non-200 other
	// than 404, or a body that doesn't decode.
	primaryLookupUnreachable
	// primaryLookupNotFound: the main till answered 404.
	primaryLookupNotFound
	// primaryLookupAnswered: 200 with a voucher row.
	primaryLookupAnswered
)

// lookupVoucherOnPrimary is fetchVoucherFromPrimary with the outcome kept
// apart, and the answer's accepts_top_up version gate (absent on an older
// main till → false). Read-only, no side effect.
func lookupVoucherOnPrimary(ctx context.Context, d *common.Deps, client *http.Client, id string) (v data.Voucher, acceptsTopUp bool, outcome primaryLookup) {
	base, bearer, isReplica := replicaSyncTarget(ctx, d)
	if !isReplica {
		return data.Voucher{}, false, primaryLookupNotReplica
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/sync/vouchers/"+url.PathEscape(id), nil)
	if err != nil {
		return data.Voucher{}, false, primaryLookupUnreachable
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	if err != nil {
		logging.L().Debugf("voucher proxy: primary unreachable on lookup %s (%v) — using local", id, err)
		return data.Voucher{}, false, primaryLookupUnreachable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		logging.L().Debugf("voucher proxy: primary answered %s on lookup %s — using local", resp.Status, id)
		return data.Voucher{}, false, primaryLookupNotFound
	}
	if resp.StatusCode != http.StatusOK {
		logging.L().Debugf("voucher proxy: primary answered %s on lookup %s — using local", resp.Status, id)
		return data.Voucher{}, false, primaryLookupUnreachable
	}
	var out struct {
		Data *syncVoucherLookupRow `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Data == nil {
		logging.L().Debugf("voucher proxy: malformed primary response on lookup %s — using local", id)
		return data.Voucher{}, false, primaryLookupUnreachable
	}
	return voucherFromSyncRow(out.Data.syncVoucherRow), out.Data.AcceptsTopUp, primaryLookupAnswered
}

// postVoucherActionOnPrimary is the one HTTP shape both reserve and release
// share: POST base/api/sync/vouchers/{id}/{action} with a JSON body, bearer
// from replicaSyncTarget. ok=false with a nil resp when this till is not a
// replica (nothing to talk to); otherwise the caller owns resp.Body.
func postVoucherActionOnPrimary(ctx context.Context, d *common.Deps, client *http.Client, voucherID, action string, body any) (*http.Response, bool, error) {
	base, bearer, isReplica := replicaSyncTarget(ctx, d)
	if !isReplica {
		return nil, false, nil
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", errVoucherRequestNotSent, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/sync/vouchers/"+url.PathEscape(voucherID)+"/"+action, bytes.NewReader(payload))
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", errVoucherRequestNotSent, err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, true, err
	}
	return resp, true, nil
}

// reserveVoucherOnPrimary POSTs /api/sync/vouchers/{id}/redeem with
// {sale_id, amount_minor} (ADR-0084 Decision 1).
//
//   - 200: reserved=true, v = the PRE-debit snapshot the primary answered
//     with (brief addendum, correction 5) — the caller seeds its local
//     mirror from it before its own forced local debit.
//   - 409 with a known reason (sync_vouchers.go's stable strings): a
//     DEFINITIVE refusal, returned as the matching data sentinel
//     (ErrVoucherNotActive / ErrVoucherInsufficientBalance); the caller must
//     abort the tender with it, never fall back to a local attempt against a
//     voucher this till may not even have a row for. Nothing was debited —
//     the handler returns before its own tx.Commit() on every one of these
//     paths (sync_vouchers.go), so a clean, decoded non-200/non-conflict
//     response is proof nothing committed.
//   - EVERYTHING else client-side-clean (not a replica, 404, any other
//     status, an unrecognised 409 reason) — reserved=false, maybeReserved=
//     false, err=nil: the same total fallback shape as
//     fetchVoucherFromPrimary, and the caller proceeds exactly as it did
//     before #1668 (local-only validation; offline-first unchanged). An
//     unrecognised 409 reason falls back rather than failing closed
//     deliberately: this till's own local validation is still fail-closed
//     underneath it, so a future primary version adding a third refusal
//     reason degrades to "as if this were a plain unreachable primary" for
//     an old replica, never to "redeem it regardless" — failing closed here
//     instead would let any new primary-side refusal reason brick voucher
//     tenders on every not-yet-upgraded replica, including for perfectly
//     valid vouchers, which the primary-upgrades-first skew rule (see the
//     LAN-sync journal contract) is not meant to require. 404 in particular
//     is NOT a refusal (brief addendum, correction 4): a voucher issued at
//     THIS till and not yet journaled to the primary 404s on /redeem, and
//     hard-failing that would make a till unable to redeem its own
//     freshly-issued voucher the moment it comes online — the local row is
//     the correct answer.
//   - Transport failure (maybeReserved=true, reserved=false, err=nil): a
//     `client.Do` error, or a 200 whose body failed to decode. Both are
//     genuinely ambiguous — the request may never have reached the primary,
//     or it may have committed and only the RESPONSE was lost (this
//     client's budget is 2s; the primary's own BEGIN IMMEDIATE can
//     legitimately wait up to its 5s busy_timeout under write contention
//     from other tills, so a client-side timeout after a server-side commit
//     is reachable, not theoretical). The caller must treat this the same
//     as a confirmed reservation for release purposes — release is
//     idempotent-safe on a voucher that was never actually reserved (a
//     200 no-op), so over-releasing costs nothing, while under-releasing
//     leaves exactly the orphaned-debit-with-no-sale-behind-it class
//     ADR-0084 exists to close. It must NOT be treated as a confirmed
//     reservation for local-debit purposes (v is the zero value here) —
//     the caller still falls back to local-only validation for THIS
//     payment, same as any other unreachable-primary case.
func reserveVoucherOnPrimary(ctx context.Context, d *common.Deps, client *http.Client, voucherID, saleID string, amountMinor int64) (v data.Voucher, reserved, maybeReserved bool, err error) {
	resp, isReplica, err := postVoucherActionOnPrimary(ctx, d, client, voucherID, "redeem", voucherRedeemRequest{SaleID: saleID, AmountMinor: amountMinor})
	if !isReplica {
		return data.Voucher{}, false, false, nil
	}
	if err != nil {
		logging.L().Debugf("voucher proxy: primary unreachable on reserve %s for sale %s (%v) — treating as a possible reservation (will be released on any later failure)", logging.MaskVoucher(voucherID), saleID, err)
		return data.Voucher{}, false, true, nil
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		var out struct {
			Data *syncVoucherRow `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Data == nil {
			// 200 means the primary's tx.Commit() already succeeded before
			// it wrote this response (sync_vouchers.go returns before
			// commit on every other path) — this is a CONFIRMED reservation
			// whose response body was merely lost in transit, not a maybe.
			// The caller must release it on any later failure.
			logging.L().Debugf("voucher proxy: primary committed reserve %s for sale %s but the response body was malformed — using local, will release on any later failure", logging.MaskVoucher(voucherID), saleID)
			return data.Voucher{}, false, true, nil
		}
		return voucherFromSyncRow(*out.Data), true, false, nil
	case http.StatusConflict:
		var out struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		switch out.Error {
		case syncVoucherErrNotActive:
			return data.Voucher{}, false, false, fmt.Errorf("voucher %q refused by primary: %w", voucherID, data.ErrVoucherNotActive)
		case syncVoucherErrInsufficientBalance:
			return data.Voucher{}, false, false, fmt.Errorf("voucher %q refused by primary: %w", voucherID, data.ErrVoucherInsufficientBalance)
		case syncVoucherErrNotMultiPurpose:
			// ut-docs#1037: the primary knows this voucher is single-purpose
			// (taxed at issue) — a definitive refusal, never a "use local"
			// fallback, or a replica with no local row would happily
			// tender it and double-tax the goods.
			return data.Voucher{}, false, false, fmt.Errorf("voucher %q refused by primary: %w", voucherID, data.ErrVoucherNotMultiPurpose)
		case syncVoucherErrAmountMismatch:
			// Not reachable from this repo's own client (a given sale id
			// always carries the same amount across retries) — a definitive
			// refusal, not a fallback, precisely because it can only mean a
			// caller is claiming something inconsistent with what the
			// primary already committed (independent review finding).
			return data.Voucher{}, false, false, fmt.Errorf("voucher %q retried at a different amount than the primary already recorded: %w", voucherID, data.ErrVoucherRedemptionAmountMismatch)
		}
		logging.L().Debugf("voucher proxy: primary refused reserve %s for sale %s with unrecognised reason %q — using local", logging.MaskVoucher(voucherID), saleID, out.Error)
		return data.Voucher{}, false, false, nil
	default:
		logging.L().Debugf("voucher proxy: primary answered %s on reserve %s for sale %s — using local", resp.Status, voucherID, saleID)
		return data.Voucher{}, false, false, nil
	}
}

// releaseVoucherOnPrimary POSTs /api/sync/vouchers/{id}/release with
// {sale_id} (ADR-0084 Decision 3) — best-effort: it never returns an error
// the caller must handle, same "never unwinds further" shape as
// voucherRedeemWriteThrough's own mirror-failure handling. Any failure is
// logged at Warn (so it lands on the Problems panel, same plumbing as
// warnIfVoucherOverdrawnReason), because a reservation that could not be
// released is exactly the accepted residual-risk shape ADR-0084 Decision 4
// names: a primary-side debit with no sale behind it, which needs a human
// to notice. The release itself is idempotent on the primary (no matching
// reservation is a 200 no-op), so it is safe to fire for a voucher whose
// reservation was refused or never attempted.
//
// Deliberately detached from the request's cancellation
// (context.WithoutCancel) but still bounded by the client's own timeout: a
// cashier navigating away from a failing tender must not also strand the
// primary's reservation.
func releaseVoucherOnPrimary(ctx context.Context, d *common.Deps, client *http.Client, voucherID, saleID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), client.Timeout)
	defer cancel()
	resp, isReplica, err := postVoucherActionOnPrimary(ctx, d, client, voucherID, "release", voucherReleaseRequest{SaleID: saleID})
	if !isReplica {
		return
	}
	if err != nil {
		logging.L().Warnf("voucher reservation release failed: %q for sale %s could not reach the primary (%v) — the primary may hold a debit with no sale behind it (ADR-0084 Decision 4)", logging.MaskVoucher(voucherID), saleID, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logging.L().Warnf("voucher reservation release failed: %q for sale %s — primary answered %s — the primary may hold a debit with no sale behind it (ADR-0084 Decision 4)", logging.MaskVoucher(voucherID), saleID, resp.Status)
	}
}

// releaseReservedVouchers releases every voucher completeTender reserved
// during one tender attempt, once that attempt has failed — best-effort,
// same as the underlying call, so a failure on one never stops the rest.
func releaseReservedVouchers(ctx context.Context, d *common.Deps, voucherIDs []string, saleID string) {
	for _, id := range voucherIDs {
		releaseVoucherOnPrimary(ctx, d, voucherProxyClient, id, saleID)
	}
}

// voucherRedeemWriteThrough is THE redemption pre-step completeTender runs
// for every tracked voucher payment, right before pos.CompleteSale, under
// the sale id that sale will be persisted with.
//
//   - Primary reachable and knows the voucher: RESERVED there
//     (reserveVoucherOnPrimary) — the primary's guarded debit is the one
//     shared serialization point, so a definitive refusal
//     (data.ErrVoucherNotActive / data.ErrVoucherInsufficientBalance) is
//     returned as-is and the caller must abort the tender with it, never
//     fall back to a local attempt against a voucher this till may not even
//     have a row for. On success, the PRE-debit snapshot is mirrored into
//     this till's own local vouchers row via EnsureVoucherLocalRow (a no-op
//     if a local row already exists — never clobbers this till's own
//     more-recent view), and preauthorized=true tells the caller to set this
//     payment's VoucherPreauthorized so its LOCAL debit (inside
//     pos.CompleteSale) is forced through against that starting balance
//     rather than failing closed on ErrVoucherNotFound for a voucher issued
//     elsewhere. The caller is responsible for releasing this reservation
//     (releaseReservedVouchers) if the tender fails after this point.
//   - Primary reachable but doesn't know the voucher (404), not a replica,
//     or any failure reaching it: preauthorized=false, err=nil — the caller
//     proceeds exactly as it did before #1668 (today's local-only
//     validation, offline-first unchanged).
//   - maybeReserved=true (transport failure after the request went out, or
//     a 200 whose body was lost — see reserveVoucherOnPrimary): also
//     preauthorized=false, err=nil, so THIS payment still falls back to
//     local-only exactly as above — but the caller must still treat the
//     voucher as possibly-reserved for release purposes. Propagated as-is
//     rather than resolved here, since only completeTender's loop knows
//     the full set of vouchers a failed tender needs to unwind.
func voucherRedeemWriteThrough(ctx context.Context, d *common.Deps, repo *data.POSRepo, voucherID string, amountMinor int64, saleID string) (preauthorized, maybeReserved bool, err error) {
	primaryV, reserved, maybeReserved, err := reserveVoucherOnPrimary(ctx, d, voucherProxyClient, voucherID, saleID, amountMinor)
	if err != nil {
		return false, false, err
	}
	if !reserved {
		return false, maybeReserved, nil
	}
	if mirrorErr := repo.EnsureVoucherLocalRow(ctx, nil, primaryV); mirrorErr != nil {
		// Best-effort: if the local mirror insert somehow fails, the
		// imminent local DebitVoucherForRedemption(force=true) call will
		// simply fail closed with ErrVoucherNotFound (no local row exists),
		// aborting the WHOLE sale — and completeTender then releases this
		// reservation on the primary along with any other, so nothing is
		// left orphaned. A local DB unable to take one INSERT OR IGNORE
		// right now is a till that cannot complete ANY sale, voucher or
		// not. Logged, never silently treated as if the mirror had
		// succeeded.
		logging.L().Debugf("voucher proxy: local mirror of primary-reserved %s failed: %v", logging.MaskVoucher(voucherID), mirrorErr)
	}
	return true, false, nil
}

// voucherTenderPrecheck refuses a tender whose tracked voucher leg the sale
// would refuse anyway (unknown, void, spent, single-purpose, balance below
// the leg), BEFORE any payment plugin is asked to authorize: in a voucher +
// card split the card was otherwise charged and then sent back
// (ut-docs#8655). Read-only: nothing is reserved or debited here.
//
// It asks what the tender itself will be answered by. On an additional till
// with the main till reachable that is the main till's row (GET, the same
// lookup Check balance uses), because the reservation further down is decided
// there and this till may hold no row, or a stale one, for a voucher sold
// elsewhere. Not a replica, the main till unreachable, or the main till not
// knowing the voucher (one issued here, not yet journaled up): this till's
// own row, exactly what pos.CompleteSale then validates (offline-first).
//
// An early copy, never a replacement: the voucher can be spent between this
// read and the commit. The reservation on the main till and
// DebitVoucherForRedemption inside the sale still decide, and a refusal there
// is what completeTender's captured-leg reversal is for.
//
// Run only when the tender also has a leg that can move money outside the
// till (anything that is neither a tracked voucher nor cash). A voucher-only
// or voucher + cash tender charges nobody before the reservation decides, and
// on an additional till whose main till is down the extra lookup would cost a
// second timeout for nothing.
func voucherTenderPrecheck(ctx context.Context, d *common.Deps, repo *data.POSRepo, payments []pos.PaymentInput) error {
	vouchers, chargeable := false, false
	for _, p := range payments {
		if strings.TrimSpace(p.VoucherID) != "" {
			vouchers = true
		}
	}
	if !vouchers {
		return nil
	}
	cashIDs, err := repo.CashMethodIDs(ctx)
	if err != nil {
		return err
	}
	for _, p := range payments {
		if strings.TrimSpace(p.VoucherID) == "" && !cashIDs[p.MethodID] {
			chargeable = true
		}
	}
	if !chargeable {
		return nil
	}
	for _, p := range payments {
		id := strings.TrimSpace(p.VoucherID)
		if id == "" {
			continue
		}
		v, _, outcome := lookupVoucherOnPrimary(ctx, d, voucherProxyClient, id)
		if outcome == primaryLookupAnswered {
			// A main till from before single-purpose vouchers sends no
			// purpose: every voucher it holds is multi-purpose.
			if v.Purpose == "" {
				v.Purpose = data.VoucherPurposeMulti
			}
		} else {
			local, err := repo.GetVoucherBalance(ctx, nil, id)
			if err != nil {
				return err
			}
			v = local
		}
		if err := data.CheckVoucherRedeemable(v, p.Amount.Minor()); err != nil {
			return err
		}
	}
	return nil
}

// errVoucherPrimaryUnreachable is adjustVoucherOnPrimary's "definitely
// not applied": the request never left this till (the connection was
// refused, the main till's name didn't resolve, the dial failed or timed
// out) or the main till answered with a clean refusal this version doesn't
// know (a 4xx — every 4xx path on /adjust returns before its commit). A
// manager correction on an additional till is then REFUSED, never applied
// locally only (ut-docs#4253): a correction is a deliberate back-office
// change to the shop-wide liability, not a sale, so offline-first does not
// apply, and a local-only correction would silently diverge from the main
// till's ledger with nothing to ever reconcile it.
var errVoucherPrimaryUnreachable = errors.New("main till unreachable for voucher correction")

// errVoucherPrimaryUnknown is adjustVoucherOnPrimary's "maybe applied"
// (review MAJOR-2): the request was sent but no usable answer came back — a
// timeout after sending, a lost or unreadable response, a 200 whose body
// doesn't decode, or a 5xx. The main till may already have committed the
// correction, so the manager is told to reload and check the history
// rather than that nothing changed. Nothing is mirrored locally.
var errVoucherPrimaryUnknown = errors.New("main till did not confirm the voucher correction")

// errVoucherRequestNotSent marks a postVoucherActionOnPrimary failure that
// happened before the request was built (so it can't have been sent).
var errVoucherRequestNotSent = errors.New("voucher request not sent")

// voucherRequestNeverSent reports whether a postVoucherActionOnPrimary
// transport error proves the request never reached the main till: it
// failed before sending, or while dialing (refused, DNS, dial timeout —
// net/http wraps all of these in a *net.OpError with Op "dial"). Anything
// else (a write/read error, a response-header timeout) is ambiguous.
func voucherRequestNeverSent(err error) bool {
	if errors.Is(err, errVoucherRequestNotSent) || errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

// adjustVoucherOnPrimary POSTs /api/sync/vouchers/{id}/adjust (ut-docs#4253)
// and returns the main till's post-correction row. isReplica=false means
// this till is not a replica (apply locally). A definitive refusal comes
// back as its data sentinel; "the request never got there" as
// errVoucherPrimaryUnreachable; "sent, but no usable answer" as
// errVoucherPrimaryUnknown. The same adjustment id on a retry is
// idempotent on the primary (and a replay must carry the same request), so
// re-submitting the same form after an ambiguous failure never applies the
// correction twice — but the manager is told to check first, because a
// reloaded form mints a new id.
func adjustVoucherOnPrimary(ctx context.Context, d *common.Deps, client *http.Client, in data.VoucherAdjustment) (after data.Voucher, isReplica bool, err error) {
	resp, isReplica, err := postVoucherActionOnPrimary(ctx, d, client, in.VoucherID, "adjust", voucherAdjustRequest{
		AdjustmentID:         in.ID,
		ExpectedBalanceMinor: in.ExpectedBalanceMinor,
		NewBalanceMinor:      in.NewBalanceMinor,
		Reason:               in.Reason,
		Actor:                in.ActorUserID,
	})
	if !isReplica {
		return data.Voucher{}, false, nil
	}
	if err != nil {
		if voucherRequestNeverSent(err) {
			logging.L().Infof("voucher correction %s: main till unreachable: %v", logging.MaskVoucher(in.VoucherID), err)
			return data.Voucher{}, true, errVoucherPrimaryUnreachable
		}
		logging.L().Warnf("voucher correction %s (%s): sent to the main till but no answer (%v) — it may or may not have been applied there", logging.MaskVoucher(in.VoucherID), in.ID, err)
		return data.Voucher{}, true, errVoucherPrimaryUnknown
	}
	defer resp.Body.Close()
	var out struct {
		Data  *syncVoucherRow `json:"data"`
		Error any             `json:"error"`
	}
	decodeErr := json.NewDecoder(resp.Body).Decode(&out)
	reason, _ := out.Error.(string)
	switch {
	case resp.StatusCode == http.StatusOK && decodeErr == nil && out.Data != nil:
		return voucherFromSyncRow(*out.Data), true, nil
	case resp.StatusCode == http.StatusNotFound:
		return data.Voucher{}, true, fmt.Errorf("voucher %q on the main till: %w", in.VoucherID, data.ErrVoucherNotFound)
	case reason == syncVoucherErrBalanceChanged:
		return data.Voucher{}, true, fmt.Errorf("voucher %q on the main till: %w", in.VoucherID, data.ErrVoucherBalanceChanged)
	case reason == syncVoucherErrAdjustmentNoChange:
		return data.Voucher{}, true, fmt.Errorf("voucher %q on the main till: %w", in.VoucherID, data.ErrVoucherAdjustmentNoChange)
	case reason == syncVoucherErrNotActive:
		return data.Voucher{}, true, fmt.Errorf("voucher %q on the main till: %w", in.VoucherID, data.ErrVoucherNotActive)
	case reason == syncVoucherErrNotMultiPurpose:
		return data.Voucher{}, true, fmt.Errorf("voucher %q on the main till: %w", in.VoucherID, data.ErrVoucherNotMultiPurpose)
	case reason == syncVoucherErrAdjustmentInvalid:
		return data.Voucher{}, true, fmt.Errorf("voucher %q on the main till: %w", in.VoucherID, data.ErrVoucherAdjustmentInvalid)
	case reason == syncVoucherErrAdjustmentReason:
		return data.Voucher{}, true, fmt.Errorf("voucher %q on the main till: %w", in.VoucherID, data.ErrVoucherAdjustmentReason)
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		// Every 4xx path on /adjust (bad body, unauthorized, an unknown
		// refusal from a newer main till) returns before its commit.
		logging.L().Warnf("voucher correction %s: main till refused with %s (%v) — nothing applied", logging.MaskVoucher(in.VoucherID), resp.Status, out.Error)
		return data.Voucher{}, true, errVoucherPrimaryUnreachable
	}
	logging.L().Warnf("voucher correction %s (%s): main till answered %s (%v) — it may or may not have been applied there", logging.MaskVoucher(in.VoucherID), in.ID, resp.Status, out.Error)
	return data.Voucher{}, true, errVoucherPrimaryUnknown
}

// mirrorVoucherAdjustmentLocally brings this replica's local row to the
// main till's post-correction balance after the main till accepted the
// correction (ut-docs#4253), in one local transaction, under the SAME
// adjustment id (so a re-submitted form is a no-op here too).
//
// The local ledger row records the delta against THIS till's own prior
// balance (primary.Balance − local balance), not the main till's delta.
// Why: every till's voucher_transactions must explain that till's own
// balance column — the history page and this till's Z report read it — and
// a local mirror can lag the main till (a redemption made elsewhere).
// Recording the primary's delta would leave local history not adding up to
// the local balance it now shows. A voucher this till has never seen is
// first mirrored at its pre-correction state (balance = the expected
// balance the main till just matched), so its local delta equals the main
// till's. A local row already at the target balance needs no row at all.
func mirrorVoucherAdjustmentLocally(ctx context.Context, d *common.Deps, repo *data.POSRepo, in data.VoucherAdjustment, primaryAfter data.Voucher) error {
	tx, err := d.Db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	seed := primaryAfter
	seed.BalanceMinor = in.ExpectedBalanceMinor
	seed.Status = "active"
	if seed.BalanceMinor == 0 {
		seed.Status = "redeemed"
	}
	if err := repo.EnsureVoucherLocalRow(ctx, tx, seed); err != nil {
		return err
	}
	// The main till already validated the correction: the mirror sets the
	// local row to its result with no local range/purpose/status checks
	// (review MINOR-1 — a stale local void or single-purpose row must not
	// make the mirror fail).
	if err := repo.MirrorVoucherAdjustment(ctx, tx, in.VoucherID, in.ID, primaryAfter.BalanceMinor, in.Reason, in.ActorUserID, in.Now); err != nil {
		return err
	}
	return tx.Commit()
}
