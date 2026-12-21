package cloudsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/logging"
)

// Till-side producer for the customers a paid shop holds in the cloud
// (ADR-0276, ADR-0255 class 1): POST {EndpointURL}/v1/stores/customers by
// the MAIN till only. The cloud seals `fields` whole (it is all personal
// data); this file never logs a row. customers.rev / sync_state are the
// queue (a row is pending until the cloud accepted its current rev); an
// erased customer rides customer_cloud_tombstones and is sent first, so a
// stale upload can never bring a person back.

const customersCloudPath = "/v1/stores/customers"

// customersCloudClass is the schedule: a round every 2 minutes (customers are
// few, and a my. edit is waiting for the till's re-upload).
var customersCloudClass = newHeldClass("customers", customersCloudPath, 2*time.Minute)

// CustomerCloudRow is one customer on the wire.
type CustomerCloudRow struct {
	CustomerID string         `json:"customer_id"`
	Rev        int            `json:"rev"`
	Deleted    bool           `json:"deleted"`
	Erased     bool           `json:"erased"`
	Fields     map[string]any `json:"fields,omitempty"`
}

type customersCloudBatch struct {
	StoreID string             `json:"store_id"`
	Rows    []CustomerCloudRow `json:"rows"`
}

// pushCustomersCloud uploads erasures first, then the customers the cloud
// does not hold in their current form. Called from Tick's primary-only block;
// never returns an error. A round with nothing pending sends nothing;
// otherwise it probes first (heldProbeOK) and reads no customer before the
// cloud said the class is on.
func pushCustomersCloud(ctx context.Context, cfg *config.Config, db *sql.DB) {
	now := time.Now()
	if !customersCloudClass.begin(now) {
		return
	}
	repo := data.NewPOSRepo(db)
	refusedBefore := now.Add(-heldRefusedRetry)
	if has, err := repo.CustomersCloudHasPending(ctx, refusedBefore); err != nil || !has {
		if err != nil {
			logging.L().Warnf("cloudsync: customers: pending: %v", err)
		}
		return
	}
	storeID := enroll.Effective(cfg).Marketplace.StoreID
	if !heldProbeOK(ctx, cfg, customersCloudClass, storeID, now) {
		return
	}
	sent := 0
	for round := 0; round < heldRoundBatches; round++ {
		ids, err := repo.CustomerTombstonesPendingSince(ctx, heldBatchRows, refusedBefore)
		if err != nil {
			logging.L().Warnf("cloudsync: customers: tombstones: %v", err)
			return
		}
		if len(ids) == 0 {
			break
		}
		rows := make([]CustomerCloudRow, len(ids))
		for i, id := range ids {
			rows[i] = CustomerCloudRow{CustomerID: id, Deleted: true, Erased: true}
		}
		accepted, refused, stop := sendCustomersSplit(ctx, cfg, storeID, rows, now)
		if err := repo.MarkCustomerTombstonesSent(ctx, accepted, now); err != nil {
			logging.L().Warnf("cloudsync: customers: record tombstones: %v", err)
			return
		}
		if err := repo.MarkCustomerTombstonesRefused(ctx, refused, now); err != nil {
			logging.L().Warnf("cloudsync: customers: record tombstones: %v", err)
			return
		}
		sent += len(accepted)
		if stop {
			return
		}
	}
	for round := 0; round < heldRoundBatches; round++ {
		pending, err := repo.CustomersCloudPendingSince(ctx, heldBatchRows, refusedBefore)
		if err != nil {
			logging.L().Warnf("cloudsync: customers: list: %v", err)
			return
		}
		if len(pending) == 0 {
			break
		}
		var rows []CustomerCloudRow
		revs := map[string]int{}
		size := 0
		for _, p := range pending {
			row := CustomerCloudRow{CustomerID: p.CustomerID, Rev: p.Rev, Fields: p.Fields}
			b, _ := json.Marshal(row)
			if len(rows) > 0 && size+len(b) > heldBatchBytes {
				break
			}
			size += len(b)
			rows = append(rows, row)
			revs[p.CustomerID] = p.Rev
		}
		accepted, refused, stop := sendCustomersSplit(ctx, cfg, storeID, rows, now)
		marks := func(ids []string) []data.CustomerCloudMark {
			out := make([]data.CustomerCloudMark, len(ids))
			for i, id := range ids {
				out[i] = data.CustomerCloudMark{CustomerID: id, Rev: revs[id]}
			}
			return out
		}
		if err := repo.MarkCustomersCloudSent(ctx, marks(accepted)); err != nil {
			logging.L().Warnf("cloudsync: customers: record: %v", err)
			return
		}
		if err := repo.MarkCustomersCloudRefused(ctx, marks(refused), now); err != nil {
			logging.L().Warnf("cloudsync: customers: record: %v", err)
			return
		}
		sent += len(accepted)
		if stop || len(accepted)+len(refused) == 0 {
			break
		}
	}
	if sent > 0 {
		logging.L().Infof("cloudsync: customers pushed (%d rows)", sent)
	}
}

