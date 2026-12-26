package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"html"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db/plugindb"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/internal/uislot"
)

func registerPluginAPI(mux *http.ServeMux, d *common.Deps) {
	// ADR-0287 review R4: whether an urgent payment plugin switch runs, for the
	// sale screen's waiting request. A GET, so it never waits at the gate.
	mux.HandleFunc("GET /api/plugin-switch", urgentSwitchStatus(d))
	// Grant/revoke permissions
	mux.HandleFunc("/api/plugins/permissions/grant", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}

		if err := r.ParseForm(); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "plugins.error.malformed_form", "plugin_grant_parseform", err)
			return
		}

		pluginID := strings.TrimSpace(r.Form.Get("plugin_id"))
		permission := strings.TrimSpace(r.Form.Get("permission"))

		if pluginID == "" || permission == "" {
			http.Error(w, "missing required fields: plugin_id, permission", http.StatusBadRequest)
			return
		}

		if err := plugins.GrantPermission(r.Context(), d.Db, pluginID, permission); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.grant_failed", "plugin_grant", err)
			return
		}
		// A fresh grant can change what a subscribed plugin answers (e.g.
		// events:receive turning cached declines into real overrides) —
		// drop cached ".ask" answers (ut-docs#222 review finding).
		plugins.SharedBus(d.Db).BumpGeneration()
		if d.Pm != nil {
			d.Pm.Wasm.RefreshNetworkTime(r.Context(), d.Db, pluginID)
		}

		locale := httpx.ResolveLocale(w, r)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(html.EscapeString(httpx.T(locale, "plugins.permission.granted"))))
	})

	mux.HandleFunc("/api/plugins/permissions/revoke", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}

		if err := r.ParseForm(); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "plugins.error.malformed_form", "plugin_revoke_parseform", err)
			return
		}

		pluginID := strings.TrimSpace(r.Form.Get("plugin_id"))
		permission := strings.TrimSpace(r.Form.Get("permission"))

		if pluginID == "" || permission == "" {
			http.Error(w, "missing required fields: plugin_id, permission", http.StatusBadRequest)
			return
		}

		// ADR-0235: the on-reader app takes cards through these two grants;
		// revoking either would end card payment there with no hint.
		if buildinfo.OnReaderApp() && (permission == plugins.TapDevicePermission || permission == plugins.BrokerNetPermission) {
			common.LocalizedError(w, r, http.StatusForbidden, "plugins.error.reader_permission_locked")
			return
		}

		if err := plugins.RevokePermission(r.Context(), d.Db, pluginID, permission); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.revoke_failed", "plugin_revoke", err)
			return
		}
		// Revoking must take effect on the NEXT recompute, as it did
		// pre-cache: Ask skips permission-denied subscribers, but only a
		// generation bump makes the cache re-ask (ut-docs#222 review finding).
		plugins.SharedBus(d.Db).BumpGeneration()
		if d.Pm != nil {
			d.Pm.Wasm.RefreshNetworkTime(r.Context(), d.Db, pluginID)
		}

		locale := httpx.ResolveLocale(w, r)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(html.EscapeString(httpx.T(locale, "plugins.permission.revoked"))))
	})

	// Update trust level
	mux.HandleFunc("/api/plugins/trust", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}

		if err := r.ParseForm(); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "plugins.error.malformed_form", "plugin_trust_parseform", err)
			return
		}

		pluginID := strings.TrimSpace(r.Form.Get("plugin_id"))
		trustLevel := strings.TrimSpace(r.Form.Get("trust_level"))

		if pluginID == "" || trustLevel == "" {
			http.Error(w, "missing required fields: plugin_id, trust_level", http.StatusBadRequest)
			return
		}

		// ADR-0194: "system" is what marks a plugin that ships inside the app
		// (the Built in group, the uninstall refusal, the set a main till
		// serves to its satellites). It is not a level a manager changes.
		if isBundledInstalled(r.Context(), d, pluginID) {
			common.LocalizedError(w, r, http.StatusConflict, "plugins.manage.error.bundled_trust_fixed")
			return
		}

		if err := plugins.UpdatePluginTrustLevel(r.Context(), d.Db, pluginID, trustLevel); err != nil {
			if errors.Is(err, plugins.ErrInvalidTrustLevel) {
				common.LogAndLocalizedError(w, r, http.StatusBadRequest, "plugins.error.trust_update_failed", "plugin_trust_invalid", err)
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.trust_update_failed", "plugin_trust_update", err)
			return
		}

		locale := httpx.ResolveLocale(w, r)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(html.EscapeString(httpx.T(locale, "plugins.trust.level_updated"))))
	})

	// T017: Marketplace plugin installation endpoints (009-cloud-marketplace Phase 4)
	mux.HandleFunc("POST /api/plugins/install-from-marketplace", handleInstallFromMarketplace(d))
	mux.HandleFunc("POST /api/plugins/{id}/enable", handleEnablePlugin(d))
	mux.HandleFunc("POST /api/plugins/{id}/disable", handleDisablePlugin(d))
	mux.HandleFunc("POST /api/plugins/{id}/uninstall", handleUninstallPlugin(d))
	mux.HandleFunc("POST /api/plugins/{id}/update", handleUpdatePlugin(d))
	mux.HandleFunc("POST /api/plugins/{id}/rollback", handleRollbackPlugin(d))
	mux.HandleFunc("GET /api/plugins/{id}/versions", handleListPluginVersions(d))
	mux.HandleFunc("GET /api/plugins/check-updates", handleCheckUpdates(d))
	mux.HandleFunc("POST /api/plugins/import-from-file", handleImportFromFile(d))
	mux.HandleFunc("GET /api/plugins/{id}/export", handleExportPlugin(d))
	mux.HandleFunc("GET /api/plugins/{id}/data/status", handlePluginDataStatus(d))
	mux.HandleFunc("POST /api/plugins/{id}/data/delete", handleDeletePluginData(d))
}

// pluginDataReason is the translated reason a plugin's data is retained: the
// manifest's retention.reason_key when the locale has it, else the generic
// text. A manifest-supplied key never reaches the screen untranslated.
func pluginDataReason(locale, reasonKey string) string {
	if reasonKey != "" {
		if s, ok := httpx.TExact(locale, reasonKey); ok && s != "" {
			return s
		}
	}
	return httpx.T(locale, "plugins.data.delete_now.retained")
}

// handlePluginDataStatus reports what is kept of an uninstalled plugin's data.
func handlePluginDataStatus(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		id := r.PathValue("id")
		if plugins.ValidatePluginID(id) != nil {
			http.Error(w, "invalid plugin id", http.StatusBadRequest)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "application/json")
		info, err := plugins.DataManager().RemovedInfo(id)
		if errors.Is(err, plugindb.ErrNotRemoved) {
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"removed": false, "message": httpx.T(locale, "plugins.data.delete_now.none")}, "error": nil})
			return
		}
		if err != nil {
			log.Printf("plugin data status %s: %v", id, err)
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": httpx.T(locale, "common.error.server")})
			return
		}
		out := map[string]any{
			"removed":  true,
			"retained": info.Retained,
		}
		if !info.Retained {
			// Held data is not deleted automatically, so only the soft-delete
			// case carries the "then deleted" message and date (ut-docs#7240).
			out["purge_after"] = info.PurgeAfter.Format("2006-01-02")
			out["message"] = httpx.T(locale, "plugins.data.delete_now.removed_kept_days")
		}
		if info.RetentionUnknown {
			// ut-docs#7240: held with no end date; no retain_until to show.
			out["retention_unknown"] = true
			out["reason"] = httpx.T(locale, "plugins.data.delete_now.retention_unknown")
		} else if info.Retained {
			out["retain_until"] = info.RetainUntil.Format("2006-01-02")
			out["reason_key"] = info.ReasonKey
			out["reason"] = pluginDataReason(locale, info.ReasonKey)
		}
		json.NewEncoder(w).Encode(map[string]any{"data": out, "error": nil})
	}
}

