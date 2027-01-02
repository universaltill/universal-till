package pages

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscalconnect"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Settings > Fiscal / TSE provider (ADR-0226, till slice of #7294/#7298). The
// page and its POST exist only with DE_TSE_PROVIDER_CHOICE_ENABLED on and in
// a market that chooses a provider; otherwise both answer 404.

// fiscalProviderAction is the permission a provider change needs. It reuses
// the owner-only (admin/super_admin) fiscal_tse_override action rather than a
// new migration-seeded one: same people, same ADR-0048 Decision 3 mapping.
const fiscalProviderAction = "fiscal_tse_override"

// signingDrivers lists the card drivers of this build (a test replaces it).
var signingDrivers = signingdevice.Drivers

// providerBoundaryBlockers lists why the provider cannot change right now, as
// i18n keys. Empty = a clean boundary (ADR-0226 Decision 5).
func providerBoundaryBlockers(ctx context.Context, d *common.Deps, from, to string) ([]string, error) {
	var out []string
	if sh, ok, err := data.NewPOSRepo(d.Db).CurrentOpenShift(ctx); err != nil {
		return nil, err
	} else if ok && sh.ID != "" {
		out = append(out, "settings.fiscal_provider.blocked.open_shift")
	}
	held, err := data.NewPOSRepo(d.Db).CountHeldSales(ctx)
	if err != nil {
		return nil, err
	}
	if held > 0 || (d.Engine != nil && d.Engine.HasItems()) {
		out = append(out, "settings.fiscal_provider.blocked.open_sale")
	}
	if from == fiscal.ProviderHardware {
		svc := signingdevice.Default()
		c, cerr := svc.Counters(ctx)
		switch {
		case cerr != nil:
			// The card cannot be read, so nothing proves that it was exported.
			// Only a build without any driver that never set a card up here has
			// nothing to check: "signing card" was stored without a card.
			everSetUp, err := sdCardEverSetUp(ctx, d)
			if err != nil {
				return nil, err
			}
			if len(signingDrivers()) > 0 || everSetUp {
				out = append(out, "settings.fiscal_provider.blocked.card_unreadable")
			}
		default:
			if len(c.OpenTransactions) > 0 {
				out = append(out, "settings.fiscal_provider.blocked.open_transaction")
			}
			// Leaving the hardware provider needs a verified closing export
			// that covers every signature the card has made.
			last := sdGet(ctx, d, keySDLastExportCtr)
			if last == "" || last != uitoa(c.SignatureMax) {
				out = append(out, "settings.fiscal_provider.blocked.export_first")
			}
		}
	}
	return out, nil
}

// sdCardEverSetUp: this till has a trace of a card that was set up here. A trace
// that cannot be read is an error, never "no card".
func sdCardEverSetUp(ctx context.Context, d *common.Deps) (bool, error) {
	for _, key := range []string{keySDSerial, keySDSetupAt} {
		v, _, err := d.Settings.Get(ctx, key)
		if err != nil || strings.TrimSpace(v) != "" {
			return err == nil, err
		}
	}
	v, _, err := d.Settings.Get(ctx, fiscal.SigningDeviceConfiguredKey(d.CurrentState().Country))
	return err == nil && settingIsTrue(v), err
}

