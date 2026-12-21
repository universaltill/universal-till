package cloudsync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/logging"
)

// Shared plumbing of the "held in the cloud" uploads of a paid shop
// (ADR-0276, ADR-0255 s5): the sales journal, customers and promotions all
// POST batches of at most heldBatchRows rows / heldBatchBytes bytes, answered
// {accepted, duplicates, rejected[{id, code}]}. Best-effort and off the sale
// path (ADR-0003): a failed or refused round leaves the till's ledger alone
// and a later tick retries. Only the main till uploads (the callers sit in
// Tick's primary-only block).

const (
	// heldBatchRows / heldBatchBytes are ADR-0255 s5's per-call bounds.
	heldBatchRows  = 100
	heldBatchBytes = 200 << 10 // under the cloud's 256 KiB body limit, with envelope headroom
	// heldRoundBatches bounds one round, so a back-fill of years of sales is
	// chunked over several ticks and never hogs the link (ADR-0255 s11).
	heldRoundBatches = 20
	// heldPauseOff is how long a class stays quiet after the cloud said it is
	// not enabled for this shop (404 not_enabled), the plan does not hold it
	// (402) or this till is not the designated main till (403): none of
	// these changes within minutes, and a dark switch must cost nothing.
	heldPauseOff = time.Hour
)

// heldClass is the per-class scheduling state of one upload.
type heldClass struct {
	name     string
	path     string
	interval atomic.Int64 // ns between rounds
	lastNS   atomic.Int64
	pausedTo atomic.Int64 // unix ns; no round before it
	// enabledFor is the store id whose empty probe batch the cloud accepted
	// for this class ("" = none), cleared by a 402/403/404 or reset; a new
	// store id (shop move) probes again. Until then no row leaves
	// the till: the class is dark until the cloud switch is on (ADR-0276), and
	// a refused batch must not have carried a sale, customer or promotion.
	enabledFor atomic.Value // string
}

func newHeldClass(name, path string, interval time.Duration) *heldClass {
	c := &heldClass{name: name, path: path}
	c.interval.Store(int64(interval))
	return c
}

// begin reports whether a round may start now and claims the slot.
func (c *heldClass) begin(now time.Time) bool {
	if now.UnixNano() < c.pausedTo.Load() {
		return false
	}
	last := c.lastNS.Load()
	if last != 0 && now.UnixNano()-last < c.interval.Load() {
		return false
	}
	return c.lastNS.CompareAndSwap(last, now.UnixNano())
}

func (c *heldClass) pause(now time.Time, d time.Duration) { c.pausedTo.Store(now.Add(d).UnixNano()) }

// reset makes the next begin succeed (tests, and a shop switch).
func (c *heldClass) reset() { c.lastNS.Store(0); c.pausedTo.Store(0); c.enabledFor.Store("") }

// heldReject is one row the cloud refused for good.
type heldReject struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

// heldAnswer is the cloud's answer to a batch.
type heldAnswer struct {
	Accepted   int          `json:"accepted"`
	Duplicates int          `json:"duplicates"`
	Rejected   []heldReject `json:"rejected"`
}

func decodeHeldAnswer(body []byte) (heldAnswer, error) {
	var env struct {
		Data *heldAnswer `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil || env.Data == nil {
		return heldAnswer{}, errors.New("unreadable answer")
	}
	return *env.Data, nil
}

// heldOutcome classifies a failed post.
type heldOutcome int

const (
	heldRetryLater  heldOutcome = iota // network, 5xx, 401, 408, 429: try again next round
	heldPaused                         // 402, 403, 404: this class is off for this shop for now
	heldRefusedRows                    // 400/413/422: the content was refused, not the shop
)

func classifyHeld(err error) heldOutcome {
	var se *statusError
	if !errors.As(err, &se) {
		return heldRetryLater
	}
	switch se.StatusCode {
	case http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound:
		return heldPaused
	}
	if rejectedRollup(se.StatusCode) {
		return heldRefusedRows
	}
	return heldRetryLater
}

// heldProbe is the empty batch that asks whether a class is on for this shop.
type heldProbe struct {
	StoreID string     `json:"store_id"`
	Rows    []struct{} `json:"rows"`
}

// postHeldBatch sends one marshalled batch body and reads the answer. The
// first batch of a class (and the first after a 402/403/404) is preceded by an
// empty probe batch; rows go only once the cloud accepted the probe.
func postHeldBatch(ctx context.Context, cfg *config.Config, c *heldClass, storeID string, body []byte) (heldAnswer, error) {
	if v, _ := c.enabledFor.Load().(string); v == "" || v != storeID {
		probe, _ := json.Marshal(heldProbe{StoreID: storeID, Rows: []struct{}{}})
		raw, err := post(ctx, cfg, c.path, probe)
		if err != nil {
			return heldAnswer{}, err
		}
		if _, derr := decodeHeldAnswer(raw); derr != nil {
			return heldAnswer{}, derr
		}
		c.enabledFor.Store(storeID)
	}
	raw, err := post(ctx, cfg, c.path, body)
	if err != nil {
		if classifyHeld(err) == heldPaused {
			c.enabledFor.Store("")
		}
		return heldAnswer{}, err
	}
	ans, derr := decodeHeldAnswer(raw)
	if derr != nil {
		return heldAnswer{}, derr
	}
	return ans, nil
}

// logHeldPause logs a pause once per cause at Info (never a fault).
func logHeldPause(c *heldClass, err error) {
	logging.L().Infof("cloudsync: %s not uploaded, paused for an hour: %v", c.name, err)
}