// handleDeletePluginData is the operator's "delete data now" for an
// uninstalled plugin: manager only, explicit confirm=yes, audited, and refused
// (409, with the translated retention reason) while keep_years runs.
func handleDeletePluginData(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		id := r.PathValue("id")
		if plugins.ValidatePluginID(id) != nil {
			http.Error(w, "invalid plugin id", http.StatusBadRequest)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		if r.FormValue("confirm") != "yes" {
			common.LocalizedError(w, r, http.StatusBadRequest, "plugins.data.delete_now.confirm")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, msg string, extra map[string]any) {
			w.WriteHeader(status)
			body := map[string]any{"data": extra, "error": msg}
			json.NewEncoder(w).Encode(body)
		}
		info, infoErr := plugins.DataManager().RemovedInfo(id)
		err := plugins.DeletePluginDataNow(r.Context(), id)
		switch {
		case errors.Is(err, plugindb.ErrRetentionUnknown): // before ErrRetained, which it wraps
			fail(http.StatusConflict, httpx.T(locale, "plugins.data.delete_now.retention_unknown"), map[string]any{"retention_unknown": true})
			return
		case errors.Is(err, plugindb.ErrRetained):
			extra := map[string]any{"reason_key": info.ReasonKey, "retain_until": info.RetainUntil.Format("2006-01-02")}
			fail(http.StatusConflict, pluginDataReason(locale, info.ReasonKey), extra)
			return
		case errors.Is(err, plugindb.ErrNotRemoved):
			fail(http.StatusNotFound, httpx.T(locale, "plugins.data.delete_now.none"), nil)
			return
		case err != nil:
			log.Printf("plugin data delete %s: %v", id, err)
			fail(http.StatusInternalServerError, httpx.T(locale, "common.error.server"), nil)
			return
		}
		payload := map[string]any{"purged_dir": filepath.Base(info.Dir)}
		if infoErr != nil {
			payload = map[string]any{}
		}
		if err := data.NewPluginRepo(d.Db).InsertAudit(r.Context(), nil, "plugin_data_delete_now", id, payload, time.Now()); err != nil {
			log.Printf("warning: audit plugin data delete %s: %v", id, err)
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"deleted": true}, "error": nil})
	}
}

