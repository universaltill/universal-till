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
func (c *heldClass) reset() { c.lastNS.Store(0); c.pausedTo.Store(0) }

// paused reports whether the class is resting after a pause.
func (c *heldClass) paused(now time.Time) bool { return now.UnixNano() < c.pausedTo.Load() }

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

// heldRefusedRetry is how long a row the cloud refused waits before it is
// offered again unchanged (a changed row goes at once).
const heldRefusedRetry = 24 * time.Hour

// heldProbe is the empty batch that asks whether a class is on for this shop.
type heldProbe struct {
	StoreID string     `json:"store_id"`
	Rows    []struct{} `json:"rows"`
}

// heldProbeOK starts a round that has rows to send: it posts an empty batch
// and reports whether rows may follow. Dark until the cloud switch is on
// (ADR-0276): a 402/403/404, or a probe the cloud refuses (400/413/422),
// pauses the class for an hour, so no sale, customer or promotion leaves the
// till while the class is off for the shop. Every round probes, so a class
// the cloud turned off gets no further row from any till. A network failure
// or 5xx ends the round; the next one retries.
func heldProbeOK(ctx context.Context, cfg *config.Config, c *heldClass, storeID string, now time.Time) bool {
	probe, _ := json.Marshal(heldProbe{StoreID: storeID, Rows: []struct{}{}})
	raw, err := post(ctx, cfg, c.path, probe)
	if err == nil {
		if _, derr := decodeHeldAnswer(raw); derr == nil {
			return true
		}
		err = errors.New("unreadable probe answer")
		c.pause(now, heldPauseOff)
		logHeldPause(c, err)
		return false
	}
	switch classifyHeld(err) {
	case heldPaused, heldRefusedRows:
		c.pause(now, heldPauseOff)
		logHeldPause(c, err)
	default:
		logging.L().Warnf("cloudsync: %s probe failed (will retry): %v", c.name, err)
	}
	return false
}

// postHeldBatch sends one marshalled batch body and reads the answer. Call it
// only after heldProbeOK passed in this round.
func postHeldBatch(ctx context.Context, cfg *config.Config, c *heldClass, body []byte) (heldAnswer, error) {
	raw, err := post(ctx, cfg, c.path, body)
	if err != nil {
		return heldAnswer{}, err
	}
	ans, derr := decodeHeldAnswer(raw)
	if derr != nil {
		return heldAnswer{}, derr
	}
	return ans, nil
}

// rejectedIDs is the set of row ids the cloud refused inside an accepted batch.
func (a heldAnswer) rejectedIDs() map[string]bool {
	out := make(map[string]bool, len(a.Rejected))
	for _, r := range a.Rejected {
		out[r.ID] = true
	}
	return out
}

// logHeldPause logs a pause once per cause at Info (never a fault).
func logHeldPause(c *heldClass, err error) {
	logging.L().Infof("cloudsync: %s not uploaded, paused for an hour: %v", c.name, err)
}
