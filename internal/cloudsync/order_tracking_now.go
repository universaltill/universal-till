package cloudsync

// Order tracking, sent at once (ADR-0070 amendment 2026-12-24 (2),
// ut-docs#4238). A customer watching the cloud page must see "ready" within
// seconds, so a changed order does not wait for the two-minute check-in: it
// goes up on its own small call, holding only what changed.
//
// The loop sleeps on a channel, so an idle till makes no call and reads
// nothing. It never runs on the sale path; a change that does not get through
// is left to the check-in, which still compares the whole list.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pos"
)

// Variables only so that tests can shorten them.
var (
	// orderTrackingSettle collects the writes of one action (a sale, its
	// token, its stock) into one call.
	orderTrackingSettle = 250 * time.Millisecond
	// orderTrackingGap is the least time between two calls: a rush of taps
	// is combined. Half the cloud's budget per store (60 a minute).
	orderTrackingGap = 2 * time.Second
	// orderTrackingRetry is the first wait after a failed call; it doubles.
	orderTrackingRetry = 5 * time.Second
)

const (
	// orderTrackingRetries: after these the check-in delivers the change.
	orderTrackingRetries = 3
	// orderTrackingTimeout bounds one call, so a dead line is given up soon.
	orderTrackingTimeout = 10 * time.Second
	// orderTrackingRecent is how far back a quick call reads sales. Older
	// orders that are still open are carried over from the last whole read:
	// reading every sale the shop ever made after each order would load a
	// small till for nothing.
	orderTrackingRecent = 36 * time.Hour
	// orderTrackingAskOld: a cloud without the changes call is not asked
	// for it again for this long.
	orderTrackingAskOld = time.Hour
)

// trackingStateT is what the cloud holds as far as this till knows. mu also
// makes the quick call and the check-in's take turns.
type trackingStateT struct {
	mu       sync.Mutex
	key      string                           // endpoint and store it belongs to
	sales    []data.LiveTrackedOrder          // the last list of sales, before the cap; nil = not read yet
	sent     map[string]data.LiveTrackedOrder // by token; nil = unknown, send the whole list
	oldUntil time.Time
}

var trackingState trackingStateT

// StartOrderTracking sends changed orders whenever kick fires (capacity 1:
// kicks coalesce). Cancelled with ctx; the goroutine registers on wg.
func StartOrderTracking(ctx context.Context, cfg *config.Config, db *sql.DB, kick <-chan struct{}, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("cloudsync.order_tracking")
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-kick:
			}
			wait := orderTrackingRetry
			for try := 0; ; try++ {
				if !sleepCtx(ctx, orderTrackingSettle) {
					return
				}
				select { // this call covers a kick that came meanwhile
				case <-kick:
				default:
				}
				err := pushOrderTrackingNow(ctx, cfg, db)
				if err == nil {
					break
				}
				logging.L().Debugf("cloudsync: order tracking change not sent: %v", err)
				if try == orderTrackingRetries || !worthRetrying(err) {
					break
				}
				if !sleepCtx(ctx, max(wait, min(retryAfterHint(err), time.Minute))) {
					return
				}
				wait *= 2
			}
			if !sleepCtx(ctx, orderTrackingGap) {
				return
			}
		}
	}()
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// worthRetrying: no answer, or an answer that may pass. A refusal (401, 402,
// 403) is the check-in's to report and to recover from.
func worthRetrying(err error) bool {
	var se *statusError
	return !errors.As(err, &se) || se.StatusCode == http.StatusTooManyRequests || se.StatusCode >= 500
}

// pushOrderTrackingNow sends what changed since the last call. It stays quiet
// unless this is the main till of a paid shop whose cloud serves the page.
func pushOrderTrackingNow(ctx context.Context, cfg *config.Config, db *sql.DB) error {
	settings := data.NewSettingsRepo(db)
	if primary, _, err := settings.Get(ctx, "sync.primary_url"); err != nil || strings.TrimSpace(primary) != "" {
		return err
	}
	if !enroll.HasCredentials(cfg) || tillAuth.lockedOut() || !syncAllowedFn(ctx, settings) || !entitlement.OrderTrackingPage(ctx, settings) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, orderTrackingTimeout)
	defer cancel()
	return pushOrderTracking(ctx, cfg, db, true)
}

