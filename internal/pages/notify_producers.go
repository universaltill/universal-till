package pages

// The core producers of the notification centre (ADR-0193, ut-docs#6387): the
// "update available" row and the "updated to" release-notes row. Both are
// local writes raised on a state change only, never from a request render,
// never on the sale path, and only while the centre is on (flag off = the
// status-bar chips behave exactly as before). Neither row carries plan, price
// or cloud text, and nothing here installs anything: the button only opens
// Settings or the help page.

import (
	"context"
	"strconv"
	"sync"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/releasenotes"
	"github.com/universaltill/universal-till/internal/updates"
)

// keyLister is the part of *notify.Service the update reconcile needs to drop a
// row that is no longer newer than the running build.
type keyLister interface {
	ListKeys(ctx context.Context, kind string) ([]string, error)
}

// reconcileUpdateNotification raises or resolves the update.available row from
// the current update state. Idempotent: the same state raises the same row
// (nothing written), a newer version supersedes the older row.
func reconcileUpdateNotification(ctx context.Context, n notify.Notifier, st httpx.UpdateState, latest, running string) {
	if !notify.CenterOn() || n == nil {
		return
	}
	log := logging.L()
	if st == httpx.UpdateNone {
		if httpx.UpdateLatest() != "" {
			// Checked and nothing newer (or held back): no row.
			if err := n.Resolve(ctx, notify.KindUpdateAvailable, ""); err != nil {
				log.Warnf("notifications: resolve update row: %v", err)
			}
			return
		}
		// Latest unknown (offline, before the first check): keep what exists,
		// except a row that is not newer than what is running (the till was
		// updated since).
		if kl, ok := n.(keyLister); ok {
			keys, err := kl.ListKeys(ctx, notify.KindUpdateAvailable)
			if err != nil {
				log.Warnf("notifications: list update rows: %v", err)
				return
			}
			for _, k := range keys {
				if !updates.Newer(k, running) {
					if err := n.Resolve(ctx, notify.KindUpdateAvailable, k); err != nil {
						log.Warnf("notifications: resolve stale update row: %v", err)
					}
				}
			}
		}
		return
	}
	if latest == "" {
		return
	}
	it := notify.Item{
		Kind: notify.KindUpdateAvailable, Key: latest, Variant: string(st),
		Params: map[string]string{"version": "v" + latest},
	}
	if st == httpx.UpdateBlocked {
		it.Target = "help.updates" // what to do about it, not the Update card that cannot act
	}
	if _, err := n.Raise(ctx, it); err != nil {
		log.Warnf("notifications: raise update row: %v", err)
	}
}

// reconcileReleaseNotesNotification raises the "updated to" row for a version
// whose notes have not been seen (tag is releasenotes.NoticeVersion()). An
// empty tag raises nothing and resolves nothing: an already-raised row lives
// until it expires or is purged.
func reconcileReleaseNotesNotification(ctx context.Context, n notify.Notifier, tag string) {
	if !notify.CenterOn() || n == nil || tag == "" {
		return
	}
	if _, err := n.Raise(ctx, notify.Item{
		Kind: notify.KindUpdateReleaseNotes, Key: tag, Params: map[string]string{"version": tag},
	}); err != nil {
		logging.L().Warnf("notifications: raise release-notes row: %v", err)
	}
}

// reconcilePluginUpdateNotification keeps the update.plugins row in step with
// the published pending-plugin-update state (ut-docs#7578). The key is the
// pending set's fingerprint, so the same set is a no-op and a changed one
// supersedes. Count 0 resolves; an unknown state never reaches here (a failed
// check publishes nothing, and reconcileAll gates on PendingUpdatesKnown).
func reconcilePluginUpdateNotification(ctx context.Context, n notify.Notifier, s plugins.PendingUpdateStatus) {
	if !notify.CenterOn() || n == nil {
		return
	}
	log := logging.L()
	if s.Count <= 0 {
		if err := n.Resolve(ctx, notify.KindUpdatePlugins, ""); err != nil {
			log.Warnf("notifications: resolve plugin-update row: %v", err)
		}
		return
	}
	it := notify.Item{
		Kind: notify.KindUpdatePlugins, Key: s.Key, Variant: "install",
		Params: map[string]string{"count": strconv.Itoa(s.Count)},
	}
	if s.MainTillURL != "" {
		it.Variant, it.Target = "from_main", "settings.tills_others"
	}
	if _, err := n.Raise(ctx, it); err != nil {
		log.Warnf("notifications: raise plugin-update row: %v", err)
	}
}

// reconcileAllNotifications is the whole set, used at boot and when the centre
// is switched on so rows appear at once.
func reconcileAllNotifications(ctx context.Context, d *common.Deps) {
	if d == nil || d.Notify == nil {
		return
	}
	st, latest := httpx.CurrentUpdateState()
	reconcileUpdateNotification(ctx, d.Notify, st, latest, buildinfo.Version)
	reconcileReleaseNotesNotification(ctx, d.Notify, releasenotes.NoticeVersion())
	if plugins.PendingUpdatesKnown() {
		reconcilePluginUpdateNotification(ctx, d.Notify, plugins.CurrentPendingUpdates())
	}
}

var (
	updateReconcileMu   sync.Mutex
	updateReconcileFunc func()
)

// setUpdateReconcile installs the closure setAutoUpdateStuck and the status
// hook call (the latest tills' Deps wins, as with every boot-time global).
func setUpdateReconcile(fn func()) {
	updateReconcileMu.Lock()
	updateReconcileFunc = fn
	updateReconcileMu.Unlock()
}

func runUpdateReconcile() {
	updateReconcileMu.Lock()
	fn := updateReconcileFunc
	updateReconcileMu.Unlock()
	if fn != nil {
		fn()
	}
}

// setAutoUpdateStuck publishes the scheduler's stuck decision and, when it
// changed, refreshes the update row (the variant flips to or from "blocked").
func setAutoUpdateStuck(v bool) {
	prev := updates.AutoUpdateStuck()
	updates.SetAutoUpdateStuck(v)
	if prev != v {
		runUpdateReconcile()
	}
}

// onNotificationRead returns the per-kind callback run when a row goes from
// unread to read, or nil. Kinds stay data-only in internal/notify.
func onNotificationRead(kind string) func(ctx context.Context, d *common.Deps, row notify.Row) {
	if kind == notify.KindUpdateReleaseNotes {
		return releaseNotesRowRead
	}
	return nil
}

// releaseNotesRowRead marks the version's notes seen, so turning the centre
// off later does not bring the status-bar chip back.
func releaseNotesRowRead(ctx context.Context, d *common.Deps, row notify.Row) {
	if d == nil || d.Settings == nil || row.Key != releasenotes.Tag(buildinfo.Version) {
		return
	}
	if err := markReleaseNotesSeen(ctx, d.Settings, buildinfo.Version); err != nil {
		logging.L().Warnf("notifications: mark release notes seen: %v", err)
	}
}
