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
// upload of a snapshot the cloud holds is switched off on this till (the
// plugin's own setting, its cloud:records grant, the plugin switched off, or
// uninstalled), the main till asks the cloud to delete it, once. RunDeletes
// records the switch-off (the queued row is dropped and a delete recorded,
// data.CloudSnapshotRepo.Withdraw; uninstall records it itself) and sends
// the deletes owed. A put once the switch is back on drops a delete still
// pending (data.CloudSnapshotRepo.Put), so a PUT never follows its own
// pending DELETE. Neutral like the upload: no plugin, feature or vendor here.

// DeleteStore is the delete side of the queue (data.CloudSnapshotRepo).
type DeleteStore interface {
	SentSnapshots(ctx context.Context) ([]data.CloudSnapshotRef, error)
	Withdraw(ctx context.Context, pluginID, name string, now time.Time) error
	PendingDeletes(ctx context.Context, limit int) ([]data.CloudSnapshotRef, error)
	DoneDelete(ctx context.Context, pluginID, name string) error
}

// Deleter asks the cloud to delete one snapshot. nil or a *RefusedError: the
// cloud holds nothing of it any more, or will never take the call (done).
// *RateLimitedError: pause. Anything else: keep it pending, try again later.
type Deleter func(ctx context.Context, ref data.CloudSnapshotRef) error

// DeleteOptions are RunDeletes' surroundings.
type DeleteOptions struct {
	Now func() time.Time
	// SwitchedOff reports whether a sent snapshot's upload was switched off
	// on this till (plugins.CloudSnapshotSwitchedOff). nil: nothing is
	// withdrawn (pending deletes are still sent).
	SwitchedOff func(ctx context.Context, pluginID, name string) bool
}

// RunDeletes withdraws the sent snapshots whose upload was switched off and
// sends the deletes owed, oldest first. A final answer (done, or a refusal
// the contract calls done) forgets the delete; a rate limit, a transport
// error or any other status ends the run with the rest still pending.
func RunDeletes(ctx context.Context, store DeleteStore, del Deleter, o DeleteOptions) Result {
	var res Result
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	if o.SwitchedOff != nil {
		sent, err := store.SentSnapshots(ctx)
		if err != nil {
			res.Failed, res.Err = true, err
			return res
		}
		for _, r := range sent {
			if !o.SwitchedOff(ctx, r.PluginID, r.Name) {
				continue
			}
			if err := store.Withdraw(ctx, r.PluginID, r.Name, now()); err != nil {
				res.Failed, res.Err = true, err
				return res
			}
		}
	}
	pending, err := store.PendingDeletes(ctx, MaxPerRun)
	if err != nil {
		res.Failed, res.Err = true, err
		return res
	}
	for _, r := range pending {
		if ctx.Err() != nil {
			res.Failed, res.Err = true, ctx.Err()
			return res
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
			if err := store.DoneDelete(ctx, r.PluginID, r.Name); err != nil {
				res.Failed, res.Err = true, err
				return res
			}
			res.Deleted++
		case errors.As(err, &limited):
			res.Failed = true
			res.RetryAfter = min(max(limited.RetryAfter, rateLimitFloor), rateLimitCap)
			return res
		case errors.As(err, &status):
			res.Failed, res.StopStatus, res.StopCode = true, status.Status, status.Code
			return res
		default:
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