// pushOrderTracking brings the cloud's list up to date: with the changes call
// when it knows what the cloud holds, else with the whole list. recent reads
// only the newer sales (orderTrackingRecent).
func pushOrderTracking(ctx context.Context, cfg *config.Config, db *sql.DB, recent bool) error {
	st := &trackingState
	st.mu.Lock()
	defer st.mu.Unlock()
	m := enroll.Effective(cfg).Marketplace
	if key := strings.TrimRight(m.EndpointURL, "/") + "|" + m.StoreID; st.key != key {
		st.key, st.sales, st.sent, st.oldUntil = key, nil, nil, time.Time{}
	}

	now := time.Now().UTC()
	var known []data.LiveTrackedOrder
	if recent {
		known = st.sales
	}
	sales, err := liveTrackedSales(ctx, db, known, now)
	if err != nil {
		return err
	}
	orders, err := withHeldOrders(ctx, db, sales, now)
	if err != nil {
		return err
	}
	st.sales = sales

	payload, _ := json.Marshal(map[string]any{"store_id": m.StoreID, "orders": trackingRows(orders)})
	sum := sha256.Sum256(payload)
	hash := hex.EncodeToString(sum[:])
	settings := data.NewSettingsRepo(db)
	if prev, _, _ := settings.Get(ctx, "cloudsync.order_tracking_hash"); prev == hash {
		st.remember(orders)
		return nil // unchanged since the last successful push
	}
	done := false
	if st.sent != nil && now.After(st.oldUntil) {
		if done, err = st.sendChanges(ctx, cfg, m.StoreID, orders, now); err != nil {
			return err
		}
	}
	if !done {
		if _, err := post(ctx, cfg, "/v1/stores/order-tracking-snapshot", payload); err != nil {
			return err
		}
		logging.L().Infof("cloudsync: order tracking snapshot pushed (%d orders)", len(orders))
	}
	st.remember(orders)
	return settings.Set(ctx, "cloudsync.order_tracking_hash", hash)
}

func (st *trackingStateT) remember(orders []data.LiveTrackedOrder) {
	st.sent = make(map[string]data.LiveTrackedOrder, len(orders))
	for _, o := range orders {
		st.sent[o.Token] = o
	}
}