// handleInstallFromMarketplace handles marketplace plugin installation (T017)
func handleInstallFromMarketplace(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			writeInstallResponse(w, http.StatusForbidden, false, "manager or admin required", "plugins.install.error.forbidden")
			return
		}
		ctx := r.Context()
		// ut-docs#460: the installed plugin set is primary-authoritative,
		// like the enrol-token/revoke handlers in sync_api.go — reject on a
		// replica (no proxying), pointing the operator at the primary. The
		// sync pull tick (syncPullPlugins) brings the primary's set here
		// automatically within ~30s.
		if d.SyncPrimaryURL(ctx) != "" {
			writeInstallResponse(w, http.StatusConflict, false, "", "plugins.install.error.replica_use_primary")
			return
		}
		statusStore := plugins.NewInstallStatusStore(d.Db)

		// Parse request
		var req struct {
			ListingID   string `json:"listing_id"`
			AcceptTerms bool   `json:"accept_terms"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeInstallResponse(w, http.StatusBadRequest, false, "", "plugins.install.error.invalid_request")
			return
		}

		if req.ListingID == "" {
			writeInstallResponse(w, http.StatusBadRequest, false, "", "plugins.install.error.invalid_request")
			return
		}

		// ADR-0194 (Apple 2.5.2): the App Store build never installs a code
		// plugin from the marketplace; the first-party payment plugins are
		// bundled and switched on instead. Before any status record, terms
		// gate or network use.
		listingType, codeErr := refuseCodeInstall(d, req.ListingID)
		if codeErr != nil {
			writeInstallResponse(w, http.StatusForbidden, false, "", plugins.CodeInstallRefusedMsgID)
			return
		}

		// ut-docs#4791: an install on an unregistered till registers it, so
		// the cloud terms must be accepted first. Gated before the status
		// record below so a refusal leaves no "requested" state behind.
		refuse, gerr := termsGateLazyRegistration(ctx, d, req.AcceptTerms, httpx.RequestLocale(r))
		if gerr != nil {
			log.Printf("install from marketplace: record terms acceptance: %v", gerr)
			writeInstallResponse(w, http.StatusInternalServerError, false, "", "settings.error.save_failed")
			return
		}
		if refuse {
			writeInstallResponse(w, http.StatusPreconditionRequired, false, "", "settings.enrol.terms_required")
			return
		}

		// Install directly from the listing ID. The download-token endpoint
		// resolves the approved release for the listing, and the installer verifies
		// the Ed25519 signature and manifest compatibility (device_arch,
		// min_pos_version) itself — the signed manifest is the source of truth. We
		// deliberately do not parse the marketplace catalog here: its summary schema
		// differs from the client model, and the manifest check is authoritative.
		systemArch := fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH)
		_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
			ListingID: req.ListingID,
			State:     plugins.InstallStateRequested,
		})

		// Store registration is lazy: an install is the first interaction
		// that needs a store identity, so enrol here if the till hasn't yet.
		// The effective config fills any fields the operator didn't set.
		effCfg := enroll.EnsureRegistered(ctx, d.Cfg, d.Settings)
		// ut-docs#5145: the cloud refused to re-register this till (it was in
		// use recently). Say so, in the install result, instead of failing on
		// the missing credential further down; Settings has the date.
		if _, blocked := registerBlocked(ctx, d); blocked && !enroll.CredentialsComplete(effCfg.Marketplace) {
			_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
				ListingID:  req.ListingID,
				State:      plugins.InstallStateFailed,
				MessageKey: "plugins.install.error.device_live",
				Retryable:  true,
			})
			writeInstallResponse(w, http.StatusConflict, false, "", "plugins.install.error.device_live")
			return
		}
		// ut-docs#7657: the lazy registration above applies the ADR-0200
		// honesty guards; when one of them kept this till unregistered, say
		// why instead of failing on the missing credential further down.
		if key, refused := lazyRegisterRefusalKey(ctx, d, effCfg); refused {
			_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
				ListingID:  req.ListingID,
				State:      plugins.InstallStateFailed,
				MessageKey: key,
				Retryable:  false,
			})
			writeInstallResponse(w, http.StatusConflict, false, "", key)
			return
		}
		checkinAfterRegistration(d, effCfg) // ADR-0148 §2: an operator's install
		// The signing key is fetched lazily (ADR-0148 audit item 3).
		effCfg = enroll.EnsureSigningKey(ctx, d.Cfg, d.Settings)
		client := marketplace.NewClient(&effCfg.Marketplace)
		installer, err := plugins.NewMarketplaceInstaller(&effCfg, client, d.Db)
		if err != nil {
			_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
				ListingID:  req.ListingID,
				State:      plugins.InstallStateFailed,
				MessageKey: "plugins.install.error.configuration",
				Retryable:  false,
			})
			writeInstallResponse(w, http.StatusInternalServerError, false, "", "plugins.install.error.configuration")
			return
		}
		result, err := installer.Install(ctx, plugins.MarketplaceInstallRequest{
			ListingID:     req.ListingID,
			CanonicalType: listingType,
			TrustTier:     listingCatalogTier(d, req.ListingID),
			MerchantID:    effCfg.Marketplace.ClientID,
			StoreID:       effCfg.Marketplace.StoreID,
			DeviceID:      marketplace.DeviceIDFromConfig(&effCfg.Marketplace),
			DeviceArch:    systemArch,
			OnStateChange: func(state plugins.InstallLifecycleState) {
				_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
					ListingID: req.ListingID,
					State:     state,
				})
			},
		})
		if err != nil {
			failure := plugins.ClassifyInstallError(err, storeHasOwner(ctx, d.Settings))
			_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
				ListingID:  req.ListingID,
				State:      plugins.InstallStateFailed,
				MessageKey: failure.MessageKey,
				Retryable:  failure.Retryable,
			})
			writeInstallResponse(w, http.StatusBadRequest, false, "", failure.MessageKey)
			return
		}
		_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
			ListingID:      req.ListingID,
			PluginID:       result.PluginID,
			PluginName:     result.Name,
			CurrentVersion: result.Version,
			State:          plugins.InstallStateActive,
		})

		// ut-docs#1370: the German tax plugin is now durably active — fold
		// the catalog's pre-existing pinned takeaway rates into its
		// takeaway_rate_overrides (add-only). Best-effort: the install has
		// succeeded regardless, so a failure is logged, never surfaced as
		// an install error.
		reconcileTaxDeTakeawayOverridesIfActivated(ctx, d.Db, result.PluginID)

		// Reload plugin manager to pick up the new plugin and rebuild the
		// nav so newly registered pages appear immediately (serialized —
		// the sync-pull goroutine runs the same sequence).
		if err := d.ReloadPlugins(ctx); err != nil {
			// Non-fatal - plugin is installed but won't show until restart
			log.Printf("Warning: failed to reload plugin manager: %v", err)
		}

		// ut-docs#1893: the setup wizard's synchronous install, its
		// background retry, and its own step-1 catalog tile all run
		// ut-docs#1074's locale catch-up (applyDerivedLocaleIfLanguagePackNowAvailable)
		// right after a "language" plugin installs — this marketplace
		// Plugins-store install is a fourth path to install one and was
		// never wired to it, so an operator installing a deferred RTL pack
		// from here got no locale switch. Must run AFTER ReloadPlugins
		// above: that's what wires the pack's locale files into
		// httpx.AvailableLocales(), which localeSafeToPreset (called
		// inside the catch-up) checks. Best-effort, same as the
		// takeaway-overrides reconcile above — the install has already
		// succeeded regardless.
		if locales, ok := languagePackLocalesForListing(ctx, client, req.ListingID); ok {
			for _, loc := range locales {
				applyDerivedLocaleIfLanguagePackNowAvailable(ctx, d, loc)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"data": map[string]interface{}{
				"success":     true,
				"message":     "",
				"message_key": "plugins.install.success",
				"plugin_id":   result.PluginID,
			},
			"error": nil,
		})
	}
}

// writeInstallResponse writes the { "data": …, "error": null|"…" } envelope
// universal-till/CLAUDE.md mandates (ut-docs#387). Every existing call site
// passes success=false (the success path above encodes its own richer body
// directly) so on failure data is null and error carries the most specific
// message available -- messageKey first (an i18n key the modal's JS already
// maps to localized text), falling back to the plain message some call sites
// use instead.
func writeInstallResponse(w http.ResponseWriter, status int, success bool, message string, messageKey string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if success {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"data": map[string]interface{}{
				"success":     success,
				"message":     message,
				"message_key": messageKey,
			},
			"error": nil,
		})
		return
	}
	errMsg := messageKey
	if errMsg == "" {
		errMsg = message
	}
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"data":  nil,
		"error": errMsg,
	})
}

// writeReplicaGuard answers a plugin mutation attempted on a replica
// (ut-docs#460): 409 with an i18n message key in the standard envelope —
// the plugins page maps the key to localized text client-side. Same
// reject-with-pointer precedent as sync_api.go's enrol-token handlers.
func writeReplicaGuard(w http.ResponseWriter, messageKey string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"data":  nil,
		"error": messageKey,
	})
}

// handleEnablePlugin handles enabling a plugin (T017)
func handleEnablePlugin(d *common.Deps) http.HandlerFunc {
	return setPluginActiveHandler(d, true, "enabled")
}

// setPluginActiveHandler flips the plugin's is_active flag and refreshes the
// manager + nav so the change takes effect immediately.
func setPluginActiveHandler(d *common.Deps, active bool, verb string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		ctx := r.Context()
		// ut-docs#460: plugin state (including is_active) is
		// primary-authoritative: the sync pull applies the main till's
		// enabled state to every replica (convergePluginSet,
		// followMarketplaceState, ut-docs#6666), so a replica-local toggle
		// would only be flipped back at the next tick — reject it.
		pluginID := r.PathValue("id")
		if d.SyncPrimaryURL(ctx) != "" {
			// A bundled plugin's switch is the main till's: it travels to this
			// satellite with the plugin set (convergePluginSet). Say so.
			if isBundledInstalled(ctx, d, pluginID) {
				writeReplicaGuard(w, "plugins.manage.error.bundled_main_till_controls")
				return
			}
			writeReplicaGuard(w, "plugins.manage.error.replica_use_primary")
			return
		}
		if pluginID == "" {
			http.Error(w, "plugin ID is required", http.StatusBadRequest)
			return
		}
		// The fiscal signing group — fiscal.sign.ask, fiscal.sign.start,
		// fiscal.sign.reconcile.ask (plugins.FiscalSignExclusiveEvents) —
		// is ONE EXCLUSIVE extension point (ADR-0041 Decision B, ADR-0044;
		// ut-docs#675, widened to the three-event group by ADR-0077 D3,
		// ut-docs#1520): only one TSE provider is meaningfully active on a
		// till at once, so enabling a second plugin that declares ANY
		// member while another plugin holds ANY member is refused HERE, at
		// install/enable time, naming the owning plugin — never at tender
		// time, mid-sale. The same check also runs at manifest-persist time
		// (plugins.PersistManifest), which install and update go through —
		// this handler covers re-enabling an installed-but-disabled plugin.
		// NOTE: tax.rate.ask is equally `exclusive` per ADR-0041 but has NO
		// equivalent enforcement today; retrofitting it is deliberately out
		// of this card's scope (it predates the mechanism) and needs its own
		// card.
		//
		// FAIL CLOSED on a DB error (review of ut-docs#675, B2): on a
		// compliance-relevant exclusive point, "couldn't verify ownership"
		// must refuse the enable and surface the error — never silently
		// skip the check and activate a possibly-second answerer.
		if active {
			if refusal := pluginEnableRefusal(ctx, d, pluginID); refusal != nil {
				if refusal.GuardKey != "" {
					writeReplicaGuard(w, refusal.GuardKey)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(refusal.Status)
				json.NewEncoder(w).Encode(map[string]interface{}{
					"data":  nil,
					"error": refusal.Msg,
				})
				return
			}
		}
		if err := data.NewPluginRepo(d.Db).SetPluginActive(ctx, nil, pluginID, active); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"data":  nil,
				"error": fmt.Sprintf("failed to %s plugin: %v", verb, err),
			})
			return
		}
		// ut-docs#1370: re-enabling the German tax plugin is an activation
		// — fold the catalog's pinned takeaway rates into its
		// takeaway_rate_overrides (add-only, a merchant-set entry is never
		// overwritten). Enable only, never on disable. Best-effort: the
		// flip has already landed, so a failure is logged, not surfaced.
		if active {
			reconcileTaxDeTakeawayOverridesIfActivated(ctx, d.Db, pluginID)
		}
		if err := d.ReloadPlugins(ctx); err != nil {
			log.Printf("warning: reload after %s %s: %v", verb, pluginID, err)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"data":  map[string]interface{}{"message": fmt.Sprintf("Plugin %s %s", pluginID, verb)},
			"error": nil,
		})
	}
}

// enableRefusal is why a plugin may not be switched on: Status is the HTTP
// status the manual path answers with (409 conflict / 500 lookup failure),
// GuardKey a localized replica-guard key when set (revoked), else Msg.
type enableRefusal struct {
	Status   int
	GuardKey string
	Msg      string
}

func (e *enableRefusal) Error() string {
	if e.GuardKey != "" {
		return "the marketplace has withdrawn this plugin version" // log text, English like other plugin_sync problems
	}
	return e.Msg
}

// pluginEnableRefusal is the enable gate shared by the manual enable handler
// and the replica's follow of the main till's switch (ut-docs#6666): revoked
// release, the fiscal-sign group, the layout preset and `fiscal.*` provides
// exclusivity. nil = allowed. Every lookup fails CLOSED. Local reads only.
func pluginEnableRefusal(ctx context.Context, d *common.Deps, pluginID string) *enableRefusal {
	pluginRepo := data.NewPluginRepo(d.Db)
	fail := func(status int, format string, args ...any) *enableRefusal {
		return &enableRefusal{Status: status, Msg: fmt.Sprintf(format, args...)}
	}
	// ut-docs#5658: a release the marketplace revoked stays off. Local
	// read, no network; fail closed on a DB error.
	if cur, found, getErr := pluginRepo.GetPlugin(ctx, pluginID, ""); getErr != nil {
		return fail(http.StatusInternalServerError, "cannot enable %s: revoked-release lookup failed: %v", pluginID, getErr)
	} else if found {
		if revErr := plugins.CheckNotRevoked(ctx, pluginRepo, nil, pluginID, cur.Version); revErr != nil {
			if errors.Is(revErr, plugins.ErrRevokedRelease) {
				return &enableRefusal{Status: http.StatusConflict, GuardKey: "plugins.manage.error.revoked"}
			}
			return fail(http.StatusInternalServerError, "cannot enable %s: %v", pluginID, revErr)
		}
	}
	declared := ""
	for _, ev := range plugins.FiscalSignExclusiveEvents {
		declares, hookErr := pluginRepo.HasActiveHook(ctx, pluginID, ev)
		if hookErr != nil {
			return fail(http.StatusInternalServerError, "cannot enable %s: exclusivity check for %s failed: %v", pluginID, ev, hookErr)
		}
		if declares {
			declared = ev
			break
		}
	}
	if declared != "" {
		ownerID, ownerName, heldEvent, found, ownerErr := plugins.FiscalSignExclusiveOwner(ctx, pluginRepo, nil, pluginID)
		if ownerErr != nil {
			return fail(http.StatusInternalServerError, "cannot enable %s: exclusivity check for %s failed: %v", pluginID, declared, ownerErr)
		}
		if found {
			return fail(http.StatusConflict, "cannot enable %s: %s (%s) is already the active fiscal signing provider (holds %s) — %s is an exclusive extension point, one owner across %s; disable the active provider first",
				pluginID, ownerName, ownerID, heldEvent, declared, strings.Join(plugins.FiscalSignExclusiveEvents, ", "))
		}
	}
	// ADR-0106 Decision C: one active role:"preset" layout plugin.
	declaresPreset, presetErr := pluginRepo.HasActiveLayoutRole(ctx, pluginID, uislot.PresetRole)
	if presetErr != nil {
		return fail(http.StatusInternalServerError, "cannot enable %s: layout preset exclusivity check failed: %v", pluginID, presetErr)
	}
	if declaresPreset {
		ownerID, ownerName, found, ownerErr := plugins.LayoutPresetOwner(ctx, pluginRepo, nil, pluginID)
		if ownerErr != nil {
			return fail(http.StatusInternalServerError, "cannot enable %s: layout preset exclusivity check failed: %v", pluginID, ownerErr)
		}
		if found {
			return fail(http.StatusConflict, "cannot enable %s: %s (%s) is already the active layout preset — only one preset can be active at a time (ADR-0106); disable the active preset first",
				pluginID, ownerName, ownerID)
		}
	}
	// ADR-0129 §2: a `fiscal.*` capability is exclusive across INSTALLED
	// plugins (active or not).
	provides, providesErr := pluginRepo.ListPluginProvides(ctx, pluginID)
	var capability, fiscalOwnerID, fiscalOwnerName string
	var fiscalFound bool
	if providesErr == nil {
		capability, fiscalOwnerID, fiscalOwnerName, fiscalFound, providesErr = plugins.FiscalProvidesConflict(ctx, pluginRepo, nil, pluginID, provides)
	}
	if providesErr != nil {
		return fail(http.StatusInternalServerError, "cannot enable %s: fiscal capability exclusivity check failed: %v", pluginID, providesErr)
	}
	if fiscalFound {
		return fail(http.StatusConflict, "cannot enable %s: %s (%s) already provides %s — only one installed plugin may provide each fiscal.* capability (ADR-0129); uninstall it first",
			pluginID, fiscalOwnerName, fiscalOwnerID, capability)
	}
	return nil
}

// handleDisablePlugin disables a plugin (is_active=0); its entries drop out of
// menus/dispatch until re-enabled.
func handleDisablePlugin(d *common.Deps) http.HandlerFunc {
	return setPluginActiveHandler(d, false, "disabled")
}

// handleUninstallPlugin uninstalls a plugin: removes its DB rows (cascading its
// menu entries / settings / hooks / permissions + an audit event), deletes the
// installed files, and reloads the plugin manager so the nav/menu drops it.
func handleUninstallPlugin(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		ctx := r.Context()
		// ut-docs#460: same primary-authoritative guard as install — a
		// local uninstall on a replica would only be undone by the next
		// plugin sync pull, so reject it with a pointer to the primary
		// (sync_api.go's enrol-token precedent; no proxying).
		if d.SyncPrimaryURL(ctx) != "" {
			writeReplicaGuard(w, "plugins.uninstall.error.replica_use_primary")
			return
		}
		pluginID := r.PathValue("id")
		if pluginID == "" {
			http.Error(w, "plugin ID is required", http.StatusBadRequest)
			return
		}
		// The id indexes a directory under ./data/plugins that is
		// RemoveAll'd below. The old "/, \ or .." check let "." through —
		// RemoveAll(plugins/.) = every plugin's files (ut-docs#2891 M2).
		if plugins.ValidatePluginID(pluginID) != nil {
			http.Error(w, "invalid plugin id", http.StatusBadRequest)
			return
		}

		// ADR-0194: a plugin that ships inside the app is switched off, never
		// uninstalled (its keys and settings would be deleted with the rows
		// and the next boot would only reinstall it, disabled).
		if isBundledInstalled(ctx, d, pluginID) {
			writeReplicaGuard(w, "plugins.manage.error.bundled_no_uninstall")
			return
		}

		// Remove DB rows (FK cascade removes entries/settings/hooks/permissions),
		// record the uninstall audit event and remove the installed files
		// (best-effort; the DB is the source of truth) — under the per-plugin
		// lock, so it can't delete the tree under a running rollback
		// (ut-docs#3082).
		if err := plugins.UninstallPluginTree(ctx, d.Db, paths.Plugins(), pluginID); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"data":  nil,
				"error": fmt.Sprintf("Uninstall failed: %v", err),
			})
			return
		}

		// Clear marketplace install-status records so the plugins page doesn't
		// keep reporting the listing as active after uninstall.
		if err := plugins.NewInstallStatusStore(d.Db).ClearForPlugin(ctx, pluginID); err != nil {
			log.Printf("warning: failed to clear install status for %s: %v", pluginID, err)
		}

		// ADR-0172 §5: uninstalling the automatically installed tax plugin
		// declines it: the pending spec goes and the retry never reinstalls it.
		if _, auto := taxAutoInstalledPlugin(ctx, d, pluginID); auto {
			declineTaxAutoInstall(ctx, d, pluginID)
		}

		// Reload so the nav/menu no longer shows the plugin's entries.
		if err := d.ReloadPlugins(ctx); err != nil {
			log.Printf("warning: failed to reload plugin manager after uninstall %s: %v", pluginID, err)
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"data":  map[string]interface{}{"message": fmt.Sprintf("Plugin %s uninstalled", pluginID)},
			"error": nil,
		})
	}
}

// Sentinel errors classifying why applyPluginUpdate could not proceed, so a
// caller can react without parsing strings — the HTTP handler below maps
// each to its historical status code/message, and the background scheduler
// (StartPluginUpdateScheduler, ut-docs#1953) just logs-and-moves-on for all
// of them (a failed background check must never surface as a merchant-facing
// error, only as one fewer auto-applied update this tick).
var (
	ErrPluginUpdateReplicaGuard  = errors.New("plugin update: replica till must update via primary")
	ErrPluginUpdateNotInstalled  = errors.New("plugin update: plugin not installed")
	ErrPluginUpdateNoListing     = errors.New("plugin update: plugin has no marketplace listing (manually imported?)")
	ErrPluginUpdateNoMarketplace = errors.New("plugin update: marketplace not configured")
	ErrPluginUpdateInstallFailed = errors.New("plugin update: install failed")
	// ErrPluginUpdateNeedsConsent: the update asks for permissions the
	// installed version did not have; a manager has to approve them first
	// (ut-docs#8631). Nothing was changed. The wrapped error is a
	// *plugins.PermissionConsentError naming them.
	ErrPluginUpdateNeedsConsent = errors.New("plugin update: new permissions need a manager's approval")
)

// applyPluginUpdate installs the latest marketplace version of an
// already-installed plugin, going through the same download-token +
// Ed25519 verification path as install-from-marketplace
// (MarketplaceInstaller) — never an unverified extract. Shared by the
// manual "Update" button (handleUpdatePlugin) and the background scheduler
// (StartPluginUpdateScheduler, ut-docs#1953) so both apply an update
// identically: replica guard, rollback snapshot, tax reconciliation and
// plugin reload included.
func applyPluginUpdate(ctx context.Context, d *common.Deps, pluginID string) (fromVersion, toVersion string, err error) {
	return applyPluginUpdateApproved(ctx, d, pluginID, nil)
}

// applyPluginUpdateApproved is applyPluginUpdate with the permissions a
// manager approved for this update (ut-docs#8631). The background scheduler
// never approves anything: an update that widens the plugin's access stays
// pending until a manager presses Update and agrees.
func applyPluginUpdateApproved(ctx context.Context, d *common.Deps, pluginID string, approved []string) (fromVersion, toVersion string, err error) {
	// ut-docs#460: version changes are primary-authoritative too — a
	// replica-local update would put this till on a version the sync pull
	// then fights (it converges versions to the primary's).
	if d.SyncPrimaryURL(ctx) != "" {
		return "", "", ErrPluginUpdateReplicaGuard
	}

	currentPlugin, exists := d.InstalledPlugin(pluginID)
	if !exists {
		return "", "", ErrPluginUpdateNotInstalled
	}

	// Marketplace installs record the listing↔plugin mapping in the
	// install-status store; manual imports have no listing at all.
	statusStore := plugins.NewInstallStatusStore(d.Db)
	listingID := ""
	if records, err := statusStore.List(ctx); err == nil {
		for id, record := range records {
			if record.PluginID == pluginID {
				listingID = id
				break
			}
		}
	}
	if listingID == "" {
		// ut-docs#2131 review: the management page's "Update available"
		// badge resolves a file-imported plugin via the same author+name
		// catalog match /plugins uses (plugins.IndexCatalog) — without this
		// fallback here too, that badge promised an update this handler
		// could never deliver, 404ing with ErrPluginUpdateNoListing on
		// every click for exactly the population the badge fix targeted.
		listingID = resolveListingViaCatalog(ctx, d, pluginID)
	}
	if listingID == "" {
		return "", "", ErrPluginUpdateNoListing
	}

	// ADR-0194: a bundled code plugin moves only with an app release; no
	// update ever reaches the marketplace on the App Store channel. Refused
	// before the rollback snapshot below, so a refusal stages nothing.
	listingType, codeErr := refuseCodeInstall(d, listingID)
	if codeErr != nil {
		return "", "", codeErr
	}

	// Keep the current version available for rollback.
	rollbackMgr := plugins.NewRollbackManager(d.Db, paths.Plugins())
	sourcePath := filepath.Join(paths.Plugins(), pluginID, currentPlugin.Version)
	if err := rollbackMgr.StoreVersion(pluginID, currentPlugin.Version, sourcePath); err != nil {
		if errors.Is(err, plugins.ErrVersionSourceMissing) {
			// The live per-version dir is simply gone (ut-docs#2799) — not a
			// failure worth a "Warning" line; an existing snapshot (if any)
			// was left untouched by StoreVersion itself.
			logging.L().Infof("plugin update: %s@%s has no files on disk, so its rollback snapshot could not be refreshed: %v", pluginID, currentPlugin.Version, err)
		} else {
			logging.L().Warnf("Failed to store version for rollback: %v", err)
		}
	}

	effCfg := enroll.EnsureRegistered(ctx, d.Cfg, d.Settings)
	checkinAfterRegistration(d, effCfg) // ADR-0148 §2: an operator's update (handleUpdatePlugin)
	// The signing key is fetched lazily (ADR-0148 audit item 3).
	effCfg = enroll.EnsureSigningKey(ctx, d.Cfg, d.Settings)
	client := marketplace.NewClient(&effCfg.Marketplace)
	installer, err := plugins.NewMarketplaceInstaller(&effCfg, client, d.Db)
	if err != nil {
		return "", "", ErrPluginUpdateNoMarketplace
	}
	result, err := installer.Install(ctx, plugins.MarketplaceInstallRequest{
		ListingID:     listingID,
		CanonicalType: listingType,
		TrustTier:     listingCatalogTier(d, listingID),
		MerchantID:    effCfg.Marketplace.ClientID,
		StoreID:       effCfg.Marketplace.StoreID,
		DeviceID:      marketplace.DeviceIDFromConfig(&effCfg.Marketplace),
		DeviceArch:    fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		// ut-docs#8631: only what a manager approved for this update.
		ConsentedPermissions: approved,
		OnStateChange: func(state plugins.InstallLifecycleState) {
			_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
				ListingID: listingID,
				PluginID:  pluginID,
				State:     state,
			})
		},
	})
	if err != nil {
		failure := plugins.ClassifyInstallError(err, storeHasOwner(ctx, d.Settings))
		_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
			ListingID:  listingID,
			PluginID:   pluginID,
			State:      plugins.InstallStateFailed,
			MessageKey: failure.MessageKey,
			Retryable:  failure.Retryable,
		})
		if errors.Is(err, plugins.ErrPermissionConsentRequired) {
			return "", "", fmt.Errorf("%w: %w", ErrPluginUpdateNeedsConsent, err)
		}
		return "", "", fmt.Errorf("%w: %v", ErrPluginUpdateInstallFailed, err)
	}
	_ = statusStore.Save(ctx, plugins.InstallStatusRecord{
		ListingID:      listingID,
		PluginID:       result.PluginID,
		PluginName:     result.Name,
		CurrentVersion: result.Version,
		State:          plugins.InstallStateActive,
	})

	// ut-docs#1370: an update re-activates the plugin — on a standalone
	// till "Update" is the remediation a merchant is most likely to try, so
	// it must reconcile the catalog's pinned takeaway rates too.
	reconcileTaxDeTakeawayOverridesIfActivated(ctx, d.Db, result.PluginID)

	if err := d.ReloadPlugins(ctx); err != nil {
		log.Printf("Warning: failed to reload plugin manager: %v", err)
	}

	return currentPlugin.Version, result.Version, nil
}

// resolveListingViaCatalog finds the marketplace listing for a plugin that
// has no plugin_install_status row at all -- most commonly one installed via
// "Import from file" -- via the same author+name fallback the /plugins
// management page uses to decide whether to show an "Update available"
// badge (plugins.IndexCatalog/Resolve, ut-docs#2131). Returns "" if the
// catalog is unreachable or has no match; callers must treat that exactly
// like "no listing", never as an error worth surfacing on its own.
func resolveListingViaCatalog(ctx context.Context, d *common.Deps, pluginID string) string {
	if d.CatalogRepo == nil {
		return ""
	}
	installed, err := data.NewPluginRepo(d.Db).ListInstalledPlugins(ctx)
	if err != nil {
		return ""
	}
	var author, name string
	found := false
	for _, row := range installed {
		if row.ID == pluginID {
			author, name = row.Author, row.Name
			found = true
			break
		}
	}
	if !found {
		return ""
	}
	locale, deviceArch := marketplace.TillCatalogKey(d.Cfg.DefaultLocale)
	snapshot, _, err := d.CatalogRepo.GetOrFetch(ctx, locale, deviceArch)
	if err != nil || snapshot == nil {
		return ""
	}
	catalogPlugin, ok := plugins.IndexCatalog(snapshot).Resolve("", author, name)
	if !ok {
		return ""
	}
	if catalogPlugin.ListingID != "" {
		return catalogPlugin.ListingID
	}
	return catalogPlugin.ID
}

// handleUpdatePlugin updates an installed plugin to the latest marketplace
// version — the manual counterpart to StartPluginUpdateScheduler's
// background auto-apply (ut-docs#1953); both go through applyPluginUpdate.
func handleUpdatePlugin(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		pluginID := r.PathValue("id")
		if pluginID == "" {
			http.Error(w, "plugin ID is required", http.StatusBadRequest)
			return
		}

		// ut-docs#8631: the permissions the manager approved after seeing them.
		var body struct {
			ApprovePermissions []string `json:"approve_permissions"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body)
		}
		fromVersion, toVersion, err := applyPluginUpdateApproved(r.Context(), d, pluginID, body.ApprovePermissions)
		if err != nil {
			switch {
			case errors.Is(err, ErrPluginUpdateNeedsConsent):
				writeUpdateNeedsApproval(w, r, d, pluginID, err)
			case errors.Is(err, ErrPluginUpdateReplicaGuard):
				writeReplicaGuard(w, "plugins.manage.error.replica_use_primary")
			case errors.Is(err, ErrPluginUpdateNotInstalled):
				http.Error(w, "Plugin not installed", http.StatusNotFound)
			case errors.Is(err, ErrPluginUpdateNoListing):
				http.Error(w, "Plugin has no marketplace listing (manually imported?)", http.StatusNotFound)
			case errors.Is(err, ErrPluginUpdateNoMarketplace):
				http.Error(w, "Marketplace not configured", http.StatusServiceUnavailable)
			default:
				http.Error(w, fmt.Sprintf("Update failed: %v", err), http.StatusBadGateway)
			}
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"data": map[string]interface{}{
				"message":      fmt.Sprintf("Plugin updated from %s to %s", fromVersion, toVersion),
				"from_version": fromVersion,
				"to_version":   toVersion,
			},
			"error": nil,
		})
	}
}

