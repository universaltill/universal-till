package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Shop-wide settings write-through, main-till side (ut-docs#2791; same
// mechanism as ADR-0115 §1's users write-through, sync_users.go). Every
// setting that is not per-till travels main -> additional tills in the
// admin bundle (main-till-wins), so a shop-wide setting changed only on an
// additional till was silently reverted by its next pull. An additional
// till's Settings handlers now send such a change here first
// (settings_sync_proxy.go) and mirror it locally only after this answers
// 200.
//
//   - POST /api/sync/settings/apply -- {settings: [{key, value}], actor_id,
//     approver_id}. approver_id is set only when the additional till's
//     operator was PIN-elevated (checkOrElevate); then the APPROVER must
//     hold "settings", otherwise the actor must. Both are looked up in THIS
//     till's users table and decided with ITS role_permissions -- never
//     trusted from the additional till. Every key must be shop-wide by
//     data.SettingScope (per-till and unclassified keys are refused
//     not_shop_wide). The fiscal gates of /api/settings/upsert are mirrored:
//     a non-empty signing override and signing_device_failing_since are
//     never settable here; clearing an override and the two posture flags
//     need fiscal_tse_override on the ACTOR (an elevated settings approval
//     never grants it).
//   - store.country (ut-docs#2980) runs the country-change invariant every
//     local writer runs (fiscal_country_change.go), against THIS till's
//     posture and roles: while the country being left has a confirmed
//     signing device, the ACTOR needs fiscal_tse_override (the upsert
//     handler checks the session user, never an approver); the old
//     country's posture is reset here before the write and audited on its
//     row; ut-docs#1027's locale re-derive runs unless store.locale_confirmed
//     is set or the batch names store.locale itself, and the derived
//     store.locale is written in the same transaction and answered, so the
//     additional till mirrors the pair together. The posture reset is NOT
//     answered: the additional till's own fiscal state changes only through
//     its next pull. The new country's base plugins are queued here
//     (ut-docs#1068).
//   - All keys are written in one transaction (settings.Store.SetMany),
//     each audited as setting_changed_via_till with provenance
//     {via: till-sync, till}, then this till's cached process globals are
//     re-derived (the same hook a LAN pull or cloud directive uses) and the
//     admin link is nudged so every other till pulls the change.
//   - ut-docs#7905 (ADR-0115 §1 amendment 2026-12-11): with
//     settings.apply_elevation_required on, actor_pin -- the PIN of the
//     holder (approver, else actor) -- is verified here over pinned TLS
//     (sync_settings_proof.go; same limiter as users/apply), and the
//     fiscal-authority checks above pass only when the actor is that proven
//     operator. Off: actor_pin is ignored.
//   - The answer is { "data": {"settings": [...]}, "error": null } on
//     success, { "data": null, "error": {code, message} } with a 4xx on a
//     refusal.
//
// Bearer-authed via syncTill and on internal/auth/middleware.go's exempt
// list (TestSyncPullPathsAreExempt pins it). Values are never logged: a
// setting can carry something sensitive.

// syncSettingKV is one key/value pair of a write-through.
type syncSettingKV struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// syncSettingsApplyRequest is the POST body.
type syncSettingsApplyRequest struct {
	Settings   []syncSettingKV `json:"settings"`
	ActorID    string          `json:"actor_id"`
	ApproverID string          `json:"approver_id,omitempty"`
	// ActorPIN is the PIN of the operator holding "settings" (the approver
	// when approver_id is set, else the actor): the main till's operator
	// proof when settings.apply_elevation_required is on (ut-docs#7905).
	// Never logged, audited or stored; read only with the switch on.
	ActorPIN string `json:"actor_pin,omitempty"`
}

// syncSettingsApplyAnswer is the success data.
type syncSettingsApplyAnswer struct {
	Settings []syncSettingKV `json:"settings"`
}

const (
	// maxSyncSettingsBody bounds the request body.
	maxSyncSettingsBody = 256 << 10
	// maxSyncSettingsEntries bounds one batch; the Settings handlers send
	// one or two keys.
	maxSyncSettingsEntries = 50
	// maxSyncSettingKeyLen / maxSyncSettingValueLen bound one entry.
	maxSyncSettingKeyLen   = 200
	maxSyncSettingValueLen = 16 << 10
)

// registerSyncSettings mounts the main-till settings write-through endpoint
// on the bearer-authed /api/sync/* surface. refresh re-derives this till's
// cached settings globals after a successful write (pages.Init passes
// newRederiveSettings; nil in tests that don't need it).
func registerSyncSettings(mux *http.ServeMux, d *common.Deps, refresh func(context.Context)) {
	tills := data.NewTillsRepo(d.Db)
	repo := data.NewAuthRepo(d.Db)
	posRepo := data.NewPOSRepo(d.Db)

	mux.HandleFunc("POST /api/sync/settings/apply", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		fail := func(status int, code, message string) {
			writeSyncOrdersJSON(w, status, nil, syncUserError{Code: code, Message: message})
		}
		till, ok := syncTill(w, r, tills)
		if !ok {
			fail(http.StatusUnauthorized, "unauthorized", "unauthorized")
			return
		}
		// A till that itself follows a main till would have this change
		// reverted by its own next pull -- never accept it here.
		if d.SyncPrimaryURL(ctx) != "" {
			fail(http.StatusConflict, "replica", "this till follows a main till")
			return
		}
		var in syncSettingsApplyRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSyncSettingsBody)).Decode(&in); err != nil {
			fail(http.StatusBadRequest, "invalid_body", "invalid body")
			return
		}
		if len(in.Settings) == 0 || len(in.Settings) > maxSyncSettingsEntries {
			fail(http.StatusBadRequest, "invalid_body", "settings must hold 1 to 50 entries")
			return
		}
		in.ActorID = strings.TrimSpace(in.ActorID)
		in.ApproverID = strings.TrimSpace(in.ApproverID)

		kv := make(map[string]string, len(in.Settings))
		needsFiscalAuthority := false
		clearTSEHeldMarker := false
		country, countryInBatch, localeInBatch := "", false, false
		for i := range in.Settings {
			s := &in.Settings[i]
			s.Key = strings.TrimSpace(s.Key)
			if s.Key == "" || len(s.Key) > maxSyncSettingKeyLen || len(s.Value) > maxSyncSettingValueLen {
				fail(http.StatusBadRequest, "invalid_body", "key or value missing or too long")
				return
			}
			logical, storage := resolveFiscalPostureKey(d, s.Key)
			if data.SettingScope(storage) != data.SettingShopWide {
				fail(http.StatusBadRequest, "not_shop_wide", "not a shop-wide setting: "+s.Key)
				return
			}
			if tillOwnedFiscalKey(storage) {
				// ut-docs#8922: written by the main till's own signing screens
				// only; a paired till could otherwise forge the proof.
				fail(http.StatusBadRequest, "fiscal_not_settable", storage+" is not settable")
				return
			}
			if storage == common.KeyShopType || strings.HasPrefix(storage, "shop.template_") {
				fail(http.StatusConflict, "main_till_only", "the shop type and its template are changed on the main till")
				return
			}
			if storage == common.KeyUserApplyProofRequired {
				// ut-docs#7416: shop-wide so the bundle carries it main ->
				// replica, but a paired till's bearer alone must never switch
				// the operator proof off (or on).
				fail(http.StatusConflict, "main_till_only", "the operator-proof setting is changed on the main till")
				return
			}
			if storage == common.KeySettingsApplyProofRequired {
				// ut-docs#7905: same rule for this endpoint's own proof switch.
				fail(http.StatusConflict, "main_till_only", "the settings operator-proof setting is changed on the main till")
				return
			}
			if storage == common.KeyUserApplyPINRecheck {
				// ut-docs#7417: same rule for the sealed-PIN re-check switch.
				fail(http.StatusConflict, "main_till_only", "the PIN re-check setting is changed on the main till")
				return
			}
			switch logical {
			case common.KeyCountry:
				// Trimmed as the local handlers trim it.
				s.Value = strings.TrimSpace(s.Value)
				country, countryInBatch = s.Value, true
			case common.KeyLocale:
				localeInBatch = true
			case common.KeyStoreName:
				// ut-docs#5894: the Shop name card's rule, before anything
				// is written; the stored (and answered) name is the
				// normalised one.
				norm, err := config.CheckStoreName(s.Value)
				if err != nil {
					fail(http.StatusBadRequest, syncStoreNameRefusalCode(err), "store.name is not a valid shop name")
					return
				}
				s.Value = norm
			case keyReceiptVoucherSlipText:
				// ut-docs#6179: version-skew defence (a current additional till
				// already refused it locally). The normalised value is both
				// written and answered.
				norm, nerr := normalizeVoucherSlipText(s.Value)
				if nerr != nil {
					fail(http.StatusUnprocessableEntity, "invalid_value", "receipt.voucher_slip_text over 4 lines / 160 characters")
					return
				}
				s.Value = norm
			case fiscal.KeyOverrideUntil, fiscal.KeyOverrideReason, fiscal.KeyOverrideActor:
				// The upsert handler's ADR-0048 gates: fabricating an
				// override is refused for everyone; clearing one is
				// owner-only.
				if s.Value != "" {
					fail(http.StatusBadRequest, "fiscal_not_settable", "fiscal override state is managed via POST /api/fiscal/signing-override")
					return
				}
				needsFiscalAuthority = true
			case wireKeySigningDeviceFailingSince:
				fail(http.StatusBadRequest, "fiscal_not_settable", "fiscal.signing_device_failing_since is not settable")
				return
			case tseCredentialHeldKey:
				fail(http.StatusBadRequest, "fiscal_not_settable", tseCredentialHeldKey+" is not settable")
				return
			case keyInvoiceSellerName, keyInvoiceSellerAddress:
				if err := rejectRealSalesOn(ctx, d, s.Key, s.Value); errors.Is(err, errShopDetailsMissing) {
					fail(http.StatusConflict, "shop_details_missing", err.Error())
					return
				} else if err != nil {
					logging.L().Errorf("sync settings from %s: %s: %v", till.ID, s.Key, err)
					fail(http.StatusInternalServerError, "server_error", "server error")
					return
				}
			case fiscal.KeySystemOfRecord:
				needsFiscalAuthority = true
				if err := rejectRealSalesOn(ctx, d, fiscal.KeySystemOfRecord, s.Value); errors.Is(err, errRealSalesNotAllowed) {
					fail(http.StatusConflict, "real_signing_off", err.Error())
					return
				} else if errors.Is(err, errShopDetailsMissing) {
					fail(http.StatusConflict, "shop_details_missing", err.Error())
					return
				} else if err != nil {
					logging.L().Errorf("sync settings from %s: real sales: %v", till.ID, err)
					fail(http.StatusInternalServerError, "server_error", "server error")
					return
				}
			case wireKeySigningDeviceConfigured:
				needsFiscalAuthority = true
				// ut-docs#7050: a manual configured write retires the
				// provisioned-credential marker, but only a real change of
				// the stored value (not a no-op re-save).
				prev, _, gerr := d.Settings.Get(ctx, storage)
				if gerr != nil {
					logging.L().Errorf("sync settings from %s: read %s: %v", till.ID, storage, gerr)
					fail(http.StatusInternalServerError, "server_error", "server error")
					return
				}
				if prev != s.Value {
					clearTSEHeldMarker = true
				}
			}
			s.Key = storage
			kv[storage] = s.Value
		}
		if clearTSEHeldMarker {
			kv[tseCredentialHeldKey] = "false"
		}

		// audit_log.actor_id FKs onto users: the actor must be a real user
		// here, which it is for any operator the admin bundle delivered.
		serverError := func(step string, err error) {
			logging.L().Errorf("sync settings from %s: %s: %v", till.ID, step, err)
			fail(http.StatusInternalServerError, "server_error", "server error")
		}
		if in.ActorID == "" {
			fail(http.StatusBadRequest, "unknown_actor", "actor_id required")
			return
		}
		actor, found, err := repo.GetUser(ctx, in.ActorID)
		if err != nil {
			serverError("actor lookup", err)
			return
		}
		if !found {
			fail(http.StatusBadRequest, "unknown_actor", "unknown actor")
			return
		}
		holder := actor
		if in.ApproverID != "" {
			approver, found, err := repo.GetUser(ctx, in.ApproverID)
			if err != nil {
				serverError("approver lookup", err)
				return
			}
			if !found {
				fail(http.StatusBadRequest, "unknown_approver", "unknown approver")
				return
			}
			holder = approver
		}
		// may reports whether u is active and its role holds perm on THIS
		// till.
		may := func(u data.UserRow, perm string) (bool, error) {
			if !u.IsActive {
				return false, nil
			}
			return repo.HasPermission(ctx, u.Role, perm)
		}
		forbidden := func(who data.UserRow, perm string) {
			logging.L().Infof("sync settings: change by %s (%s) from %s refused — no %s on the main till", who.ID, who.Role, till.ID, perm)
			fail(http.StatusForbidden, "forbidden", "actor may not make this change")
		}
		// ut-docs#7905: with the switch on, the holder's PIN is verified
		// here before anything else is decided about the change.
		proofOn := d.SettingsApplyProofRequired(ctx)
		if proofOn && !enforceSettingsOperatorProof(w, r, posRepo, till, holder, in) {
			return
		}
		// The PIN is done with: never carry it through the rest of the
		// handler, whatever the switch (review L1, like sync_users.go).
		in.ActorPIN = ""
		// Switch on: the fiscal-authority checks below read the ACTOR's
		// permission, but only the holder proved a PIN -- so they pass only
		// when the actor IS the proven operator.
		actorProven := !proofOn || holder.ID == actor.ID
		if ok, err := may(holder, "settings"); err != nil {
			serverError("permission check", err)
			return
		} else if !ok {
			forbidden(holder, "settings")
			return
		}
		// The upsert handler checks fiscal_tse_override against the SESSION
		// user, never the elevation's approver: mirrored with the actor.
		// The actor must also be active here, whoever approved.
		if needsFiscalAuthority {
			if !actorProven {
				forbidden(actor, "fiscal_tse_override")
				return
			}
			if ok, err := may(actor, "fiscal_tse_override"); err != nil {
				serverError("permission check", err)
				return
			} else if !ok {
				forbidden(actor, "fiscal_tse_override")
				return
			}
		}

		// The currency has its own rules, checked before a country in the same
		// batch resets anything (changeShopCurrency checks again).
		refused := func(err error) bool {
			var ref *currencyRefusal
			if !errors.As(err, &ref) {
				return false
			}
			logging.L().Infof("sync settings: currency change from %s refused: %v", till.ID, err)
			writeSyncOrdersJSON(w, http.StatusConflict, nil, syncUserError{Code: ref.syncCode(), Message: ref.Error(), Till: ref.till})
			return true
		}
		if err := shopCurrencyRefused(ctx, d, kv[common.KeyCurrency]); err != nil {
			if !refused(err) {
				serverError("currency check", err)
			}
			return
		}
		ctx = withTillsAsked(ctx)
		// ut-docs#2980: decided before anything is written -- the refresh
		// below reloads state from the database and would hide the change.
		countryChanged := countryInBatch && countryChanging(d, country)
		if countryChanged {
			// requireFiscalAuthorityForCountryChange's rule, with the actor
			// decided in THIS till's role table.
			if signingDeviceConfigured(ctx, d) {
				if !actorProven {
					forbidden(actor, "fiscal_tse_override")
					return
				}
				if ok, err := may(actor, "fiscal_tse_override"); err != nil {
					serverError("permission check", err)
					return
				} else if !ok {
					forbidden(actor, "fiscal_tse_override")
					return
				}
			}
			if !localeInBatch {
				locale, err := derivedLocaleForCountry(ctx, d, country)
				if err != nil {
					serverError("locale re-derive", err)
					return
				}
				if locale != "" {
					kv[common.KeyLocale] = locale
					in.Settings = append(in.Settings, syncSettingKV{Key: common.KeyLocale, Value: locale})
				}
			}
			// Before the write, so a failure can never leave the country
			// moved with the old country's posture still set.
			if err := clearFiscalStateForCountryChange(ctx, d, actor.ID, country); err != nil {
				serverError("fiscal reset", err)
				return
			}
		}

		wctx := data.WithChange(ctx, data.ChangeContext{ActorRole: actor.Role, ActorRef: in.ActorID})
		write := func() error { return d.Settings.SetMany(wctx, kv) }
		if to, from := kv[common.KeyCurrency], d.CurrentState().Currency; to != "" && to != from {
			write = func() error {
				return changeShopCurrency(ctx, d, from, to, func() error { return d.Settings.SetManyBeforeFirstSale(wctx, kv) })
			}
		}
		if err := write(); err != nil {
			if !refused(err) {
				serverError("write", err)
			}
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		for _, s := range in.Settings {
			payload := map[string]any{"via": "till-sync", "till": till.Name, "value": s.Value}
			var err error
			if in.ApproverID != "" {
				err = posRepo.InsertAuditElevated(ctx, nil, in.ApproverID, in.ActorID, "settings", s.Key, "setting_changed_via_till", payload, now, "")
			} else {
				err = posRepo.InsertAudit(ctx, nil, in.ActorID, "settings", s.Key, "setting_changed_via_till", payload, now, "")
			}
			if err != nil {
				// Best-effort like settingsAudit: the write already
				// succeeded.
				logging.L().Errorf("sync settings: audit of %s from %s failed: %v", s.Key, till.ID, err)
			}
		}
		if refresh != nil {
			refresh(ctx)
		}
		if countryChanged {
			// ut-docs#1068: the new country's base plugins, as the local
			// handlers queue them.
			queueBasePluginsForCountryChange(ctx, d, country)
			startCustomerPhoneE164BackfillForCountryChange(d) // ut-docs#3992
		}
		d.NudgeLink(fleetlink.ScopeAdmin)
		keys := make([]string, 0, len(in.Settings))
		for _, s := range in.Settings {
			keys = append(keys, s.Key)
		}
		logging.L().Infof("sync settings: %s applied from %s by %s (ut-docs#2791)", strings.Join(keys, ", "), till.ID, holder.ID)
		writeSyncOrdersJSON(w, http.StatusOK, syncSettingsApplyAnswer{Settings: in.Settings}, nil)
	})
}

