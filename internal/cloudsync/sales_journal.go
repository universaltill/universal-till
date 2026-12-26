package cloudsync

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/cardslip"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/logging"
)

// Till-side producer for the cloud sales journal (ADR-0276, ADR-0255 class
// 6): every sale, return and void of a paid Shop-and-up shop, line by line,
// POSTed to {EndpointURL}/v1/stores/sales-journal by the MAIN till only
// (a replica's sales are journaled onto it with their till_id, so the main
// till holds the shop's whole journal). Append-only on the cloud side: the
// sales rows are the queue and sales_journal_uploads records what the cloud
// accepted, so a till offline for weeks back-fills in chunks, oldest first,
// when it reconnects (heldRoundBatches batches per round). The sale path
// never waits for this: it runs on the sync tick, logged and never returned.

const salesJournalPath = "/v1/stores/sales-journal"

// salesJournalClass is the journal's schedule: a round every 5 minutes.
var salesJournalClass = newHeldClass("sales journal", salesJournalPath, 5*time.Minute)

// JournalSale is one sales-journal row on the wire: ADR-0155 §3's allow-list
// (the same fields as the on-demand sale detail) plus the return link and
// the customer reference. Payment references and structured card fields,
// voucher and user ids and per-line staff never travel; the slip text does,
// behind cardslip (ADR-0276 Amendment 2026-12-24)
// (TestJournalSaleClassifiesEverySaleDetailField pins that).
type JournalSale struct {
	SaleID             string               `json:"sale_id"`
	Rev                int                  `json:"rev"`
	ReceiptNo          string               `json:"receipt_no"`
	DisplayNo          string               `json:"display_no"`
	CreatedAt          string               `json:"created_at"`
	Status             string               `json:"status"`
	SaleType           string               `json:"sale_type"`
	OriginalSaleID     string               `json:"original_sale_id"`
	OrderType          string               `json:"order_type"`
	TableLabel         string               `json:"table_label"`
	Currency           string               `json:"currency"`
	SubtotalMinor      int64                `json:"subtotal_minor"`
	DiscountTotalMinor int64                `json:"discount_total_minor"`
	TaxTotalMinor      int64                `json:"tax_total_minor"`
	ServiceChargeMinor int64                `json:"service_charge_minor"`
	TotalMinor         int64                `json:"total_minor"`
	TillID             string               `json:"till_id"`
	RegisterID         string               `json:"register_id"`
	RegisterName       string               `json:"register_name"`
	CashierName        string               `json:"cashier_name"`
	CustomerID         string               `json:"customer_id"`
	Lines              []JournalSaleLine    `json:"lines"`
	Payments           []JournalSalePayment `json:"payments"`
}

// JournalSaleLine is one line of a JournalSale.
type JournalSaleLine struct {
	Name              string   `json:"name"`
	SKU               string   `json:"sku"`
	ItemID            string   `json:"item_id"`
	VariantID         string   `json:"variant_id"`
	Qty               float64  `json:"qty"`
	UnitPriceMinor    int64    `json:"unit_price_minor"`
	LineDiscountMinor int64    `json:"line_discount_minor"`
	TaxRateBP         int      `json:"tax_rate_bp"`
	TaxMinor          int64    `json:"tax_minor"`
	LineTotalMinor    int64    `json:"line_total_minor"`
	Modifiers         []string `json:"modifiers"`
	OrderType         string   `json:"order_type"`
}

// JournalSalePayment is one payment of a JournalSale.
type JournalSalePayment struct {
	Method           string `json:"method"`
	AmountMinor      int64  `json:"amount_minor"`
	ChangeGivenMinor int64  `json:"change_given_minor"`
	TipMinor         int64  `json:"tip_minor"`
	// ReceiptText is the card slip as the till printed it, only when
	// cardslip.Shareable lets it travel (ADR-0276 Amendment 2026-12-24).
	// omitempty is load-bearing: a payment without a slip encodes exactly
	// as before the field existed, so a held sale's hash does not move.
	ReceiptText string `json:"receipt_text,omitempty"`
}