func uitoa(n uint64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// fiscalProviderUnavailable answers a page or POST this till does not offer
// (flag off, a market without provider choice, or no signing add-on enabled
// and no provider chosen yet: signingProviderAvailable) in plain words, never a bare
// "Not found / Something went wrong" (ut-docs#7924).
func fiscalProviderUnavailable(w http.ResponseWriter, r *http.Request) {
	httpx.RenderErrorTitled(w, r, http.StatusNotFound, "settings.fiscal_provider.unavailable.title", "settings.fiscal_provider.unavailable.needs_signer", nil)
}

func registerFiscalProvider(mux *http.ServeMux, d *common.Deps) {
	offer := &easyOffer{client: fiscalconnect.New()}
	registerFiscalEasyConnect(mux, d, offer)
	available := func(w http.ResponseWriter, r *http.Request) bool {
		if !signingProviderAvailable(r.Context(), d) {
			fiscalProviderUnavailable(w, r)
			return false
		}
		return true
	}

	mux.HandleFunc("GET /ui/settings/fiscal-provider", func(w http.ResponseWriter, r *http.Request) {
		if !available(w, r) || !requireSetupAdmin(w, r) || !requirePage(d, w, r, "settings") {
			return
		}
		ctx := r.Context()
		cur, curErr := fiscal.ActiveProvider(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
		leavingAsks := curErr != nil || signingNeedsPIN(ctx, d, cur)
		drivers := signingdevice.Drivers()
		st := signingdevice.Default().Status()
		// A provider that cannot be chosen any more, or a card this build has no
		// driver for, is shown as no provider (ADR-0293). Only what is shown:
		// the stored value and the sales gate do not change.
		oldChoice := false
		hardwareOK := fiscal.Selectable(fiscal.ProviderHardware, drivers)
		if !fiscal.IsCloudAccountProvider(cur) && !(cur == fiscal.ProviderHardware && hardwareOK) {
			oldChoice = cur != fiscal.ProviderNone
			cur = fiscal.ProviderNone
		}
		_, admin := signedInAdmin(r)
		providerData := map[string]any{
			"noPIN":         admin && !leavingAsks,
			"title":         httpx.T(httpx.RequestLocale(r), "settings.fiscal_provider.title"),
			"theme":         d.ResolvedTheme(r),
			"menuItems":     d.MenuSnapshot(),
			"current":       cur,
			"oldChoice":     oldChoice,
			"cloudProvider": fiscal.ProviderFiskaltrust,
			"cloudOK":       fiscal.SelectableCloud(fiscal.ProviderFiskaltrust, signingProviderFlagOn(d), fiscalStatusAvailable(ctx, d)),
			"satellite":     tillFollowsMain(ctx, d),
			"canChange":     canPerform(d, r, fiscalProviderAction) && !tillFollowsMain(ctx, d),
			"deviceState":   string(st.State),
			"signingOff":    sdGet(ctx, d, fiscalSigningSwitchKey) == fiscalSigningSwitchOff,
			"signingPaused": fiscalBreakerOpen(d),
			"notReady":      fiscalNotReady(ctx, d),
			// Holds no account and never signs: not an unfinished set-up.
			"mainTillSigns": cloudSignerOnMainTill(ctx, d),
			"msgKey":        httpx.QueryMsgKey(r),
			"blockers":      r.URL.Query()["blocked"],
		}
		page := "ui/pages/fiscal_provider.html"
		if easyCards(r, d, offer, cur, oldChoice, providerData) {
			page = "ui/pages/fiscal_provider_easy.html"
		}
		// One of the /admin tree's destinations (Fiscal cluster): an htmx request from
		// that panel gets just the content block plus an out-of-band tree refresh, like
		// /fiscal-register; a plain GET still gets the full standalone page.
		if httpx.IsFragmentSwap(w, r) {
			httpx.RenderContentFragment(page, providerData)(w, r)
			writeAdminTreeOOB(w, r, httpx.FuncsFor(httpx.RequestLocale(r)), "/ui/settings/fiscal-provider", adminTreeGroups(d, r))
			return
		}
		httpx.Render(page, providerData)(w, r)
	})

	mux.HandleFunc("POST /api/settings/fiscal-provider", func(w http.ResponseWriter, r *http.Request) {
		if !ownPagePost(w, r) || !available(w, r) || !requireSetupAdmin(w, r) {
			return
		}
		ctx := r.Context()
		// A satellite never writes it: the key is shop-wide and the main
		// till is authoritative (ADR-0226).
		if tillFollowsMain(ctx, d) {
			httpx.RenderError(w, r, http.StatusConflict, "settings.fiscal_provider.satellite_readonly", nil)
			return
		}
		if !canPerform(d, r, fiscalProviderAction) {
			httpx.RenderError(w, r, http.StatusForbidden, "fiscaldevice.error.owner_required", nil)
			return
		}
		to := strings.TrimSpace(r.FormValue("provider"))
		pin := r.FormValue("owner_pin")
		delete(r.PostForm, "owner_pin")
		delete(r.Form, "owner_pin")
		actor, admin := signedInAdmin(r)
		signingChangeMu.Lock()
		defer signingChangeMu.Unlock()
		country := d.CurrentState().Country
		from, err := fiscal.ActiveProvider(ctx, fiscalSettingsReader(d), country)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		}
		// "None" stops signing, like the signing switch: it asks each time.
		if !admin || to == fiscal.ProviderNone || from != to && signingNeedsPIN(ctx, d, from) {
			var ok bool
			if actor, ok = sdOwnerPIN(d, w, r, pin); !ok {
				return
			}
		}
		if !fiscal.Selectable(to, signingdevice.Drivers()) && !fiscal.SelectableCloud(to, signingProviderFlagOn(d), fiscalStatusAvailable(ctx, d)) {
			httpx.RenderError(w, r, http.StatusConflict, "settings.fiscal_provider.not_available", nil)
			return
		}
		if from == to {
			http.Redirect(w, r, "/ui/settings/fiscal-provider", http.StatusSeeOther)
			return
		}
		blockers, err := providerBoundaryBlockers(ctx, d, from, to)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		}
		if len(blockers) > 0 {
			q := ""
			for _, b := range blockers {
				q += "&blocked=" + b
			}
			http.Redirect(w, r, "/ui/settings/fiscal-provider?msg=settings.fiscal_provider.confirm.title"+q, http.StatusSeeOther)
			return
		}
		if err := changeSigningProvider(ctx, d, actor, from, to, signingChanged(map[string]string{})); err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		}
		http.Redirect(w, r, "/ui/settings/fiscal-provider?msg=settings.fiscal_provider.changed", http.StatusSeeOther)
	})
	registerFiscalSigningSwitch(mux, d)
}