// derivedLocaleForCountry is ut-docs#1027's country-change locale
// re-derive, as the local Settings handlers run it: the new country's
// default locale, or "" when the operator confirmed a locale
// (ut-docs#1074), the country has no safe default, or the shop already
// uses it.
func derivedLocaleForCountry(ctx context.Context, d *common.Deps, country string) (string, error) {
	confirmed, _, err := d.Settings.Get(ctx, common.KeyLocaleConfirmed)
	if err != nil {
		return "", err
	}
	if confirmed == "true" {
		return "", nil
	}
	cs, ok, err := data.NewCountrySettingsRepo(d.Db).Get(ctx, strings.TrimSpace(country))
	if err != nil || !ok || !localeSafeToPreset(cs.DefaultLocale) {
		return "", err
	}
	current, _, err := d.Settings.Get(ctx, common.KeyLocale)
	if err != nil {
		return "", err
	}
	if current == cs.DefaultLocale {
		return "", nil
	}
	return cs.DefaultLocale, nil
}

// syncStoreNameRefusalCode is the error.code a refused store.name answers
// with (ut-docs#5894); settingsSyncMessageKey translates it on the
// additional till.
func syncStoreNameRefusalCode(err error) string {
	switch {
	case errors.Is(err, config.ErrStoreNameTooLong):
		return "store_name_too_long"
	case errors.Is(err, config.ErrStoreNameInvalidChars):
		return "store_name_invalid_chars"
	default:
		return "store_name_required"
	}
}