// sendChanges posts the difference between orders and what the cloud holds.
// done=false without an error: the cloud does not know the call, or holds
// other orders than this till thinks, so the whole list must go.
func (st *trackingStateT) sendChanges(ctx context.Context, cfg *config.Config, storeID string, orders []data.LiveTrackedOrder, now time.Time) (done bool, err error) {
	changed := []data.LiveTrackedOrder{}
	live := make(map[string]bool, len(orders))
	for _, o := range orders {
		live[o.Token] = true
		if was, ok := st.sent[o.Token]; !ok || !sameTrackedOrder(was, o) {
			changed = append(changed, o)
		}
	}
	removed := []string{}
	for tok := range st.sent {
		if !live[tok] {
			removed = append(removed, tok)
		}
	}
	if len(changed)+len(removed) > orderTrackingMaxOrders {
		return false, nil
	}
	payload, _ := json.Marshal(map[string]any{"store_id": storeID, "orders": trackingRows(changed), "removed": removed})
	body, err := post(ctx, cfg, "/v1/stores/order-tracking-changes", payload)
	var se *statusError
	if errors.As(err, &se) {
		switch se.StatusCode {
		case http.StatusNotFound, http.StatusMethodNotAllowed:
			st.oldUntil = now.Add(orderTrackingAskOld)
			return false, nil
		case http.StatusBadRequest, http.StatusConflict:
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}
	var answer struct {
		Data struct {
			OrderCount *int `json:"order_count"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Data.OrderCount == nil || *answer.Data.OrderCount != len(orders) {
		return false, nil
	}
	logging.L().Debugf("cloudsync: order tracking changes pushed (%d changed, %d removed)", len(changed), len(removed))
	return true, nil
}

func sameTrackedOrder(a, b data.LiveTrackedOrder) bool {
	return a.ReceiptNo == b.ReceiptNo && a.DisplayNo == b.DisplayNo && a.Status == b.Status && a.StatusUpdatedAt == b.StatusUpdatedAt
}

// trackingRows is the wire shape: these five fields and nothing else.
func trackingRows(orders []data.LiveTrackedOrder) []map[string]any {
	rows := make([]map[string]any, 0, len(orders))
	for _, o := range orders {
		rows = append(rows, map[string]any{
			"token":             o.Token,
			"receipt_no":        o.ReceiptNo,
			"display_no":        o.DisplayNo,
			"status":            o.Status,
			"status_updated_at": o.StatusUpdatedAt,
		})
	}
	return rows
}

// liveTrackedSales is every sale whose status a customer may still see
// (pos.OrderTrackingVisible), oldest first. With known, only recent sales are
// read and the older ones are taken from known; a change to one of those
// waits for the check-in, which passes nil.
func liveTrackedSales(ctx context.Context, db *sql.DB, known []data.LiveTrackedOrder, now time.Time) ([]data.LiveTrackedOrder, error) {
	visible := func(o data.TrackedOrder) bool {
		o = refundedIsCancelled(o)
		return pos.OrderTrackingVisible(o.Status, o.StatusUpdatedAt, o.CreatedAt, now)
	}
	var since time.Time
	out := []data.LiveTrackedOrder{}
	if known != nil {
		since = now.Add(-orderTrackingRecent)
		for _, o := range known {
			if o.CreatedAt < data.TrackedSince(since) && visible(o.TrackedOrder) {
				out = append(out, o)
			}
		}
	}
	// ut-docs#1321, #908: the cutoffs drop in SQL what visible would refuse.
	recent, err := data.NewPOSRepo(db).ListLiveTrackedOrdersSince(ctx, since,
		pos.OrderTrackingTerminalStatuses(), now.Add(-pos.OrderTrackingExpiry),
		now.Add(-pos.OrderTrackingUntrackedExpiry), visible)
	for i := range recent {
		recent[i].TrackedOrder = refundedIsCancelled(recent[i].TrackedOrder)
	}
	return append(out, recent...), err
}

// refundedIsCancelled: an open order whose money went back in full is one the
// customer no longer waits for.
func refundedIsCancelled(o data.TrackedOrder) data.TrackedOrder {
	if o.RefundedAt != "" && !pos.OrderTrackingTerminal(o.Status) {
		o.Status, o.StatusUpdatedAt = pos.OrderStatusCancelled, o.RefundedAt
	}
	return o
}

// withHeldOrders adds the orders waiting for payment and keeps to the cloud's
// limit: over it the newest win, held ones first, then the latest sales.
func withHeldOrders(ctx context.Context, db *sql.DB, sales []data.LiveTrackedOrder, now time.Time) ([]data.LiveTrackedOrder, error) {
	held, err := data.NewPOSRepo(db).ListTrackedHeldOrders(ctx, now.Add(-pos.OrderTrackingExpiry))
	if err != nil {
		return nil, err
	}
	// A website order is prepared before it is paid (ut-docs#1418), so its
	// customer sees how far the kitchen is.
	stages := map[string]data.OnlineOrderStage{}
	if len(held) > 0 {
		if stages, err = data.NewOnlineOrdersRepo(db).StagesByToken(ctx); err != nil {
			return nil, err
		}
	}
	for i := range held {
		held[i].Status = pos.OrderTrackingAwaitingPayment
		if s, ok := stages[held[i].Token]; ok {
			held[i].Status, held[i].StatusUpdatedAt = s.Stage, s.At
		}
	}
	held = held[max(0, len(held)-orderTrackingMaxOrders):]
	sales = sales[max(0, len(sales)+len(held)-orderTrackingMaxOrders):]
	return append(sales[:len(sales):len(sales)], held...), nil
}
