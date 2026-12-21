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
// (ADR-0275, ADR-0255 class 1): POST {EndpointURL}/v1/stores/customers by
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
// never returns an error.
func pushCustomersCloud(ctx context.Context, cfg *config.Config, db *sql.DB) {
	now := time.Now()
	if !customersCloudClass.begin(now) {
		return
	}
	storeID := enroll.Effective(cfg).Marketplace.StoreID
	repo := data.NewPOSRepo(db)
	sent := 0
	for round := 0; round < heldRoundBatches; round++ {
		ids, err := repo.CustomerTombstonesPending(ctx, heldBatchRows)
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
		ok, stop := sendCustomersBatch(ctx, cfg, storeID, rows)
		if !ok {
			if stop {
				return
			}
			break
		}
		if err := repo.MarkCustomerTombstonesSent(ctx, ids, now); err != nil {
			logging.L().Warnf("cloudsync: customers: record tombstones: %v", err)
			return
		}
		sent += len(ids)
	}
	for round := 0; round < heldRoundBatches; round++ {
		pending, err := repo.CustomersCloudPending(ctx, heldBatchRows)
		if err != nil {
			logging.L().Warnf("cloudsync: customers: list: %v", err)
			return
		}
		if len(pending) == 0 {
			break
		}
		var rows []CustomerCloudRow
		var marks []data.CustomerCloudMark
		size := 0
		for _, p := range pending {
			row := CustomerCloudRow{CustomerID: p.CustomerID, Rev: p.Rev, Fields: p.Fields}
			b, _ := json.Marshal(row)
			if len(rows) > 0 && size+len(b) > heldBatchBytes {
				break
			}
			size += len(b)
			rows = append(rows, row)
			marks = append(marks, data.CustomerCloudMark{CustomerID: p.CustomerID, Rev: p.Rev})
		}
		ok, stop := sendCustomersBatch(ctx, cfg, storeID, rows)
		if !ok {
			if stop {
				return
			}
			// The cloud refused this batch's content: stamp the rows one by
			// one so a single bad customer never wedges the others.
			for i := range rows {
				if one, st := sendCustomersBatch(ctx, cfg, storeID, rows[i:i+1]); st {
					return
				} else if !one {
					logging.L().Warnf("cloudsync: customers: row refused, skipping until it changes")
				}
				if err := repo.MarkCustomersCloudSent(ctx, marks[i:i+1]); err != nil {
					logging.L().Warnf("cloudsync: customers: record: %v", err)
					return
				}
				sent++
			}
			continue
		}
		if err := repo.MarkCustomersCloudSent(ctx, marks); err != nil {
			logging.L().Warnf("cloudsync: customers: record: %v", err)
			return
		}
		sent += len(rows)
	}
	if sent > 0 {
		logging.L().Infof("cloudsync: customers pushed (%d rows)", sent)
	}
}

// sendCustomersBatch posts one batch. ok = the cloud answered for it; stop =
// end the whole round (paused, outage). !ok && !stop = the content was
// refused.
func sendCustomersBatch(ctx context.Context, cfg *config.Config, storeID string, rows []CustomerCloudRow) (ok, stop bool) {
	body, err := json.Marshal(customersCloudBatch{StoreID: storeID, Rows: rows})
	if err != nil {
		return false, true
	}
	ans, err := postHeldBatch(ctx, cfg, customersCloudClass, storeID, body)
	if err != nil {
		switch classifyHeld(err) {
		case heldPaused:
			customersCloudClass.pause(time.Now(), heldPauseOff)
			logHeldPause(customersCloudClass, err)
			return false, true
		case heldRefusedRows:
			return false, false
		}
		logging.L().Warnf("cloudsync: customers upload failed (will retry): %v", err)
		return false, true
	}
	if n := len(ans.Rejected); n > 0 {
		logging.L().Warnf("cloudsync: customers: %d row(s) refused by the cloud", n) // ids and codes only, never a value
	}
	return true, false
}