// writeUpdateNeedsApproval answers 409 with the permissions an update asks
// for, in plain words, and the question to put to the manager. The page asks,
// then sends the update again with approve_permissions (ut-docs#8631).
func writeUpdateNeedsApproval(w http.ResponseWriter, r *http.Request, d *common.Deps, pluginID string, err error) {
	var ce *plugins.PermissionConsentError
	if !errors.As(err, &ce) {
		http.Error(w, "Plugin update needs approval", http.StatusConflict)
		return
	}
	locale := httpx.RequestLocale(r)
	name := pluginID
	if p, ok := d.InstalledPlugin(pluginID); ok && p.Name != "" {
		name = p.Name
	}
	type permLine struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	lines := make([]permLine, 0, len(ce.Added))
	parts := make([]string, 0, len(ce.Added))
	for _, perm := range ce.Added {
		desc := ""
		if k := permissionDescKey(perm); k != "" {
			desc = httpx.T(locale, k)
		}
		lines = append(lines, permLine{Name: perm, Description: desc})
		if desc != "" {
			parts = append(parts, perm+" ("+desc+")")
		} else {
			parts = append(parts, perm)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"data": map[string]interface{}{
			"needs_permission_approval": true,
			"permissions":               lines,
			"question":                  fmt.Sprintf(httpx.T(locale, "plugins.update.permissions.question"), name, ce.Version, strings.Join(parts, "; ")),
			"approve_label":             httpx.T(locale, "plugins.update.permissions.approve"),
		},
		"error": "plugins.manage.error.update_permissions",
	})
}