// changeSigningProvider stores the new provider, with the settings in extra
// beside it, and journals the change. The caller has checked the person, the
// main till and the boundary (providerBoundaryBlockers).
func changeSigningProvider(ctx context.Context, d *common.Deps, actor, from, to string, extra map[string]string) error {
	payload := map[string]any{
		"from": from, "to": to, "actor": actor,
		"serial":                 sdGet(ctx, d, keySDSerial),
		"last_signature_counter": sdGet(ctx, d, keySDLastExportCtr),
		"export_file_sha256":     sdGet(ctx, d, keySDLastExportSum),
	}
	if from == fiscal.ProviderHardware {
		if c, err := signingdevice.Default().Counters(ctx); err == nil {
			payload["last_tx"], payload["last_signature_counter"] = c.Tx, c.SignatureMax
		}
	}
	// A mark earned with a cloud account ends with it (ut-docs#8922). While
	// "from" is still the active provider, so the mark is recognised as its.
	if fiscal.IsCloudAccountProvider(from) {
		if err := clearSigningProof(ctx, d, actor, "provider_changed"); err != nil {
			return err
		}
	}
	// Selecting hardware does NOT set the configured key: only the wizard does.
	kv := map[string]string{fiscal.SigningProviderKey(d.CurrentState().Country): to}
	for k, v := range extra {
		kv[k] = v
	}
	if err := sdSet(ctx, d, kv); err != nil {
		return err
	}
	sdAudit(ctx, d, actor, "provider", "changed", payload)
	ensureSigningDevice(ctx, d)
	return nil
}

// sdOwnerPIN verifies an owner (admin/super_admin) PIN and returns that
// owner's id. The shared login lockout applies, so this is no brute-force
// oracle. Renders the refusal itself.
func sdOwnerPIN(d *common.Deps, w http.ResponseWriter, r *http.Request, pin string) (string, bool) {
	id, code, key, err := ownerPINCheck(d, r, pin)
	if code != 0 {
		httpx.RenderError(w, r, code, key, err)
		return "", false
	}
	return id, true
}

// ownerPINCheck is sdOwnerPIN without the rendering: the owner's id, or the
// HTTP status and i18n key of the refusal (code 0 = accepted). The connect
// screen renders its own inline error.
func ownerPINCheck(d *common.Deps, r *http.Request, pin string) (id string, code int, key string, err error) {
	if strings.TrimSpace(pin) == "" {
		return "", http.StatusForbidden, "fiscaldevice.error.owner_required", nil
	}
	svc := d.AuthSvc
	if svc == nil {
		svc = auth.NewService(d.Db)
	}
	approver, aerr := svc.AuthorizeManager(r.Context(), pin)
	switch {
	case errors.Is(aerr, auth.ErrLockedOut), errors.Is(aerr, auth.ErrInvalidPIN):
		return "", http.StatusForbidden, "fiscaldevice.error.owner_required", aerr
	case aerr != nil:
		return "", http.StatusInternalServerError, "fiscaldevice.error.server", aerr
	}
	if !isAdminRole(approver.Role) {
		return "", http.StatusForbidden, "fiscaldevice.error.owner_required", nil
	}
	return approver.ID, 0, "", nil
}

// fiscalNotReady reports whether the signing pages must say that this is test
// mode (ut-docs#8918): in a market with a signing provider, until the shop is live
// for real signing. Settings that cannot be read count as not ready. It only
// informs; the sales gate decides on its own.
func fiscalNotReady(ctx context.Context, d *common.Deps) bool {
	country := d.CurrentState().Country
	if !fiscal.SupportsSigningProviderChoice(country) {
		return false
	}
	live, err := fiscal.LiveForRealSigning(ctx, fiscalSettingsReader(d), country)
	return err != nil || !live
}

// signingChangeMu is held while a change of the signing connection is checked
// and written, so that two changes never mix. Never while the cloud or the
// signer is asked.
var signingChangeMu sync.Mutex

// signingNeedsPIN: leaving the provider from, which is the active one, needs the
// owner's PIN: a card that was set up, or a live or proven account. What cannot
// be read counts as yes. my. never makes such a change.
func signingNeedsPIN(ctx context.Context, d *common.Deps, from string) bool {
	switch {
	case from == fiscal.ProviderHardware:
		if len(signingDrivers()) > 0 {
			return true
		}
		setUp, err := sdCardEverSetUp(ctx, d)
		return err != nil || setUp
	case fiscal.IsCloudAccountProvider(from):
		proven, err := fiscal.ProvenForRealSigning(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
		if err != nil || proven {
			return true
		}
		acc, stored, err := fiscal.NewCloudAccountCredentialStore().Load()
		return err != nil || liveAccount(acc, stored)
	}
	return false
}
