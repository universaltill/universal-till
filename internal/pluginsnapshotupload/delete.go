package pluginsnapshotupload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// Feature off (ADR-0270 section 5, contract B2 of ut-docs#8637): when the
// upload of a declared snapshot is switched off on the main till (the
// plugin's own setting, its cloud:records grant, the plugin switched off, or
// uninstalled), the till asks the cloud to delete it, once per switch-off,
// whether or not this till ever uploaded it (an earlier main till may have).
// At first sight, a snapshot that is off only by the plugin's own setting
// while it holds the grant owes one delete too (a restored, re-enrolled or
// replacement main till).
// RunDeletes watches the switch of every declared or tracked snapshot and
// sends the deletes owed. A pending delete is cleared only by the cloud's
// answer or by an accepted upload of the same snapshot (MarkSent). While a
// delete and a queued put both exist: upload on, the put goes first and its
// acceptance clears the delete; upload off, the delete is sent and the put
// dropped (review G1). Neutral like the upload: no plugin, feature or vendor
// here.

// DeleteStore is the delete side of the queue (data.CloudSnapshotRepo).
type DeleteStore interface {
	TrackedSnapshots(ctx context.Context) ([]data.CloudSnapshotRef, error)
	ObserveSwitch(ctx context.Context, pluginID, name string, sw data.CloudSnapshotSwitch, now time.Time) (queued bool, err error)
	PendingDeletes(ctx context.Context, now time.Time, limit int) ([]data.CloudSnapshotPendingDelete, error)
	DoneDelete(ctx context.Context, pluginID, name string) error
	DeleteFailed(ctx context.Context, pluginID, name string, retryAt time.Time) error
}

// Deleter asks the cloud to delete one snapshot. nil or a *RefusedError: the
// cloud holds nothing of it any more, or will never take the call (done).
// *RateLimitedError: pause. Anything else: keep it pending, try again later.
type Deleter func(ctx context.Context, ref data.CloudSnapshotRef) error

// DeleteOptions are RunDeletes' surroundings.
type DeleteOptions struct {
	Now func() time.Time
	// Declared lists the declared function snapshots to watch
	// (plugins.CloudSnapshotDeclared). Snapshots already tracked are
	// watched too.
	Declared func(ctx context.Context) []data.CloudSnapshotRef
	// SwitchState is what the till sees of one snapshot's switch
	// (plugins.CloudSnapshotSwitchState). Unknown: nothing changes for it. nil (not checked this run): no state changes, and a delete whose
	// put is queued waits for the next check; other deletes are sent.
	SwitchState func(ctx context.Context, pluginID, name string) data.CloudSnapshotSwitch
}

// deleteRetryBase and deleteRetryCap bound one pending delete's own
// backoff: 30 s doubling per try, at most an hour (the cloud allows 12
// deletes an hour per store).
const (
	deleteRetryBase = 30 * time.Second
	deleteRetryCap  = time.Hour
)

func deleteRetry(tries int) time.Duration {
	d := deleteRetryBase
	for range min(tries, 8) {
		d *= 2
	}
	return min(d, deleteRetryCap)
}

