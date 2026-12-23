package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// The in-place grant of net:payment_broker (ADR-0198 3.1). A store install
// grants it to a plugin with a payment entry (ADR-0198 amendment, owner
// 2026-12-23; plugins.installGrantsPermission); every other row is stored
// ungranted (an install from before that rule, a manual import, a revoked
// grant) and a manager grants it explicitly. The only place saying so was Settings >
// Tap to Pay, which a till without a tap bridge never shows: a card-machine
// plugin then drew nothing at all (its payment_connect call is refused, and an
// empty document hides its card). This file puts the same explicit, audited
// manager grant where the manager is: one card per waiting plugin on
// Settings > Payments > Card readers and on the plugin's own setup page.
//
// Tap to Pay keeps its own page: there the grant is one step of a checklist
// (device, Apple's terms, account) and covers device:tap_to_pay too. This card
// grants net:payment_broker only, and only on a till that may hold a provider
// connection (providerConnectBackend.Available): the reader app, an additional
// till and a kiosk keep today's behaviour.
//
// Nothing here names a provider: a plugin is asked for when it declares the
// permission and has a payments.providers setup entry or a payment entry with
// a connect block.

// connectAllowRoute is the grant route. The form carries the plugin id only;
// the permission is fixed.
const connectAllowRoute = "/settings/card-readers/allow-connect"

// connectAllowAction is the grant the session and the PIN's owner must hold:
// the same one the generic permission grant and the Tap to Pay grant ask.
const connectAllowAction = "plugin_management"

// connectAsk is one plugin waiting for the manager's permission.
type connectAsk struct {
	PluginID, PluginName string
	// MsgID is the id of the card's status line (the PIN dialog's hint lands there).
	MsgID string
}

// connectAllowView is what payment_connect_allow.html draws.
type connectAllowView struct {
	Asks []connectAsk
	// CanAllow: the viewer may grant (plugin_management); otherwise the card
	// says who can, with no button the POST would refuse.
	CanAllow bool
}

// hasConnectBlock: the payment entry's config declares a connect flow.
func hasConnectBlock(configJSON string) bool {
	var c struct {
		Connect json.RawMessage `json:"connect"`
	}
	return configJSON != "" && json.Unmarshal([]byte(configJSON), &c) == nil && len(c.Connect) > 0 && string(c.Connect) != "null"
}

// connectAsks lists the active payment plugins that declared
// net:payment_broker and do not hold it, by name. Empty on a till that may not
// hold a provider connection. Never audits a denial (it runs on page loads).
func connectAsks(ctx context.Context, d *common.Deps) []connectAsk {
	if d == nil || d.Db == nil || !providersSlotAvailable(ctx, d) {
		return nil
	}
	repo := data.NewPluginRepo(d.Db)
	names := map[string]string{}
	if pages, err := repo.ListPageEntries(ctx); err == nil {
		for _, e := range pages {
			if e.Slot == plugins.ProvidersSlot {
				names[e.PluginID] = e.PluginName
			}
		}
	}
	if pays, err := repo.ListPaymentEntries(ctx); err == nil {
		for _, e := range pays {
			if hasConnectBlock(e.ConfigJSON) {
				names[e.PluginID] = e.PluginName
			}
		}
	}
	var out []connectAsk
	for id, name := range names {
		granted, declared, err := repo.CheckPermission(ctx, id, plugins.BrokerNetPermission)
		if err != nil || !declared || granted {
			continue
		}
		if strings.TrimSpace(name) == "" {
			name = id
		}
		out = append(out, connectAsk{PluginID: id, PluginName: name, MsgID: connectAllowMsgID(id)})
	}
	sort.Slice(out, func(a, b int) bool {
		if la, lb := strings.ToLower(out[a].PluginName), strings.ToLower(out[b].PluginName); la != lb {
			return la < lb
		}
		return out[a].PluginID < out[b].PluginID
	})
	return out
}

// connectAllowFor is the card(s) for a page: every waiting plugin (pluginID
// ""), or only pluginID's own on its setup page.
func connectAllowFor(d *common.Deps, r *http.Request, pluginID string) connectAllowView {
	v := connectAllowView{CanAllow: canPerform(d, r, connectAllowAction)}
	for _, a := range connectAsks(r.Context(), d) {
		if pluginID == "" || a.PluginID == pluginID {
			v.Asks = append(v.Asks, a)
		}
	}
	return v
}

// registerConnectAllow serves the grant: a manager session, the manager's PIN
// (core's own dialog), exactly net:payment_broker, exactly a plugin that is
// waiting for it. Audited twice, as every grant is: the permission audit of
// plugins.GrantPermission and a row naming who approved.
func registerConnectAllow(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /settings/card-readers/allow-connect", func(w http.ResponseWriter, r *http.Request) {
		if readerSettingsDenied(d, w, r) {
			return
		}
		if !canPerform(d, r, connectAllowAction) {
			httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		pluginID := strings.TrimSpace(r.PostForm.Get("plugin_id"))
		// Never trust the form: the plugin must be waiting right now.
		var ask *connectAsk
		for _, a := range connectAsks(r.Context(), d) {
			if pluginID != "" && a.PluginID == pluginID {
				ask = &a
				break
			}
		}
		if ask == nil {
			httpx.RenderError(w, r, http.StatusConflict, "card_reader.allow.not_waiting", nil)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		elev := checkStepUp(d, r, connectAllowAction, r.PostForm.Get("override_pin"))
		if elev.Outcome != elevated {
			renderElevationPromptCtx(w, r, connectAllowRoute, "#"+ask.MsgID,
				httpx.T(locale, "card_reader.allow.approve_summary"),
				[]elevationHiddenField{{Name: "plugin_id", Value: ask.PluginID}}, elev, false, ask.PluginName, "")
			return
		}
		if err := plugins.GrantPermission(r.Context(), d.Db, ask.PluginID, plugins.BrokerNetPermission); err != nil {
			logging.L().Errorf("payment connect: grant %s: %v", plugins.BrokerNetPermission, err)
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "common.error.server", "payment-connect-allow", err)
			return
		}
		plugins.SharedBus(d.Db).BumpGeneration()
		settingsAudit(r, data.NewPOSRepo(d.Db), elev, "plugin", ask.PluginID,
			"payment_connect.permission_granted", map[string]any{"plugin_id": ask.PluginID, "permissions": []string{plugins.BrokerNetPermission}})
		// The page is drawn again: the Allow card is gone and the plugin's own
		// card (now allowed to look) takes its place.
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Refresh", "true")
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/settings/card-readers", http.StatusSeeOther)
	})
}

// connectAllowMsgID is the status line of one plugin's Allow card (the PIN
// dialog's hint lands there). The entry id is id-safe whatever the plugin id.
func connectAllowMsgID(pluginID string) string {
	return "payment-connect-allow-msg-" + pluginSlotEntryID(data.PageEntryRow{PluginID: pluginID})
}
