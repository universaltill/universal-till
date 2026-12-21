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
	refusedBefore := now.Add(-heldRefusedRetry).UTC().Format(time.RFC3339)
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
		if held && prev.RefusedHash == hash && prev.RefusedAt >= refusedBefore {
			continue // refused in this form: wait for the back-off or a change
		}
		row.Rev = prev.Rev + 1
		queue = append(queue, promoQueued{row: row, hash: hash})
	}
	if len(queue) == 0 {
		return
	}
	// Probe first: no promotion leaves the till before the cloud said the
	// class is on for this shop (heldProbeOK).
	storeID := enroll.Effective(cfg).Marketplace.StoreID
	if !heldProbeOK(ctx, cfg, promotionsCloudClass, storeID, now) {
		return
	}
	sent := 0
	for len(queue) > 0 {
		n := len(queue)
		if n > heldBatchRows {
			n = heldBatchRows
		}
		batch := queue[:n]
		queue = queue[n:]
		accepted, refused, stop := sendPromotionsSplit(ctx, cfg, storeID, batch, now)
		for _, q := range accepted {
			if err := repo.RecordPromotionCloudUpload(ctx, q.row.Code, q.row.Rev, q.hash, now); err != nil {
				logging.L().Warnf("cloudsync: promotions: record: %v", err)
				return
			}
			sent++
		}
		for _, q := range refused {
			logging.L().Warnf("cloudsync: promotions: %s refused, retried later", q.row.Code)
			if err := repo.RecordPromotionCloudRefused(ctx, q.row.Code, q.hash, now); err != nil {
				logging.L().Warnf("cloudsync: promotions: record: %v", err)
				return
			}
		}
		if stop {
			break
		}
	}
	if sent > 0 {
		logging.L().Infof("cloudsync: promotions pushed (%d)", sent)
	}
}

// promotionsOutcome is how the cloud answered one promotions batch.
type promotionsOutcome int

const (
	promotionsAnswered promotionsOutcome = iota
	promotionsStop
	promotionsRefused
)

func postPromotions(ctx context.Context, cfg *config.Config, storeID string, batch []promoQueued, now time.Time) (heldAnswer, promotionsOutcome) {
	rows := make([]PromotionCloudRow, len(batch))
	for i, q := range batch {
		rows[i] = q.row
	}
	body, _ := json.Marshal(promotionsCloudBatch{StoreID: storeID, Rows: rows})
	ans, err := postHeldBatch(ctx, cfg, promotionsCloudClass, body)
	if err == nil {
		return ans, promotionsAnswered
	}
	switch classifyHeld(err) {
	case heldPaused:
		promotionsCloudClass.pause(now, heldPauseOff)
		logHeldPause(promotionsCloudClass, err)
		return heldAnswer{}, promotionsStop
	case heldRefusedRows:
		return heldAnswer{}, promotionsRefused
	}
	logging.L().Warnf("cloudsync: promotions upload failed (will retry): %v", err)
	return heldAnswer{}, promotionsStop
}

// sendPromotionsSplit posts a batch and sorts it into accepted (held) and
// refused (retried after heldRefusedRetry or when changed, never held). A
// refused batch is retried row by row; when every row of a split batch is
// refused the class pauses and nothing is sorted. stop = end the round.
func sendPromotionsSplit(ctx context.Context, cfg *config.Config, storeID string, batch []promoQueued, now time.Time) (accepted, refused []promoQueued, stop bool) {
	sortAnswer := func(qs []promoQueued, ans heldAnswer) {
		rej := ans.rejectedIDs()
		for _, q := range qs {
			if rej[q.row.Code] {
				refused = append(refused, q)
			} else {
				accepted = append(accepted, q)
			}
		}
	}
	ans, out := postPromotions(ctx, cfg, storeID, batch, now)
	switch out {
	case promotionsAnswered:
		sortAnswer(batch, ans)
		return accepted, refused, false
	case promotionsStop:
		return nil, nil, true
	}
	if len(batch) == 1 {
		return nil, batch, false
	}
	var split []promoQueued
	for i := range batch {
		one, o := postPromotions(ctx, cfg, storeID, batch[i:i+1], now)
		switch o {
		case promotionsAnswered:
			sortAnswer(batch[i:i+1], one)
		case promotionsStop:
			return accepted, nil, true
		case promotionsRefused:
			split = append(split, batch[i])
		}
	}
	if len(split) == len(batch) {
		promotionsCloudClass.pause(now, heldPauseOff)
		logging.L().Warnf("cloudsync: promotions: every row of a batch refused, paused for an hour")
		return nil, nil, true
	}
	return accepted, append(refused, split...), false
}