// handleRollbackPlugin handles rolling back a plugin to a previous version (T025)
func handleRollbackPlugin(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		ctx := r.Context()
		// ut-docs#460: same as update — a replica-local rollback moves this
		// till's version off the shop's set; roll back on the primary and
		// let the sync pull converge every till.
		if d.SyncPrimaryURL(ctx) != "" {
			writeReplicaGuard(w, "plugins.manage.error.replica_use_primary")
			return
		}
		pluginID := r.PathValue("id")

		if pluginID == "" {
			http.Error(w, "plugin ID is required", http.StatusBadRequest)
			return
		}

		var req struct {
			Version string `json:"version"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}

		if req.Version == "" {
			http.Error(w, "version is required", http.StatusBadRequest)
			return
		}
		// Both reach filepath.Join in RollbackManager (ut-docs#2891 M2);
		// the manager re-validates — this is the 400 for the caller.
		if plugins.ValidatePluginID(pluginID) != nil || plugins.ValidatePluginVersion(req.Version) != nil {
			http.Error(w, "invalid plugin id or version", http.StatusBadRequest)
			return
		}

		left, _, _, verr := data.NewSyncPluginsRepo(d.Db).InstalledPluginVersion(ctx, pluginID)
		if verr != nil {
			log.Printf("Warning: rollback of %s: read the version it leaves: %v", pluginID, verr)
		}
		rollbackMgr := plugins.NewRollbackManager(d.Db, paths.Plugins())
		// TODO: Extract actual user from session
		if err := rollbackMgr.Rollback(ctx, pluginID, req.Version, "system"); err != nil {
			if errors.Is(err, plugins.ErrRevokedRelease) {
				writeReplicaGuard(w, "plugins.manage.error.revoked")
				return
			}
			if errors.Is(err, plugins.ErrCodePluginRefused) {
				// ADR-0194: no code plugin is rolled back on the App Store build.
				writeReplicaGuard(w, plugins.CodeInstallRefusedMsgID)
				return
			}
			http.Error(w, fmt.Sprintf("Rollback failed: %v", err), http.StatusInternalServerError)
			return
		}

		// ADR-0287: an urgent update never undoes a manager's rollback.
		holdUrgentAfterRollback(ctx, d, pluginID, left, req.Version)

		// ut-docs#1370: a rollback is an activation of the restored version.
		reconcileTaxDeTakeawayOverridesIfActivated(ctx, d.Db, pluginID)

		if err := d.ReloadPlugins(ctx); err != nil {
			log.Printf("Warning: failed to reload plugin manager: %v", err)
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"data": map[string]interface{}{
				"message": fmt.Sprintf("Plugin rolled back to version %s", req.Version),
				"version": req.Version,
			},
			"error": nil,
		})
	}
}

// handleListPluginVersions lists the on-disk version snapshots
// RollbackManager.GetVersionHistory knows about for a plugin, so the
// management UI can offer a rollback target without the caller already
// knowing an exact version string (ut-docs#2239 — Rollback itself has been
// live since before this handler existed; this is the missing discovery
// half of that flow). Most-recent-first, and never serializes the on-disk
// snapshot path — that's a local filesystem detail, not client-facing data.
func handleListPluginVersions(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		pluginID := r.PathValue("id")
		if pluginID == "" {
			http.Error(w, "plugin ID is required", http.StatusBadRequest)
			return
		}
		if plugins.ValidatePluginID(pluginID) != nil {
			http.Error(w, "invalid plugin id", http.StatusBadRequest)
			return
		}

		rollbackMgr := plugins.NewRollbackManager(d.Db, paths.Plugins())
		versions, err := rollbackMgr.GetVersionHistory(r.Context(), pluginID)
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to list plugin versions: %v", err), http.StatusInternalServerError)
			return
		}
		if versions == nil {
			versions = []plugins.VersionInfo{}
		}
		sort.SliceStable(versions, func(i, j int) bool {
			return versions[i].InstalledAt.After(versions[j].InstalledAt)
		})

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"data": map[string]interface{}{
				"versions": versions,
			},
			"error": nil,
		})
	}
}

// handleCheckUpdates checks for available plugin updates (T025)
func handleCheckUpdates(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// ut-docs#3079 review: the installed-plugin/update list is for
		// whoever manages plugins.
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		ctx := r.Context()

		if d.CatalogRepo == nil {
			http.Error(w, "Marketplace not configured", http.StatusServiceUnavailable)
			return
		}

		locale, deviceArch := marketplace.TillCatalogKey(d.Cfg.DefaultLocale)
		updateChecker := plugins.NewUpdateChecker(d.Db, d.CatalogRepo, locale, deviceArch).FetchingWhenCold()
		updates, err := updateChecker.CheckForUpdates(ctx)
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to check for updates: %v", err), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"data": map[string]interface{}{
				"updates": updates,
				"count":   len(updates),
			},
			"error": nil,
		})
	}
}

// handleImportFromFile handles manual plugin import from uploaded file (T028)
func handleImportFromFile(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		ctx := r.Context()
		// ut-docs#460: deliberately NOT replica-guarded. File imports are
		// till-local by design — no listing_id, so the sync pull never
		// propagates OR prunes them (its uninstall diff only touches
		// plugins named by a plugin_install_status record), meaning an
		// import here cannot drift from the primary's marketplace set.
		// Blocking it with "install on the primary instead" would be
		// actively false: a file import on the primary never arrives on
		// any other till. Offline provisioning stays per-till, per the
		// ADR-0011 amendment's scope boundary.

		// Parse multipart form (max 200 MB)
		if err := r.ParseMultipartForm(200 << 20); err != nil {
			http.Error(w, fmt.Sprintf("Failed to parse form: %v", err), http.StatusBadRequest)
			return
		}

		// Get uploaded file
		file, handler, err := r.FormFile("plugin_file")
		if err != nil {
			http.Error(w, "plugin_file is required", http.StatusBadRequest)
			return
		}
		defer file.Close()

		// Get optional trust level (default to untrusted for manual imports)
		trustLevel := r.FormValue("trust_level")
		if trustLevel == "" {
			trustLevel = "untrusted"
		}
		// "system" is the bundled first-party level only bundled.Sync sets
		// (it drives the Built in group and the uninstall refusal); an
		// import never gets it, nor "trusted" (marketplace-only: a manager vouches
		// with "verified", shown as "Trusted on this till", ut-docs#7056), nor any
		// value outside the known levels.
		if !slices.Contains([]string{"untrusted", "verified"}, trustLevel) {
			http.Error(w, "invalid trust_level", http.StatusBadRequest)
			return
		}

		// Get uploader (TODO: extract from session)
		uploader := r.FormValue("uploader")
		if uploader == "" {
			uploader = "manual-import"
		}

		// skip_signature is honoured only by a -tags devplugins build
		// (ADR-0158); no setting or env var turns it on in a release.
		skipSignature := plugins.UnsignedPluginsAllowed() && r.FormValue("skip_signature") == "true"

		// Save uploaded file to temporary location
		tmpDir := filepath.Join(paths.Plugins("tmp"))
		if err := os.MkdirAll(tmpDir, 0755); err != nil {
			http.Error(w, "Failed to create temp directory", http.StatusInternalServerError)
			return
		}

		tmpFile := filepath.Join(tmpDir, handler.Filename)
		out, err := os.Create(tmpFile)
		if err != nil {
			http.Error(w, "Failed to save uploaded file", http.StatusInternalServerError)
			return
		}
		defer os.Remove(tmpFile)

		if _, err := io.Copy(out, file); err != nil {
			out.Close()
			http.Error(w, "Failed to save uploaded file", http.StatusInternalServerError)
			return
		}
		out.Close()

		// Detect format from filename
		format := plugins.ImportFormatTarGz
		if strings.HasSuffix(strings.ToLower(handler.Filename), ".zip") {
			format = plugins.ImportFormatZip
		}

		// Create importer. The verifier uses the key compiled into a release
		// binary, else the configured/lazily fetched key (ADR-0148 audit item
		// 3: an import is a plugin interaction) — CLAUDE.md: "Never run an
		// unverified plugin." With no key at all the verifier refuses every
		// bundle (ADR-0158); a verifier that cannot be built refuses too,
		// never falls back to importing unverified.
		verifier, err := plugins.NewManifestVerifier(enroll.EnsureSigningKey(ctx, d.Cfg, d.Settings).Marketplace.PublicKey)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "plugins.error.import_failed", "plugin_import_verifier", err)
			return
		}
		importer := plugins.NewImporter(d.Db, paths.Plugins(), verifier)

		// Import plugin
		importReq := &plugins.ImportRequest{
			FilePath:      tmpFile,
			Format:        format,
			MaxSizeBytes:  200 * 1024 * 1024, // 200 MB
			TrustLevel:    trustLevel,
			Uploader:      uploader,
			SkipSignature: skipSignature,
		}

		result, err := importer.Import(ctx, importReq)
		if err != nil {
			// The unsigned case gets its own operator-comprehensible,
			// translated reason pointing at the supported route — a bare
			// "manifest validation failed: 1 errors" (or even the fuller
			// %v this used to show) told the operator nothing they could
			// act on (ut-docs#2132). Every other import failure still
			// gets a translated message, just without that specific detail.
			// ADR-0158: a till with no marketplace key refuses every
			// bundle; say so rather than blaming the file.
			if errors.Is(err, plugins.ErrCodePluginRefused) {
				// ADR-0194: no imported code plugin on the App Store build.
				common.LogAndLocalizedError(w, r, http.StatusForbidden, plugins.CodeInstallRefusedMsgID, "plugin_import_code_refused", err)
			} else if errors.Is(err, plugins.ErrTillTooOld) {
				common.LogAndLocalizedError(w, r, http.StatusConflict, plugins.TillTooOldMsgID, "plugin_import_till_too_old", err)
			} else if v, ok := plugins.BadMinTillValue(err); ok {
				logging.L().Infof("[plugin_import_bad_min_till] %v", err)
				http.Error(w, fmt.Sprintf(httpx.T(httpx.ResolveLocale(w, r), "plugins.error.import_bad_min_till"), v), http.StatusBadRequest)
			} else if errors.Is(err, plugins.ErrNoMarketplaceKey) {
				common.LogAndLocalizedError(w, r, http.StatusBadRequest, "plugins.error.import_no_key", "plugin_import_no_key", err)
			} else if errors.Is(err, plugins.ErrManifestUnsigned) {
				common.LogAndLocalizedError(w, r, http.StatusBadRequest, "plugins.error.import_unsigned", "plugin_import_unsigned", err)
			} else {
				common.LogAndLocalizedError(w, r, http.StatusBadRequest, "plugins.error.import_failed", "plugin_import_failed", err)
			}
			return
		}

		// ut-docs#1370: PersistManifest activates the imported plugin
		// unconditionally, so a sideloaded German tax plugin must reconcile
		// the catalog's pinned takeaway rates like every other activation.
		reconcileTaxDeTakeawayOverridesIfActivated(ctx, d.Db, result.PluginID)

		// Reload plugin manager
		if err := d.ReloadPlugins(ctx); err != nil {
			log.Printf("Warning: failed to reload plugin manager: %v", err)
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"data": map[string]interface{}{
				"message":  fmt.Sprintf("Plugin %s v%s imported successfully", result.Name, result.Version),
				"plugin":   result.PluginID,
				"version":  result.Version,
				"warnings": result.Warnings,
			},
			"error": nil,
		})
	}
}

// handleExportPlugin streams an installed plugin as a downloadable .tar.gz bundle
// (the offline-provisioning counterpart to import-from-file). The bundle
// round-trips back through import-from-file on another, possibly offline, till.
// Version is taken from ?version= since a plugin may have multiple installed.
func handleExportPlugin(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		ctx := r.Context()
		pluginID := strings.TrimSpace(r.PathValue("id"))
		version := strings.TrimSpace(r.URL.Query().Get("version"))
		if pluginID == "" || version == "" {
			http.Error(w, "plugin id (path) and version (?version=) are required", http.StatusBadRequest)
			return
		}
		if plugins.ValidatePluginID(pluginID) != nil || plugins.ValidatePluginVersion(version) != nil {
			http.Error(w, "invalid plugin id or version", http.StatusBadRequest)
			return
		}

		tmpDir := filepath.Join(paths.Plugins("tmp"))
		if err := os.MkdirAll(tmpDir, 0755); err != nil {
			http.Error(w, "failed to create temp directory", http.StatusInternalServerError)
			return
		}
		tmpFile := filepath.Join(tmpDir, fmt.Sprintf("export-%d.tar.gz", os.Getpid()))
		defer os.Remove(tmpFile)

		res, err := plugins.NewExporter(paths.Plugins()).Export(ctx, &plugins.ExportRequest{
			PluginID: pluginID,
			Version:  version,
			DestPath: tmpFile,
		})
		if err != nil {
			// Missing plugin/version or an invalid id -> 404; the exporter guards
			// path traversal and manifest presence.
			http.Error(w, fmt.Sprintf("export failed: %v", err), http.StatusNotFound)
			return
		}

		f, err := os.Open(tmpFile)
		if err != nil {
			http.Error(w, "failed to read bundle", http.StatusInternalServerError)
			return
		}
		defer f.Close()

		filename := fmt.Sprintf("%s-%s.tar.gz", strings.ReplaceAll(pluginID, "/", "_"), version)
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
		w.Header().Set("Content-Length", fmt.Sprintf("%d", res.Size))
		w.Header().Set("X-Bundle-SHA256", res.SHA256)
		if _, err := io.Copy(w, f); err != nil {
			log.Printf("Warning: export stream interrupted for %s v%s: %v", pluginID, version, err)
		}
	}
}

// lazyRegisterRefusalKey names why this till has no store identity after
// EnsureRegistered: an ADR-0200 honesty guard refused the automatic
// registration (ut-docs#7657). Operator-fixable guards (stop switch, notice)
// get their own key; any other guard with no real store identity answers
// plugins.install.error.not_registered (ut-docs#8012), so callers stop before
// a cloud call the cloud would refuse (store_id required). ok=false when the
// till has its credentials, or registration is allowed or it has an identity.
func lazyRegisterRefusalKey(ctx context.Context, d *common.Deps, eff config.Config) (string, bool) {
	if d == nil || d.Settings == nil || enroll.CredentialsComplete(eff.Marketplace) {
		return "", false
	}
	allowed, why := enroll.ReportingAllowed(ctx, d.Cfg, d.Settings)
	if allowed {
		return "", false
	}
	switch why {
	case enroll.ReasonStopped:
		return "plugins.install.error.usage_facts_off", true
	case enroll.ReasonNotice:
		return "plugins.install.error.notice_pending", true
	}
	// Other guards (dev build, demo, never-register, country, replica, setup)
	// are not something the operator can switch here. With no store identity
	// the cloud would refuse the call (ut-docs#8012): refuse it here, non-retryable.
	if !enroll.HasStoreIdentity() {
		return "plugins.install.error.not_registered", true
	}
	return "", false
}