// RunDeletes records each watched snapshot's switch state, then sends the
// deletes due, oldest first. A final answer (done, or a refusal the
// contract calls done) forgets the delete. A transport error or any other
// status keeps that delete pending with its own backoff and the run goes on
// with the others (review G3). Only a rate limit, a store error or the end
// of ctx stops the run (Failed).
func RunDeletes(ctx context.Context, store DeleteStore, del Deleter, o DeleteOptions) Result {
	var res Result
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	on := map[data.CloudSnapshotRef]bool{}
	if o.SwitchState != nil {
		watch, err := store.TrackedSnapshots(ctx)
		if err != nil {
			res.Failed, res.Err = true, err
			return res
		}
		if o.Declared != nil {
			watch = append(watch, o.Declared(ctx)...)
		}
		seen := map[data.CloudSnapshotRef]bool{}
		for _, r := range watch {
			if seen[r] {
				continue
			}
			seen[r] = true
			sw := o.SwitchState(ctx, r.PluginID, r.Name)
			if sw == data.SnapshotSwitchUnknown {
				continue
			}
			on[r] = sw == data.SnapshotSwitchOn
			if _, err := store.ObserveSwitch(ctx, r.PluginID, r.Name, sw, now()); err != nil {
				res.Failed, res.Err = true, err
				return res
			}
		}
	}
	pending, err := store.PendingDeletes(ctx, now(), MaxPerRun)
	if err != nil {
		res.Failed, res.Err = true, err
		return res
	}
	for _, d := range pending {
		if ctx.Err() != nil {
			res.Failed, res.Err = true, ctx.Err()
			return res
		}
		r := data.CloudSnapshotRef{PluginID: d.PluginID, Name: d.Name}
		if d.Queued && (o.SwitchState == nil || on[r]) {
			// Upload on (or not checked this run): the queued put goes
			// first; its acceptance clears this delete.
			continue
		}
		err := del(ctx, r)
		var refused *RefusedError
		var limited *RateLimitedError
		var status *StatusError
		switch {
		case err == nil, errors.As(err, &refused):
			if refused != nil {
				res.LastCode = refused.Code
			}
			if err := store.DoneDelete(ctx, d.PluginID, d.Name); err != nil {
				res.Failed, res.Err = true, err
				return res
			}
			res.Deleted++
			continue
		case errors.As(err, &limited):
			res.Failed = true
			res.RetryAfter = min(max(limited.RetryAfter, rateLimitFloor), rateLimitCap)
			return res
		case errors.As(err, &status):
			res.StopStatus, res.StopCode = status.Status, status.Code
		default:
			res.Err = err
		}
		res.Kept++
		if err := store.DeleteFailed(ctx, d.PluginID, d.Name, now().Add(deleteRetry(d.Tries))); err != nil {
			res.Failed, res.Err = true, err
			return res
		}
	}
	return res
}

// deleteDone403 are the 403 codes contract B2 calls done: this till is not
// the shop's main till, or no cloud feature takes the snapshot.
var deleteDone403 = map[string]bool{
	"main_till_required":         true,
	"device_credential_required": true,
	"consumer_unknown":           true,
}

// NewHTTPDeleter sends DELETE <endpoint>/v1/stores/plugin-records/snapshot
// with store_id, plugin_id and name, the till's own per-device bearer
// credential and no body (contract B2). Like the putter, the token, the URL
// and the cloud's message text never go on an error.
func NewHTTPDeleter(client *http.Client, endpoint, storeID, token string) Deleter {
	base := strings.TrimRight(endpoint, "/") + "/v1/stores/plugin-records/snapshot"
	return func(ctx context.Context, r data.CloudSnapshotRef) error {
		q := url.Values{}
		q.Set("store_id", storeID)
		q.Set("plugin_id", r.PluginID)
		q.Set("name", r.Name)
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, base+"?"+q.Encode(), nil)
		if err != nil {
			return errors.New("pluginsnapshotupload: build request")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) && ue.Err != nil {
				return fmt.Errorf("pluginsnapshotupload: %w", ue.Err)
			}
			return errors.New("pluginsnapshotupload: request failed")
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		code := errorCode(raw)
		final := func() error {
			if code == "" {
				code = fmt.Sprintf("http_%d", resp.StatusCode)
			}
			return &RefusedError{Status: resp.StatusCode, Code: code}
		}
		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed:
			return final()
		case http.StatusForbidden:
			if deleteDone403[code] {
				return final()
			}
		case http.StatusTooManyRequests:
			secs, _ := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After")))
			if secs < 0 {
				secs = 0
			}
			return &RateLimitedError{RetryAfter: time.Duration(secs) * time.Second}
		}
		return &StatusError{Status: resp.StatusCode, Code: code}
	}
}