// journalSaleOf maps a sale onto the journal row, field by field — never by
// marshalling s (data.SaleDetail is the LAN journal contract and carries
// what the cloud must never see). A return's header totals are negative,
// as in ADR-0155; created_at is RFC 3339 UTC. withheld counts the payments
// whose slip did not pass cardslip.Shareable and travel without it; the
// caller logs that count, never the text.
func journalSaleOf(s data.SaleDetail, p data.SaleProvenance, x data.SalesJournalExtras) (row JournalSale, withheld int) {
	refund := s.SaleType == "return"
	signed := func(v int64) int64 {
		if refund && v > 0 {
			return -v
		}
		return v
	}
	created := ""
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(s.CreatedAt)); err == nil {
		created = t.UTC().Format(time.RFC3339)
	}
	out := JournalSale{
		SaleID: s.ID, ReceiptNo: s.ReceiptNo, DisplayNo: s.DisplayNo, CreatedAt: created,
		Status: s.Status, SaleType: s.SaleType, OriginalSaleID: x.OriginalSaleID,
		OrderType: s.OrderType, TableLabel: s.TableLabel, Currency: s.Currency,
		SubtotalMinor: signed(s.Subtotal), DiscountTotalMinor: signed(s.DiscountTotal),
		TaxTotalMinor: signed(s.TaxTotal), ServiceChargeMinor: signed(s.ServiceCharge),
		TotalMinor: signed(s.Total),
		TillID:     p.TillID, RegisterID: s.RegisterID, RegisterName: p.RegisterName,
		CashierName: p.CashierName, CustomerID: x.CustomerID,
		Lines:    make([]JournalSaleLine, 0, len(s.Lines)),
		Payments: make([]JournalSalePayment, 0, len(s.Payments)),
	}
	for _, l := range s.Lines {
		out.Lines = append(out.Lines, JournalSaleLine{
			Name: l.Name, SKU: l.SKU, ItemID: l.ItemID, VariantID: l.VariantID, Qty: l.Qty,
			UnitPriceMinor: l.UnitPrice, LineDiscountMinor: l.LineDiscount, TaxRateBP: l.TaxRateBP,
			TaxMinor: l.TaxAmount, LineTotalMinor: l.LineTotal,
			Modifiers: append([]string{}, l.Modifiers...), OrderType: l.OrderType,
		})
	}
	for _, pm := range s.Payments {
		slip, ok := cardslip.Shareable(pm.ReceiptText)
		if !ok && pm.ReceiptText != "" {
			withheld++
		}
		out.Payments = append(out.Payments, JournalSalePayment{
			Method: pm.Method, AmountMinor: pm.Amount, ChangeGivenMinor: pm.ChangeGiven, TipMinor: pm.TipAmount,
			ReceiptText: slip,
		})
	}
	return out, withheld
}

type journalBatch struct {
	StoreID string        `json:"store_id"`
	Rows    []JournalSale `json:"rows"`
}

// journalQueued is a built row waiting in a batch, with what to record once
// the cloud answered.
type journalQueued struct {
	row  JournalSale
	hash string
	fp   string
	size int
	// gone: the pending sale no longer exists (skipped, never recorded).
	gone bool
}

