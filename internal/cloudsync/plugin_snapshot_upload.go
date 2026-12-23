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
//     again (SetPluginSnapshotEnv); with none registered nothing is sent.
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

// PluginSnapshotEnv is what the upload needs from the plugin side, wired by
// internal/pages (this package reads no plugin table, ADR-0082).
type PluginSnapshotEnv struct {
	// Allowed is the shop's gate for one queued snapshot, asked per upload
	// (plugins.CloudSnapshotUploadAllowed).
	Allowed func(ctx context.Context, pluginID, name string) bool
	// Version is the plugin's installed version ("" when unknown).
	Version func(ctx context.Context, pluginID string) string
	// Declared and SwitchState feed the switch-off deletes (ADR-0270
	// section 5; plugins.CloudSnapshotDeclared, CloudSnapshotSwitchState).
	Declared    func(ctx context.Context) []data.CloudSnapshotRef
	SwitchState func(ctx context.Context, pluginID, name string) data.CloudSnapshotSwitch
}

var pluginSnapshotEnv atomic.Pointer[PluginSnapshotEnv]

// pluginSnapshotNow is the deletes' clock (tests move it).
var pluginSnapshotNow = time.Now

// pluginSnapshotObserveEvery spaces the switch check (it reads plugin
// manifests): a switch-off is deleted within this time, not on every 2 s
// tick. In memory: a restart checks at once.
var pluginSnapshotObserveEvery = 30 * time.Second

var pluginSnapshotObserved struct {
	mu   sync.Mutex
	last time.Time
}

// pluginSnapshotObserveDue reports whether the switch check is due now, and
// if so records it.
func pluginSnapshotObserveDue(now time.Time) bool {
	pluginSnapshotObserved.mu.Lock()
	defer pluginSnapshotObserved.mu.Unlock()
	if !pluginSnapshotObserved.last.IsZero() && now.Sub(pluginSnapshotObserved.last) < pluginSnapshotObserveEvery {
		return false
	}
	pluginSnapshotObserved.last = now
	return true
}

func resetPluginSnapshotObserved() {
	pluginSnapshotObserved.mu.Lock()
	pluginSnapshotObserved.last = time.Time{}
	pluginSnapshotObserved.mu.Unlock()
}

// SetPluginSnapshotEnv registers the environment (nil clears it: nothing is
// sent).
func SetPluginSnapshotEnv(env *PluginSnapshotEnv) { pluginSnapshotEnv.Store(env) }

// pluginSnapshotHold is the pause the cloud asked for with a 429
// (Retry-After): no path calls the route before it ends. In memory: a
// restart may try once early.
var pluginSnapshotHold struct {
	mu    sync.Mutex
	until time.Time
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
	ctx, cancel := context.WithTimeout(ctx, pluginSnapshotRunTimeout)
	defer cancel()
	env := pluginSnapshotEnv.Load()

	// Feature off first (ADR-0270 section 5, contract B2): record each
	// declared snapshot's switch and send the deletes due. A delete that
	// stays pending waits for its own backoff and never holds back the
	// uploads below (review G3); only the cloud's 429 pauses everything.
	delOpts := pluginsnapshotupload.DeleteOptions{Now: pluginSnapshotNow}
	if env != nil && pluginSnapshotObserveDue(pluginSnapshotNow()) {
		delOpts.Declared, delOpts.SwitchState = env.Declared, env.SwitchState
	}
	dres := pluginsnapshotupload.RunDeletes(ctx, repo, pluginsnapshotupload.NewHTTPDeleter(httpClient, m.EndpointURL, m.StoreID, m.MerchantToken), delOpts)
	if dres.Deleted > 0 {
		if dres.LastCode != "" {
			logging.L().Infof("cloudsync: plugin snapshot delete: %d done (last answer %s)", dres.Deleted, dres.LastCode)
		} else {
			logging.L().Infof("cloudsync: plugin snapshot delete: %d done", dres.Deleted)
		}
	}
	if dres.RetryAfter > 0 {
		return pluginSnapshotFailed("plugin snapshot delete", dres)
	}
	if dres.Failed || dres.Kept > 0 {
		pluginSnapshotDeleteKept(dres)
	}

	has, err := repo.HasSendable(ctx, now)
	if err != nil {
		logging.L().Warnf("cloudsync: plugin snapshot upload: %v", err)
		return true
	}
	if !has {
		pluginSnapshotWarned.Store(false)
		return false
	}
	var opts pluginsnapshotupload.Options
	if env != nil {
		opts.Allowed, opts.Version = env.Allowed, env.Version
	}
	res := pluginsnapshotupload.Run(ctx, repo, pluginsnapshotupload.NewHTTPPutter(httpClient, m.EndpointURL, m.StoreID, m.MerchantToken), opts)
	if !res.Failed {
		pluginSnapshotWarned.Store(false)
		if res.Sent > 0 || res.Held > 0 {
			logging.L().Infof("cloudsync: plugin snapshot upload: %d sent, %d held back (gate closed)", res.Sent, res.Held)
		}
		return false
	}
	return pluginSnapshotFailed("plugin snapshot upload", res)
}

// pluginSnapshotFailed records a failed upload or delete run: the cloud's
// pause (429), a refusal report, and one log line of codes and counts (Warn
// the first time, Info until a clean run). It always reports failing.
func pluginSnapshotFailed(what string, res pluginsnapshotupload.Result) bool {
	if res.RetryAfter > 0 {
		pluginSnapshotHold.mu.Lock()
		pluginSnapshotHold.until = time.Now().Add(res.RetryAfter)
		pluginSnapshotHold.mu.Unlock()
	}
	if res.StopStatus != 0 {
		reportRefusal("plugin snapshot", res.StopStatus, res.StopCode) // ADR-0222: only a 401 with an envelope code counts
	}
	logf := logging.L().Infof
	if pluginSnapshotWarned.CompareAndSwap(false, true) {
		logf = logging.L().Warnf
	}
	switch {
	case res.RetryAfter > 0:
		logf("cloudsync: %s rate limited; the snapshots wait %s", what, res.RetryAfter)
	case res.StopStatus != 0:
		logf("cloudsync: %s not accepted (%d %s); the snapshots wait", what, res.StopStatus, res.StopCode)
	case res.Err != nil:
		logf("cloudsync: %s failed (kept and re-sent on the next trigger): %v", what, res.Err)
	default:
		logf("cloudsync: %s: %d sent, %d refused by the cloud (last code %s)", what, res.Sent, res.Refused, res.LastCode)
	}
	return true
}

// pluginSnapshotDeleteKept logs deletes left pending (each waits for its own
// retry) or a delete run cut short by a store error, and reports a 401 like
// the upload does. Codes and counts only. It does not fail the run: the
// uploads go on (review G3).
func pluginSnapshotDeleteKept(res pluginsnapshotupload.Result) {
	if res.StopStatus != 0 {
		reportRefusal("plugin snapshot", res.StopStatus, res.StopCode) // ADR-0222: only a 401 with an envelope code counts
	}
	switch {
	case res.StopStatus != 0:
		logging.L().Infof("cloudsync: plugin snapshot delete: %d kept for a later try (last answer %d %s)", res.Kept, res.StopStatus, res.StopCode)
	case res.Err != nil:
		logging.L().Infof("cloudsync: plugin snapshot delete: %d kept for a later try: %v", res.Kept, res.Err)
	default:
		logging.L().Infof("cloudsync: plugin snapshot delete: %d kept for a later try", res.Kept)
	}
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
