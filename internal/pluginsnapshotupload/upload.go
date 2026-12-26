// Package pluginsnapshotupload is the upload step of the plugin cloud
// snapshot queue (ADR-0270 section 4, ut-docs#8637). A first-party plugin
// queues a snapshot with cloud_snapshot_put (internal/plugins); Run sends
// each queued rev to the cloud and records the answer. The bytes are opaque
// here: this package names no plugin, feature or vendor, and never logs or
// returns a snapshot's content.
//
// Nothing on the sale path calls this: a put only writes the queue, in its
// own transaction. An unreachable cloud means the rows wait.
//
// Who calls Run, and when, is internal/cloudsync's (main till only).
package pluginsnapshotupload

import (
	"bytes"
	"context"
	"encoding/json"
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

const (
	// MaxPerRun bounds one Run; more wait for the next trigger.
	MaxPerRun = 16
	// RefusedRetry: a 403/404 refusal (plan, switch, role) may pass, so the
	// same rev is tried again once after this long.
	RefusedRetry = time.Hour
	// rateLimitFloor / rateLimitCap bound the wait after a 429.
	rateLimitFloor = time.Minute
	rateLimitCap   = time.Hour

	maxErrorBody = 4 << 10
)

// Request is one snapshot upload.
type Request struct {
	PluginID      string
	Name          string
	Rev           int64
	PluginVersion string
	Body          []byte
}

// Putter sends one snapshot. nil: the cloud took it. *RefusedError: refused
// for this content or this shop's state. *RateLimitedError: too many. Any
// other error (a *StatusError included) is transient: the row stays queued.
type Putter func(ctx context.Context, req Request) error

// RefusedError is a 400, 403, 404 or 413 answer.
type RefusedError struct {
	Status int
	Code   string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("plugin snapshot refused (%d %s)", e.Status, e.Code)
}

// RateLimitedError is a 429 answer; RetryAfter is 0 when the cloud named none.
type RateLimitedError struct{ RetryAfter time.Duration }

func (e *RateLimitedError) Error() string { return "plugin snapshot rate limited" }

// StatusError is any other non-200 answer.
type StatusError struct {
	Status int
	Code   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("plugin snapshot upload answered %d %s", e.Status, e.Code)
}

// Store is the queue (data.CloudSnapshotRepo).
type Store interface {
	Sendable(ctx context.Context, now time.Time, limit int) ([]data.CloudSnapshotQueued, error)
	MarkSent(ctx context.Context, pluginID, name string, rev int64, now time.Time) error
	MarkRefused(ctx context.Context, pluginID, name string, rev int64, code string, now, retryAt time.Time) error
}

// Options are Run's surroundings.
type Options struct {
	Now func() time.Time
	// Version is the plugin's installed version ("" when unknown).
	Version func(ctx context.Context, pluginID string) string
	// Allowed is the shop's gate for one snapshot, asked again per upload
	// (ADR-0270 section 3). nil refuses everything: fail closed.
	Allowed func(ctx context.Context, pluginID, name string) bool
}

// Result is what one Run did.
type Result struct {
	Sent, Refused, Held int
	// Deleted: cloud deletes answered; Kept: deletes left pending for their
	// own retry (RunDeletes).
	Deleted, Kept int
	// Failed: something did not reach the cloud or was refused by it (the
	// caller backs off; the status chip reads the queue itself).
	Failed bool
	// RetryAfter: the cloud asked for a pause (429).
	RetryAfter time.Duration
	// StopStatus / StopCode: the transient non-200 that ended the run.
	StopStatus int
	StopCode   string
	// LastCode: the last refusal code, for the log.
	LastCode string
	// Err: the transport or queue error that ended the run. Never content.
	Err error
}

// Run sends the snapshots owed now, oldest first. One refused snapshot does
// not stop the others; a rate limit, a transport error or an unexpected
// status ends the run with everything still queued.
func Run(ctx context.Context, store Store, put Putter, o Options) Result {
	var res Result
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	rows, err := store.Sendable(ctx, now(), MaxPerRun)
	if err != nil {
		res.Failed, res.Err = true, err
		return res
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			res.Failed, res.Err = true, ctx.Err()
			return res
		}
		if o.Allowed == nil || !o.Allowed(ctx, row.PluginID, row.Name) {
			// Held back, not sent: the row stays for when the gate opens.
			if err := store.MarkRefused(ctx, row.PluginID, row.Name, row.Rev, data.CloudSnapshotGateClosed, now(), now().Add(RefusedRetry)); err != nil {
				res.Failed, res.Err = true, err
				return res
			}
			res.Held++
			continue
		}
		version := ""
		if o.Version != nil {
			version = o.Version(ctx, row.PluginID)
		}
		err := put(ctx, Request{PluginID: row.PluginID, Name: row.Name, Rev: row.Rev, PluginVersion: version, Body: row.Payload})
		var refused *RefusedError
		var limited *RateLimitedError
		var status *StatusError
		switch {
		case err == nil:
			if err := store.MarkSent(ctx, row.PluginID, row.Name, row.Rev, now()); err != nil {
				res.Failed, res.Err = true, err
				return res
			}
			res.Sent++
		case errors.As(err, &refused):
			var retryAt time.Time
			if refused.Status == http.StatusForbidden || refused.Status == http.StatusNotFound {
				retryAt = now().Add(RefusedRetry)
			}
			if err := store.MarkRefused(ctx, row.PluginID, row.Name, row.Rev, refused.Code, now(), retryAt); err != nil {
				res.Failed, res.Err = true, err
				return res
			}
			res.Refused++
			res.Failed, res.LastCode = true, refused.Code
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

// NewHTTPPutter sends PUT <endpoint>/v1/stores/plugin-records/snapshot with
// the till's own per-device bearer credential (endpoint already ends in
// /api), the snapshot bytes unchanged as the body. token is a secret: it is
// never put on an error or a log line, and neither is the URL, the body or
// the cloud's message text.
func NewHTTPPutter(client *http.Client, endpoint, storeID, token string) Putter {
	base := strings.TrimRight(endpoint, "/") + "/v1/stores/plugin-records/snapshot"
	return func(ctx context.Context, r Request) error {
		q := url.Values{}
		q.Set("store_id", storeID)
		q.Set("plugin_id", r.PluginID)
		q.Set("name", r.Name)
		q.Set("rev", strconv.FormatInt(r.Rev, 10))
		q.Set("plugin_version", r.PluginVersion)
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"?"+q.Encode(), bytes.NewReader(r.Body))
		if err != nil {
			return errors.New("pluginsnapshotupload: build request")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			// *url.Error carries the URL, never the header; keep only the cause.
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
		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusRequestEntityTooLarge:
			if code == "" {
				code = fmt.Sprintf("http_%d", resp.StatusCode)
			}
			return &RefusedError{Status: resp.StatusCode, Code: code}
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

// errorCode reads ut-cloud's {error:{code}} envelope; "" when the body is
// not the envelope. The code is kept only as a short lower-case token, so a
// hostile body cannot put text in a log line or the queue.
func errorCode(body []byte) string {
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) != nil {
		return ""
	}
	code := env.Error.Code
	if code == "" || len(code) > 40 {
		return ""
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return ""
		}
	}
	return code
}