// customersOutcome is how the cloud answered one customers batch.
type customersOutcome int

const (
	customersAnswered customersOutcome = iota
	customersStop
	customersRefused
)

func postCustomers(ctx context.Context, cfg *config.Config, storeID string, rows []CustomerCloudRow, now time.Time) (heldAnswer, customersOutcome) {
	body, err := json.Marshal(customersCloudBatch{StoreID: storeID, Rows: rows})
	if err != nil {
		return heldAnswer{}, customersStop
	}
	ans, err := postHeldBatch(ctx, cfg, customersCloudClass, body)
	if err == nil {
		return ans, customersAnswered
	}
	switch classifyHeld(err) {
	case heldPaused:
		customersCloudClass.pause(now, heldPauseOff)
		logHeldPause(customersCloudClass, err)
		return heldAnswer{}, customersStop
	case heldRefusedRows:
		return heldAnswer{}, customersRefused
	}
	logging.L().Warnf("cloudsync: customers upload failed (will retry): %v", err)
	return heldAnswer{}, customersStop
}

// sendCustomersSplit posts rows and sorts their ids into accepted (held) and
// refused (retried after heldRefusedRetry, never held). A refused batch is
// retried row by row so one bad customer never wedges the others; when every
// row of a split batch is refused the class pauses and nothing is sorted.
// stop = end the round. Ids and codes only reach a log, never a value.
func sendCustomersSplit(ctx context.Context, cfg *config.Config, storeID string, rows []CustomerCloudRow, now time.Time) (accepted, refused []string, stop bool) {
	sortAnswer := func(rs []CustomerCloudRow, ans heldAnswer) {
		rej := ans.rejectedIDs()
		for _, r := range rs {
			if rej[r.CustomerID] {
				refused = append(refused, r.CustomerID)
			} else {
				accepted = append(accepted, r.CustomerID)
			}
		}
	}
	ans, out := postCustomers(ctx, cfg, storeID, rows, now)
	switch out {
	case customersAnswered:
		sortAnswer(rows, ans)
		return accepted, refused, false
	case customersStop:
		return nil, nil, true
	}
	if len(rows) == 1 {
		return nil, []string{rows[0].CustomerID}, false
	}
	var split []string
	for i := range rows {
		one, o := postCustomers(ctx, cfg, storeID, rows[i:i+1], now)
		switch o {
		case customersAnswered:
			sortAnswer(rows[i:i+1], one)
		case customersStop:
			return accepted, nil, true
		case customersRefused:
			split = append(split, rows[i].CustomerID)
		}
	}
	if len(split) == len(rows) {
		customersCloudClass.pause(now, heldPauseOff)
		logging.L().Warnf("cloudsync: customers: every row of a batch refused, paused for an hour")
		return nil, nil, true
	}
	if len(split) > 0 {
		logging.L().Warnf("cloudsync: customers: %d row(s) refused, retried later", len(split))
	}
	return accepted, append(refused, split...), false
}
