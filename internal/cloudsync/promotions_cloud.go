package cloudsync

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/logging"
)

// Till-side producer for the promotions a paid shop holds in the cloud
// (ADR-0276, ADR-0255 class 3b): POST {EndpointURL}/v1/stores/promotions by
// the MAIN till only. Promotions are few, so every round reads them all,
// hashes the row it would send and sends only what differs from the ledger
// (promotions_cloud_uploads). Not personal data: customer_id is a reference.

const promotionsCloudPath = "/v1/stores/promotions"

// promotionsCloudClass is the schedule: a round every 2 minutes.
var promotionsCloudClass = newHeldClass("promotions", promotionsCloudPath, 2*time.Minute)

// PromotionCloudRow is one promotion on the wire. `deleted` is always false
// from a till (a promotion is deactivated, never deleted); the cloud keeps
// the field for the my. delete request, which the till applies as a
// deactivation.
type PromotionCloudRow struct {
	Code        string `json:"code"`
	Rev         int    `json:"rev"`
	Deleted     bool   `json:"deleted"`
	Type        string `json:"type"`
	Value       int64  `json:"value"`
	Description string `json:"description"`
	StartsAt    string `json:"starts_at"`
	EndsAt      string `json:"ends_at"`
	CustomerID  string `json:"customer_id"`
	IsActive    bool   `json:"is_active"`
}

type promotionsCloudBatch struct {
	StoreID string              `json:"store_id"`
	Rows    []PromotionCloudRow `json:"rows"`
}

type promoQueued struct {
	row  PromotionCloudRow
	hash string
}

func pushPromotionsCloud(ctx context.Context, cfg *config.Config, db *sql.DB) {
	now := time.Now()
	if !promotionsCloudClass.begin(now) {
		return
	}
	storeID := enroll.Effective(cfg).Marketplace.StoreID
	repo := data.NewPOSRepo(db)
	promos, err := repo.PromotionsForCloud(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: promotions: list: %v", err)
		return
	}
	ledger, err := repo.PromotionsCloudLedger(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: promotions: ledger: %v", err)
		return
	}
	var queue []promoQueued
	for _, p := range promos {
		row := PromotionCloudRow{Code: p.Code, Type: p.Type, Value: p.Value, Description: p.Description,
			StartsAt: p.StartsAt, EndsAt: p.EndsAt, CustomerID: p.CustomerID, IsActive: p.IsActive}
		b, _ := json.Marshal(row) // Rev 0: the hash is of the content alone
		sum := sha256.Sum256(b)
		hash := hex.EncodeToString(sum[:])
		prev, held := ledger[p.Code]
		if held && prev.Hash == hash {
			continue
		}
		row.Rev = prev.Rev + 1
		queue = append(queue, promoQueued{row: row, hash: hash})
	}
	sent := 0
	for len(queue) > 0 {
		n := len(queue)
		if n > heldBatchRows {
			n = heldBatchRows
		}
		batch := queue[:n]
		queue = queue[n:]
		rows := make([]PromotionCloudRow, len(batch))
		for i, q := range batch {
			rows[i] = q.row
		}
		body, _ := json.Marshal(promotionsCloudBatch{StoreID: storeID, Rows: rows})
		ans, err := postHeldBatch(ctx, cfg, promotionsCloudClass, storeID, body)
		if err != nil {
			switch classifyHeld(err) {
			case heldPaused:
				promotionsCloudClass.pause(now, heldPauseOff)
				logHeldPause(promotionsCloudClass, err)
			case heldRefusedRows:
				// Record the batch as delivered-for-good so one refused
				// promotion never blocks the rest; it is retried when it changes.
				logging.L().Warnf("cloudsync: promotions: batch refused, skipping until changed: %v", err)
				for _, q := range batch {
					_ = repo.RecordPromotionCloudUpload(ctx, q.row.Code, q.row.Rev, q.hash, now)
				}
				continue
			default:
				logging.L().Warnf("cloudsync: promotions upload failed (will retry): %v", err)
			}
			return
		}
		for _, q := range batch {
			if err := repo.RecordPromotionCloudUpload(ctx, q.row.Code, q.row.Rev, q.hash, now); err != nil {
				logging.L().Warnf("cloudsync: promotions: record: %v", err)
				return
			}
			sent++
		}
		for _, r := range ans.Rejected {
			logging.L().Warnf("cloudsync: promotions: %s refused (%s)", r.ID, r.Code)
		}
	}
	if sent > 0 {
		logging.L().Infof("cloudsync: promotions pushed (%d)", sent)
	}
}