// pushSalesJournal uploads the sales the cloud does not hold yet, or holds
// in an older form. Called from Tick's primary-only block; never returns an
// error: a failure is logged and the next round retries. A round with nothing
// pending sends nothing; otherwise it probes first (heldProbeOK) and reads no
// sale before the cloud said the class is on.
func pushSalesJournal(ctx context.Context, cfg *config.Config, db *sql.DB) {
	now := time.Now()
	if !salesJournalClass.begin(now) {
		return
	}
	repo := data.NewPOSRepo(db)
	refusedBefore := now.Add(-heldRefusedRetry)
	if has, err := repo.SalesJournalHasPending(ctx, refusedBefore); err != nil || !has {
		if err != nil {
			logging.L().Warnf("cloudsync: sales journal: pending: %v", err)
		}
		return
	}
	storeID := enroll.Effective(cfg).Marketplace.StoreID
	if !heldProbeOK(ctx, cfg, salesJournalClass, storeID, now) {
		return
	}
	sent := 0
	for round := 0; round < heldRoundBatches; round++ {
		pending, err := repo.SalesJournalPendingList(ctx, heldBatchRows, refusedBefore)
		if err != nil {
			logging.L().Warnf("cloudsync: sales journal: list: %v", err)
			return
		}
		if len(pending) == 0 {
			break
		}
		var batch []journalQueued
		bytesIn := 0
		unchanged := 0
		for _, p := range pending {
			q, ok, err := buildJournalRow(ctx, repo, p)
			if err != nil {
				logging.L().Warnf("cloudsync: sales journal: build %s: %v", p.SaleID, err)
				return
			}
			if !ok { // content equals what the cloud holds: only the fingerprint moved
				if q.gone {
					continue // the sale no longer exists: nothing to hold
				}
				if err := repo.RecordSalesJournalUpload(ctx, p.SaleID, p.Rev, p.Hash, p.SourceFP, now); err != nil {
					logging.L().Warnf("cloudsync: sales journal: record: %v", err)
					return
				}
				unchanged++
				continue
			}
			if len(batch) > 0 && (len(batch) >= heldBatchRows || bytesIn+q.size > heldBatchBytes) {
				break
			}
			batch = append(batch, q)
			bytesIn += q.size
		}
		if len(batch) == 0 {
			if unchanged == 0 {
				break
			}
			continue
		}
		n, stop := sendJournalBatch(ctx, cfg, repo, storeID, batch, now)
		sent += n
		if stop {
			break
		}
	}
	if sent > 0 {
		logging.L().Infof("cloudsync: sales journal pushed (%d sales)", sent)
	}
}

// buildJournalRow reads and maps one pending sale. ok is false when the
// mapped row is byte-identical to what the cloud holds (hash equal).
func buildJournalRow(ctx context.Context, repo *data.POSRepo, p data.SalesJournalPending) (journalQueued, bool, error) {
	detail, found, err := repo.GetSaleDetailByID(ctx, p.SaleID)
	if err != nil {
		return journalQueued{}, false, err
	}
	if !found {
		return journalQueued{gone: true}, false, nil
	}
	prov, _, err := repo.SaleProvenance(ctx, p.SaleID)
	if err != nil {
		return journalQueued{}, false, err
	}
	extras, err := repo.SalesJournalExtrasFor(ctx, p.SaleID)
	if err != nil {
		return journalQueued{}, false, err
	}
	row, withheld := journalSaleOf(detail, prov, extras)
	if withheld > 0 {
		// The sale id and the count only: the slip text is never logged.
		logging.L().Warnf("cloudsync: sales journal: sale %s: %d card slip(s) withheld (card-number guard, bound or control character)", p.SaleID, withheld)
	}
	body, err := json.Marshal(row) // Rev is 0 here: the hash is of the content alone
	if err != nil {
		return journalQueued{}, false, err
	}
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	if p.Rev > 0 && p.Hash == hash {
		return journalQueued{}, false, nil
	}
	row.Rev = p.Rev + 1
	return journalQueued{row: row, hash: hash, fp: p.SourceFP, size: len(body) + 16}, true, nil
}

// journalOutcome is how the cloud answered one journal batch.
type journalOutcome int

const (
	journalAnswered journalOutcome = iota // 2xx: accepted, duplicates, rejected ids
	journalStop                           // paused or retry later: end the round
	journalRefused                        // 400/413/422: the content was refused
)

