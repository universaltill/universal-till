package cloudsync

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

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
// the customer reference. Payment references, card-present fields, voucher
// and user ids and per-line staff never travel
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
}

// journalSaleOf maps a sale onto the journal row, field by field — never by
// marshalling s (data.SaleDetail is the LAN journal contract and carries
// what the cloud must never see). A return's header totals are negative,
// as in ADR-0155; created_at is RFC 3339 UTC.
func journalSaleOf(s data.SaleDetail, p data.SaleProvenance, x data.SalesJournalExtras) JournalSale {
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
		out.Payments = append(out.Payments, JournalSalePayment{
			Method: pm.Method, AmountMinor: pm.Amount, ChangeGivenMinor: pm.ChangeGiven, TipMinor: pm.TipAmount,
		})
	}
	return out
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
}

// pushSalesJournal uploads the sales the cloud does not hold yet, or holds
// in an older form. Called from Tick's primary-only block; never returns an
// error: a failure is logged and the next round retries.
func pushSalesJournal(ctx context.Context, cfg *config.Config, db *sql.DB) {
	now := time.Now()
	if !salesJournalClass.begin(now) {
		return
	}
	storeID := enroll.Effective(cfg).Marketplace.StoreID
	repo := data.NewPOSRepo(db)
	sent := 0
	for round := 0; round < heldRoundBatches; round++ {
		pending, err := repo.SalesJournalPendingList(ctx, heldBatchRows)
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
		return journalQueued{}, false, nil
	}
	prov, _, err := repo.SaleProvenance(ctx, p.SaleID)
	if err != nil {
		return journalQueued{}, false, err
	}
	extras, err := repo.SalesJournalExtrasFor(ctx, p.SaleID)
	if err != nil {
		return journalQueued{}, false, err
	}
	row := journalSaleOf(detail, prov, extras)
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

// sendJournalBatch posts one batch and records the ledger for every row the
// cloud answered for. stop is true when the round must end (pause, outage).
// A refused batch is retried row by row so one bad sale never wedges the
// queue behind it.
func sendJournalBatch(ctx context.Context, cfg *config.Config, repo *data.POSRepo, storeID string, batch []journalQueued, now time.Time) (sent int, stop bool) {
	rows := make([]JournalSale, len(batch))
	for i, q := range batch {
		rows[i] = q.row
	}
	body, err := json.Marshal(journalBatch{StoreID: storeID, Rows: rows})
	if err != nil {
		logging.L().Warnf("cloudsync: sales journal: marshal: %v", err)
		return 0, true
	}
	ans, err := postHeldBatch(ctx, cfg, salesJournalClass, storeID, body)
	if err != nil {
		switch classifyHeld(err) {
		case heldPaused:
			salesJournalClass.pause(now, heldPauseOff)
			logHeldPause(salesJournalClass, err)
			return 0, true
		case heldRefusedRows:
			if len(batch) > 1 {
				total := 0
				for _, q := range batch {
					n, s := sendJournalBatch(ctx, cfg, repo, storeID, []journalQueued{q}, now)
					total += n
					if s {
						return total, true
					}
				}
				return total, false
			}
			// A single sale the cloud refuses: record it so it is not
			// re-sent until it changes.
			logging.L().Warnf("cloudsync: sales journal: %s refused, skipping: %v", batch[0].row.SaleID, err)
			if rerr := repo.RecordSalesJournalUpload(ctx, batch[0].row.SaleID, batch[0].row.Rev, batch[0].hash, batch[0].fp, now); rerr != nil {
				logging.L().Warnf("cloudsync: sales journal: record: %v", rerr)
				return 0, true
			}
			return 0, false
		}
		logging.L().Warnf("cloudsync: sales journal upload failed (will retry): %v", err)
		return 0, true
	}
	// The cloud answered for the whole batch: accepted, duplicate or refused
	// for good (a rejected row is recorded too, so it is not re-sent unchanged).
	for _, q := range batch {
		if err := repo.RecordSalesJournalUpload(ctx, q.row.SaleID, q.row.Rev, q.hash, q.fp, now); err != nil {
			logging.L().Warnf("cloudsync: sales journal: record: %v", err)
			return sent, true
		}
		sent++
	}
	for _, r := range ans.Rejected {
		logging.L().Warnf("cloudsync: sales journal: sale %s refused (%s)", r.ID, r.Code)
	}
	return sent, false
}
