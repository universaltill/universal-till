package cloudsync

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pluginsnapshotupload"
)

// Plugin cloud snapshot upload scheduling (ADR-0270 section 4, ut-docs#8637).
// internal/pluginsnapshotupload does the upload; this file decides WHEN and
// WHO:
//
//   - who: only the main till (no sync.primary_url) that holds a complete
//     cloud enrolment. The queue is only ever filled on the main till
//     (cloud_snapshot_put answers 1 elsewhere) and the cloud refuses any other
//     role, so this is defence in depth. Each row passes the shop's gate
//     again (SetPluginSnapshotGate); with no gate registered nothing is sent.
//   - when: at the end of every check-in, and from PluginSnapshotLoop, which
//     wakes every pluginSnapshotInterval (2 s, the ADR's debounce) and looks
//     at the local queue only. It calls the cloud only when a row is owed, so
//     a burst of puts inside one interval is one upload of the latest bytes.
//
// Neither path can block a sale: a put only writes the queue, in its own
// transaction, and both paths run on their own goroutines. Failures are
// logged (codes and counts, never a snapshot's content), never returned: the
// rows stay and the next trigger retries. What is waiting is shown by the
// status bar's cloud sync chip (data.CloudSnapshotRepo.Overdue).

// pluginSnapshotInterval is the loop's period (a var so a test can shorten it).
var pluginSnapshotInterval = 2 * time.Second

// pluginSnapshotRunTimeout bounds one upload run.
var pluginSnapshotRunTimeout = 60 * time.Second

const (
	// pluginSnapshotBackoffStart / Max bound the loop's retry spacing after a
	// failure or refusal, so an unreachable cloud is not dialled every 2 s.
	pluginSnapshotBackoffStart = 30 * time.Second
	pluginSnapshotBackoffMax   = 5 * time.Minute
)

// PluginSnapshotGate is the shop's gate for one queued snapshot, asked per
// upload (plugins.CloudSnapshotUploadAllowed, wired by internal/pages).
type PluginSnapshotGate func(ctx context.Context, pluginID, name string) bool

var pluginSnapshotGate atomic.Pointer[PluginSnapshotGate]

// SetPluginSnapshotGate registers the gate (nil clears it: nothing is sent).
func SetPluginSnapshotGate(g PluginSnapshotGate) {
	if g == nil {
		pluginSnapshotGate.Store(nil)
		return
	}
	pluginSnapshotGate.Store(&g)
}

// pluginSnapshotHold is the pause the cloud asked for with a 429
// (Retry-After): no path calls the route before it ends. In memory: a
// restart may try once early.
var pluginSnapshotHold struct {
	mu    sync.Mutex
	until time.Time
}

func resetPluginSnapshotHold() {
	pluginSnapshotHold.mu.Lock()
	pluginSnapshotHold.until = time.Time{}
	pluginSnapshotHold.mu.Unlock()
}

// pluginSnapshotRunning serialises upload runs (the loop and the check-in).
var pluginSnapshotRunning sync.Mutex

// pluginSnapshotWarned is set once a failure has been logged at Warn; reset
// by the next clean run.
var pluginSnapshotWarned atomic.Bool

// uploadPluginSnapshots sends the owed snapshots when this till may and
// reports whether it failed (a transport error, a refusal or a rate limit),
// so the loop can back off. It never returns an error: see the file comment.
func uploadPluginSnapshots(ctx context.Context, cfg *config.Config, db *sql.DB) (failed bool) {
	m := enroll.Effective(cfg).Marketplace
	if !enroll.CredentialsComplete(m) {
		return false
	}
	if v, _, _ := data.NewSettingsRepo(db).Get(ctx, "sync.primary_url"); strings.TrimSpace(v) != "" {
		return false
	}
	now := time.Now()
	pluginSnapshotHold.mu.Lock()
	held := now.Before(pluginSnapshotHold.until)
	pluginSnapshotHold.mu.Unlock()
	if held {
		return false
	}
	// One run at a time: the loop and a check-in never send the same rev twice.
	if !pluginSnapshotRunning.TryLock() {
		return false
	}
	defer pluginSnapshotRunning.Unlock()
	repo := data.NewCloudSnapshotRepo(db)
	has, err := repo.HasSendable(ctx, now)
	if err != nil {
		logging.L().Warnf("cloudsync: plugin snapshot upload: %v", err)
		return true
	}
	if !has {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, pluginSnapshotRunTimeout)
	defer cancel()
	opts := pluginsnapshotupload.Options{
		Version: func(ctx context.Context, pluginID string) string {
			v, _, _ := data.NewPluginRepo(db).GetInstalledPluginVersion(ctx, pluginID)
			return v
		},
	}
	if g := pluginSnapshotGate.Load(); g != nil {
		opts.Allowed = *g
	}
	res := pluginsnapshotupload.Run(ctx, repo, pluginsnapshotupload.NewHTTPPutter(httpClient, m.EndpointURL, m.StoreID, m.MerchantToken), opts)
	if res.RetryAfter > 0 {
		pluginSnapshotHold.mu.Lock()
		pluginSnapshotHold.until = time.Now().Add(res.RetryAfter)
		pluginSnapshotHold.mu.Unlock()
	}
	if res.StopStatus != 0 {
		reportRefusal("plugin snapshot", res.StopStatus, res.StopCode) // ADR-0222: only a 401 with an envelope code counts
	}
	if !res.Failed {
		pluginSnapshotWarned.Store(false)
		if res.Sent > 0 || res.Held > 0 {
			logging.L().Infof("cloudsync: plugin snapshot upload: %d sent, %d held back (gate closed)", res.Sent, res.Held)
		}
		return false
	}
	logf := logging.L().Infof
	if pluginSnapshotWarned.CompareAndSwap(false, true) {
		logf = logging.L().Warnf
	}
	switch {
	case res.RetryAfter > 0:
		logf("cloudsync: plugin snapshot upload rate limited; the snapshots wait %s", res.RetryAfter)
	case res.StopStatus != 0:
		logf("cloudsync: plugin snapshot upload not accepted (%d %s); the snapshots wait", res.StopStatus, res.StopCode)
	case res.Err != nil:
		logf("cloudsync: plugin snapshot upload failed (kept and re-sent on the next trigger): %v", res.Err)
	default:
		logf("cloudsync: plugin snapshot upload: %d sent, %d refused by the cloud (last code %s)", res.Sent, res.Refused, res.LastCode)
	}
	return true
}

// PluginSnapshotLoop sends queued snapshots soon after a put (see the file
// comment). It returns when ctx ends.
func PluginSnapshotLoop(ctx context.Context, cfg *config.Config, db *sql.DB) {
	backoff := time.Duration(0)
	var holdUntil time.Time
	t := time.NewTimer(pluginSnapshotInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		t.Reset(pluginSnapshotInterval)
		now := time.Now()
		if now.Before(holdUntil) {
			continue
		}
		if uploadPluginSnapshots(ctx, cfg, db) {
			if backoff == 0 {
				backoff = pluginSnapshotBackoffStart
			} else {
				backoff = min(backoff*2, pluginSnapshotBackoffMax)
			}
			holdUntil = now.Add(backoff)
			continue
		}
		backoff = 0
	}
}

// StartPluginSnapshotUpload runs PluginSnapshotLoop until ctx ends, joined by
// app.Run's drain through wg.
func StartPluginSnapshotUpload(ctx context.Context, cfg *config.Config, db *sql.DB, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("cloudsync.pluginSnapshotUpload")
		defer wg.Done()
		PluginSnapshotLoop(ctx, cfg, db)
	}()
}