func postJournal(ctx context.Context, cfg *config.Config, storeID string, batch []journalQueued, now time.Time) (heldAnswer, journalOutcome) {
	rows := make([]JournalSale, len(batch))
	for i, q := range batch {
		rows[i] = q.row
	}
	body, err := json.Marshal(journalBatch{StoreID: storeID, Rows: rows})
	if err != nil {
		logging.L().Warnf("cloudsync: sales journal: marshal: %v", err)
		return heldAnswer{}, journalStop
	}
	ans, err := postHeldBatch(ctx, cfg, salesJournalClass, body)
	if err == nil {
		return ans, journalAnswered
	}
	switch classifyHeld(err) {
	case heldPaused:
		salesJournalClass.pause(now, heldPauseOff)
		logHeldPause(salesJournalClass, err)
		return heldAnswer{}, journalStop
	case heldRefusedRows:
		return heldAnswer{}, journalRefused
	}
	logging.L().Warnf("cloudsync: sales journal upload failed (will retry): %v", err)
	return heldAnswer{}, journalStop
}

// recordJournalAnswer records an answered batch: a row the cloud rejected is
// marked refused (not held), every other row held at its rev.
func recordJournalAnswer(ctx context.Context, repo *data.POSRepo, batch []journalQueued, ans heldAnswer, now time.Time) (sent int, ok bool) {
	rejected := ans.rejectedIDs()
	for _, q := range batch {
		if rejected[q.row.SaleID] {
			logging.L().Warnf("cloudsync: sales journal: sale %s refused, retried later", q.row.SaleID)
			if err := repo.RecordSalesJournalRefused(ctx, q.row.SaleID, q.fp, now); err != nil {
				logging.L().Warnf("cloudsync: sales journal: record: %v", err)
				return sent, false
			}
			continue
		}
		if err := repo.RecordSalesJournalUpload(ctx, q.row.SaleID, q.row.Rev, q.hash, q.fp, now); err != nil {
			logging.L().Warnf("cloudsync: sales journal: record: %v", err)
			return sent, false
		}
		sent++
	}
	return sent, true
}

// sendJournalBatch posts one batch and records the ledger. stop is true when
// the round must end (pause, outage). A refused batch is retried row by row so
// one bad sale never wedges the queue behind it; a refused row is marked
// refused (retried after heldRefusedRetry), never held. When every row of a
// split batch is refused the refusal is about the shop or the format, not the
// rows: the class pauses and nothing is recorded.
func sendJournalBatch(ctx context.Context, cfg *config.Config, repo *data.POSRepo, storeID string, batch []journalQueued, now time.Time) (sent int, stop bool) {
	ans, out := postJournal(ctx, cfg, storeID, batch, now)
	switch out {
	case journalAnswered:
		n, ok := recordJournalAnswer(ctx, repo, batch, ans, now)
		return n, !ok
	case journalStop:
		return 0, true
	}
	if len(batch) == 1 {
		logging.L().Warnf("cloudsync: sales journal: sale %s refused, retried later", batch[0].row.SaleID)
		if err := repo.RecordSalesJournalRefused(ctx, batch[0].row.SaleID, batch[0].fp, now); err != nil {
			logging.L().Warnf("cloudsync: sales journal: record: %v", err)
			return 0, true
		}
		return 0, false
	}
	var refused []journalQueued
	for _, q := range batch {
		one, o := postJournal(ctx, cfg, storeID, []journalQueued{q}, now)
		switch o {
		case journalAnswered:
			n, ok := recordJournalAnswer(ctx, repo, []journalQueued{q}, one, now)
			sent += n
			if !ok {
				return sent, true
			}
		case journalStop:
			return sent, true
		case journalRefused:
			refused = append(refused, q)
		}
	}
	if len(refused) == len(batch) {
		salesJournalClass.pause(now, heldPauseOff)
		logging.L().Warnf("cloudsync: sales journal: every row of a batch refused, paused for an hour")
		return sent, true
	}
	for _, q := range refused {
		logging.L().Warnf("cloudsync: sales journal: sale %s refused, retried later", q.row.SaleID)
		if err := repo.RecordSalesJournalRefused(ctx, q.row.SaleID, q.fp, now); err != nil {
			logging.L().Warnf("cloudsync: sales journal: record: %v", err)
			return sent, true
		}
	}
	return sent, false
}
