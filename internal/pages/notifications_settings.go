package pages

// ADR-0193 (ut-docs#6384): the notification centre's dark switch. Pass A has
// no Settings card (a visible switch would change the flag-off till); the
// switch is this route, used by e2e, docs-shots, the UX gate and support.

import (
	"context"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/cloudnotice"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/memavail"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/updates"
)

// initNotifications builds the notification service into Deps, registers the
// target availability checks and loads the flag from settings once.
func initNotifications(ctx context.Context, d *common.Deps) {
	if d == nil || d.Db == nil {
		return
	}
	d.Notify = notify.NewService(data.NewNotificationRepo(d.Db), memavail.Available).
		WithCloudVisible(accountLinkOutAllowed)
	v, _, err := data.NewSettingsRepo(d.Db).Get(ctx, data.NotificationsEnabledSettingsKey)
	notify.SetCenterOn(err == nil && cloudnotice.Truthy(v))
	// The channel decides whether the Update card can act; a target that cannot
	// is shown as "not available on this till", never as a dead button.
	notify.SetAvailable("settings.update", func() bool { return buildinfo.CurrentChannel().InAppUpdateAllowed() })
	// Producers (ut-docs#6387): a stored update check and a change of the
	// auto-update stuck decision refresh the update row; both are no-ops while
	// the centre is off. The release-notes row is raised here, not from
	// recordRunningVersion, which runs before d.Notify exists.
	reconcile := func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		st, latest := httpx.CurrentUpdateState()
		reconcileUpdateNotification(c, d.Notify, st, latest, buildinfo.Version)
	}
	setUpdateReconcile(reconcile)
	updates.SetStatusHook("notifications", func(updates.Status) { runUpdateReconcile() })
	// ut-docs#7578: the pending-plugin-update row follows every publish that
	// changes the pending set; a failed check publishes nothing.
	plugins.SetPendingUpdatesObserver(func(s plugins.PendingUpdateStatus) {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		reconcilePluginUpdateNotification(c, d.Notify, s)
	})
	reconcileAllNotifications(ctx, d)
}

func registerNotificationsSettings(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/settings/notifications", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		_ = r.ParseForm()
		on := r.Form.Get("enabled") == "on" || r.Form.Get("enabled") == "1"
		val := "false"
		if on {
			val = "true"
		}
		if err := data.NewSettingsRepo(d.Db).SetMany(r.Context(), map[string]string{data.NotificationsEnabledSettingsKey: val}); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "settings_notifications", err)
			return
		}
		// Local rows are kept when switched off (no personal data; read marks
		// survive a toggle); nothing is raised while off.
		notify.SetCenterOn(on)
		notify.Touch()
		if on {
			reconcileAllNotifications(r.Context(), d) // rows appear at once
		}
		settingsAudit(r, data.NewPOSRepo(d.Db), elevationCheck{ActorID: settingsActorID(r)}, "settings", data.NotificationsEnabledSettingsKey, "notifications_enabled_changed", map[string]any{"enabled": on})
		w.Header().Set("HX-Trigger", "notifications-changed")
		w.WriteHeader(http.StatusNoContent)
	})
}
