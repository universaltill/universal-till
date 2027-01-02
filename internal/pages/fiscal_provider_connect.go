package pages

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Settings > Fiscal / TSE provider > Connect (ADR-0226 amendment 2026-12-03,
// ut-docs#7296; UX spec ux-notes.md). The shop types the account id and the
// access token of its cloud signing account at the MAIN till; the token is
// kept only in the cloud-account credential store on this till (never in
// settings, our cloud, a log, an audit row, a URL or any page). Germany is
// shadow/test only (ADR-0040): nothing here claims compliance. This screen
// does NOT set fiscal.signing_device_configured by itself (ADR-0226 D4): a
// passed test only records the accepted start receipt, and the first signed
// sale after it completes the proof (fiscal_provider_proof.go, ut-docs#8922).

const (
	connectPath   = "/ui/settings/fiscal-provider/connect"
	connectAPI    = "/api/settings/fiscal-provider/connect"
	connectKeyPfx = "settings.fiscal_connect."

	// entity type of the audit rows; none carries a secret or the account id.
	fiscalProviderAuditEntity = "fiscal_provider"
)

var accountIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// maxTokenLen bounds the posted token (the UX spec: never below 512).
const maxTokenLen = 4096

// connectStepKeys maps a result step to its sentence. Literal keys so the
// i18n guards see them.
var connectStepKeys = map[string]string{
	"no_credential":     "settings.fiscal_connect.step.no_credential",
	"provider_inactive": "settings.fiscal_connect.step.provider_inactive",
	"dns":               "settings.fiscal_connect.step.dns",
	"connect":           "settings.fiscal_connect.step.connect",
	"tls":               "settings.fiscal_connect.step.tls",
	"timeout":           "settings.fiscal_connect.step.timeout",
	"transport":         "settings.fiscal_connect.step.transport",
	"http_status":       "settings.fiscal_connect.step.http_status",
	stepRequestRefused:  "settings.fiscal_connect.step.request_refused",
	"auth":              "settings.fiscal_connect.step.auth",
	"parse":             "settings.fiscal_connect.step.parse",
	stepQueueClosed:     "settings.fiscal_connect.step.queue_closed",
	"not_permitted":     "settings.fiscal_connect.step.not_permitted",
	"busy":              "settings.fiscal_connect.step.busy",
}

// stepQueueClosed is the queue_reason of a signing queue that does not run.
const stepQueueClosed = "queue_closed"

func registerFiscalProviderConnect(mux *http.ServeMux, d *common.Deps) {
	available := func(w http.ResponseWriter, r *http.Request) bool {
		if !signingProviderAvailable(r.Context(), d) {
			fiscalProviderUnavailable(w, r)
			return false
		}
		return true
	}
	// writable gates every POST: not a satellite (the token lives on the main
	// till only), a signed-in admin, a signer that can answer.
	writable := func(w http.ResponseWriter, r *http.Request) bool {
		if !ownPagePost(w, r) || !available(w, r) || !requireSetupAdmin(w, r) {
			return false
		}
		if tillFollowsMain(r.Context(), d) {
			httpx.RenderError(w, r, http.StatusConflict, connectKeyPfx+"satellite_readonly", nil)
			return false
		}
		if !canPerform(d, r, fiscalProviderAction) {
			httpx.RenderError(w, r, http.StatusForbidden, connectKeyPfx+"owner_required", nil)
			return false
		}
		return true
	}
	flat := func(r *http.Request, name string) string {
		v := r.FormValue(name)
		delete(r.PostForm, name)
		delete(r.Form, name)
		return v
	}

	mux.HandleFunc("GET /ui/settings/fiscal-provider/connect", func(w http.ResponseWriter, r *http.Request) {
		if !available(w, r) || !requireSetupAdmin(w, r) || !requirePage(d, w, r, "settings") {
			return
		}
		renderConnect(w, r, d, http.StatusOK, connectView{})
	})
	redirect := func(w http.ResponseWriter, r *http.Request, msgKey string) {
		to := connectPath
		if msgKey != "" {
			to += "?msg=" + msgKey
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	}

	mux.HandleFunc("POST /api/settings/fiscal-provider/connect/save", func(w http.ResponseWriter, r *http.Request) {
		if !writable(w, r) {
			return
		}
		ctx := r.Context()
		pin, token := flat(r, "owner_pin"), flat(r, "access_token")
		accountID, env := strings.TrimSpace(r.FormValue("account_id")), strings.TrimSpace(r.FormValue("environment"))
		view := connectView{accountID: accountID, environment: env}
		if !fiscalStatusAvailable(ctx, d) {
			renderConnect(w, r, d, http.StatusConflict, view.fail("unavailable", ""))
			return
		}
		signingChangeMu.Lock()
		defer signingChangeMu.Unlock()
		store := fiscal.NewCloudAccountCredentialStore()
		old, stored, err := store.Load()
		if err != nil {
			logging.L().Errorf("fiscal connect: credential store unreadable")
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", nil)
			return
		}
		switch {
		case !accountIDRe.MatchString(accountID):
			renderConnect(w, r, d, http.StatusUnprocessableEntity, view.fail("account_id.invalid", "account_id"))
			return
		case !slices.Contains(offeredEnvironments(ctx, d), env):
			renderConnect(w, r, d, http.StatusUnprocessableEntity, view.fail("environment.invalid", "environment"))
			return
		case len(token) > maxTokenLen:
			renderConnect(w, r, d, http.StatusUnprocessableEntity, view.fail("token.too_long", "access_token"))
			return
		}
		replaced := strings.TrimSpace(token) != ""
		if !replaced {
			if !stored {
				renderConnect(w, r, d, http.StatusUnprocessableEntity, view.fail("token.required", "access_token"))
				return
			}
			token = old.AccessToken // empty with a stored token keeps it
		}
		actor, admin := signedInAdmin(r)
		// A live connection, the new one or the one it replaces, asks each time.
		if !admin || env != fiscal.CloudEnvSandbox || liveAccount(old, stored) {
			id, code, key, perr := ownerPINCheck(d, r, pin)
			if code != 0 {
				if code == http.StatusForbidden {
					renderConnect(w, r, d, code, view.fail("pin_wrong", "owner_pin"))
					return
				}
				httpx.RenderError(w, r, code, key, perr)
				return
			}
			actor = id
		}
		rec := fiscal.CloudAccount{Provider: fiscal.ProviderFiskaltrust, AccountID: accountID, AccessToken: strings.TrimSpace(token), Environment: env}
		// The proof belongs to one account in one environment. It goes first: if
		// it cannot be cleared, the account is not changed (ut-docs#8922).
		proof, perr := fiscal.ReadProviderProof(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
		if perr == nil && !proof.SameAccount(rec) {
			perr = clearSigningProof(ctx, d, actor, "account_changed")
		}
		if perr != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", perr)
			return
		}
		if err := beforeSigningChange(ctx, d, old != rec, true); err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		}
		if err := store.Save(rec); err != nil {
			logging.L().Errorf("fiscal connect: save failed")
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", nil)
			return
		}
		country := d.CurrentState().Country
		if err := sdSet(ctx, d, map[string]string{fiscal.SigningProviderEnvKey(country): env}); err != nil {
			logging.L().Warnf("fiscal connect: store environment: %v", err)
		}
		connectAudit(ctx, d, actor, "credential_saved", map[string]any{"provider": rec.Provider, "environment": env, "token_replaced": replaced})
		redirect(w, r, connectKeyPfx+"saved")
	})

	mux.HandleFunc("POST /api/settings/fiscal-provider/connect/remove", func(w http.ResponseWriter, r *http.Request) {
		if !writable(w, r) {
			return
		}
		ctx := r.Context()
		pin := flat(r, "owner_pin")
		actor, code, key, perr := ownerPINCheck(d, r, pin)
		if code != 0 {
			if code == http.StatusForbidden {
				renderConnect(w, r, d, code, connectView{}.fail("pin_wrong", "owner_pin"))
				return
			}
			httpx.RenderError(w, r, code, key, perr)
			return
		}
		signingChangeMu.Lock()
		defer signingChangeMu.Unlock()
		if err := beforeSigningChange(ctx, d, false, true); err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		}
		if err := clearSigningProof(ctx, d, actor, "account_removed"); err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		}
		if err := fiscal.NewCloudAccountCredentialStore().Delete(); err != nil {
			logging.L().Errorf("fiscal connect: remove failed")
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", nil)
			return
		}
		country := d.CurrentState().Country
		if err := sdSet(ctx, d, map[string]string{fiscal.SigningProviderEnvKey(country): ""}); err != nil {
			logging.L().Warnf("fiscal connect: clear environment: %v", err)
		}
		connectAudit(ctx, d, actor, "credential_removed", map[string]any{"provider": fiscal.ProviderFiskaltrust})
		redirect(w, r, connectKeyPfx+"removed")
	})

	mux.HandleFunc("POST /api/settings/fiscal-provider/connect/test", func(w http.ResponseWriter, r *http.Request) {
		if !writable(w, r) {
			return
		}
		ctx := r.Context()
		if !fiscalStatusCanTest(ctx, d) {
			renderConnect(w, r, d, http.StatusConflict, connectView{}.fail("unavailable", ""))
			return
		}
		// The outcome is stored (recordFiscalStatus / recordConnectStep) and shown
		// by the GET after the redirect, so a reload never asks the signer again.
		// ADR-0241 Decision 4.5: every attempt and its answer is journaled; the
		// journal never holds a token (only ok/step).
		if testConnection(ctx, d, actorIDFor(r)) == "busy" {
			renderConnect(w, r, d, http.StatusConflict, connectView{}.fail("step.busy", ""))
			return
		}
		redirect(w, r, "")
	})

	registerStartReceipt(mux, d, writable)

	mux.HandleFunc("POST /api/settings/fiscal-provider/connect/recover", func(w http.ResponseWriter, r *http.Request) {
		if !writable(w, r) {
			return
		}
		ctx := r.Context()
		pin := flat(r, "owner_pin")
		// One recovery at a time across check, ask and write: two overlapping
		// presses must not send two recovery receipts.
		if !fiscalRecoverBusy.TryLock() {
			renderConnect(w, r, d, http.StatusConflict, connectView{}.fail("step.busy", ""))
			return
		}
		defer fiscalRecoverBusy.Unlock()
		last, _ := fiscalStatusLast(ctx, d)
		if !last.needsRecover() || !fiscalStatusAvailable(ctx, d) {
			// The button exists only while the signer reported a failure state.
			renderConnect(w, r, d, http.StatusConflict, connectView{}.fail("unavailable", ""))
			return
		}
		actor, code, key, perr := ownerPINCheck(d, r, pin)
		if code != 0 {
			if code == http.StatusForbidden {
				renderConnect(w, r, d, code, connectView{}.fail("pin_wrong", "owner_pin"))
				return
			}
			httpx.RenderError(w, r, code, key, perr)
			return
		}
		connectAudit(ctx, d, actor, "recovery_requested", map[string]any{"provider": fiscal.ProviderFiskaltrust})
		asked, known := signingAccount(ctx, d)
		ans := askFiscalProviderStatus(ctx, d, fiscalStatusOpRecover)
		if known && !ans.Busy {
			noteProviderAnswer(ctx, d, fiscalStatusOpRecover, asked, actor, ans)
		}
		connectAudit(ctx, d, actor, "recovery_result", map[string]any{"provider": fiscal.ProviderFiskaltrust, "ok": ans.OK, "step": recoverStep(ans)})
		if ans.Busy {
			renderConnect(w, r, d, http.StatusConflict, connectView{}.fail("step.busy", ""))
			return
		}
		fiscalStatusLastMu.Lock()
		defer fiscalStatusLastMu.Unlock()
		last, _ = fiscalStatusLast(ctx, d)
		// last.At stays as it was: a recovery is not a test, and with no test
		// ever pressed the screen must not show a made-up test result.
		last.Recover, last.RecoverStep = "failed", recoverStep(ans)
		if ans.OK {
			last.FailedMode, last.NeedsRecover, last.NeedsRecoverAt, last.Recover, last.RecoverStep = false, false, time.Time{}, "ok", ""
		}
		writeFiscalStatusLast(ctx, d, last)
		redirect(w, r, "")
	})
}

// testConnection asks the signer once and journals the attempt and its answer.
// It returns the step that failed, "" when the test passed.
func testConnection(ctx context.Context, d *common.Deps, actor string) string {
	connectAudit(ctx, d, actor, "test_requested", map[string]any{"provider": fiscal.ProviderFiskaltrust})
	step := ""
	switch {
	case !fiscal.NewCloudAccountCredentialStore().Exists():
		step = "no_credential"
		recordConnectStep(ctx, d, step)
	case !activeProviderIs(ctx, d, fiscal.ProviderFiskaltrust):
		step = "provider_inactive"
		recordConnectStep(ctx, d, step)
	default:
		asked, known := signingAccount(ctx, d)
		ans := askFiscalProviderStatus(ctx, d, fiscalStatusOpTest)
		if known && !ans.Busy {
			noteProviderAnswer(ctx, d, fiscalStatusOpTest, asked, actor, ans)
		}
		step = recoverStep(ans)
	}
	connectAudit(ctx, d, actor, "test_result", map[string]any{"provider": fiscal.ProviderFiskaltrust, "ok": step == "", "step": step})
	return step
}

// liveAccount: a stored connection that is not to the test environment.
func liveAccount(acc fiscal.CloudAccount, stored bool) bool {
	return stored && acc.Environment != fiscal.CloudEnvSandbox
}

// canStartQueue: the stored account is a live one of a shop that may sign for
// real, its last test passed, and no start receipt was accepted yet
// (ut-docs#8923). In the test environment the add-on starts the queue itself.
func canStartQueue(ctx context.Context, d *common.Deps) bool {
	acc, ok := signingAccount(ctx, d)
	if !ok || acc.Environment != fiscal.CloudEnvProduction || !fiscalStatusCanTest(ctx, d) {
		return false
	}
	if last, ok := fiscalStatusLast(ctx, d); !ok || last.Status != "ok" {
		return false
	}
	if ok, err := fiscal.RealSalesAllowed(ctx, fiscalSettingsReader(d), d.CurrentState().Country); err != nil || !ok {
		return false
	}
	p, err := fiscal.ReadProviderProof(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
	return err == nil && (!p.SameAccount(acc) || p.StartReceiptAt == "")
}

// registerStartReceipt is the owner's one press that starts a live signing
// queue. Neither a test nor a sale ever does it.
func registerStartReceipt(mux *http.ServeMux, d *common.Deps, writable func(http.ResponseWriter, *http.Request) bool) {
	mux.HandleFunc("POST /api/settings/fiscal-provider/connect/start", func(w http.ResponseWriter, r *http.Request) {
		if !writable(w, r) {
			return
		}
		ctx := r.Context()
		pin := r.FormValue("owner_pin")
		delete(r.PostForm, "owner_pin")
		delete(r.Form, "owner_pin")
		if !fiscalRecoverBusy.TryLock() {
			renderConnect(w, r, d, http.StatusConflict, connectView{}.fail("step.busy", ""))
			return
		}
		defer fiscalRecoverBusy.Unlock()
		if !canStartQueue(ctx, d) {
			renderConnect(w, r, d, http.StatusConflict, connectView{}.fail("start.unavailable", ""))
			return
		}
		actor, code, key, perr := ownerPINCheck(d, r, pin)
		if code != 0 {
			if code == http.StatusForbidden {
				renderConnect(w, r, d, code, connectView{}.fail("pin_wrong", "owner_pin"))
				return
			}
			httpx.RenderError(w, r, code, key, perr)
			return
		}
		if r.PostFormValue("details_checked") != "yes" {
			renderConnect(w, r, d, http.StatusUnprocessableEntity, connectView{}.fail("start.details_missing", "details_checked"))
			return
		}
		// Asked is asked: a closed page must not lose the answer.
		ctx = context.WithoutCancel(ctx)
		asked, _ := signingAccount(ctx, d)
		connectAudit(ctx, d, actor, "start_receipt_requested", map[string]any{"provider": asked.Provider, "environment": asked.Environment, "details_checked": true})
		ans := askFiscalProviderStatus(ctx, d, fiscalStatusOpStart)
		if !ans.Busy {
			noteProviderAnswer(ctx, d, fiscalStatusOpStart, asked, actor, ans)
		}
		accepted := queueInService(ans)
		connectAudit(ctx, d, actor, "start_receipt_result", map[string]any{"provider": asked.Provider, "environment": asked.Environment, "ok": accepted, "step": recoverStep(ans)})
		if ans.Busy {
			renderConnect(w, r, d, http.StatusConflict, connectView{}.fail("step.busy", ""))
			return
		}
		fiscalStatusLastMu.Lock()
		last, _ := fiscalStatusLast(ctx, d)
		last.StartStep = ""
		if accepted {
			last.QueueState, last.QueueReason = ans.QueueState, ""
		} else if ans.QueueReason == stepQueueClosed {
			last.StartStep = stepQueueClosed
		} else if last.StartStep = recoverStep(ans); last.StartStep == "" {
			last.StartStep = "parse"
		}
		writeFiscalStatusLast(ctx, d, last)
		fiscalStatusLastMu.Unlock()
		http.Redirect(w, r, connectPath, http.StatusSeeOther)
	})
}

// fiscalRecoverBusy serialises the recovery handler (check, ask, write).
var fiscalRecoverBusy sync.Mutex

// recoverStep is the step to report for a recovery answer ("" when it worked).
func recoverStep(ans providerStatusResult) string {
	switch {
	case ans.OK:
		return ""
	case ans.Busy:
		return "busy"
	case ans.Step == "":
		return "parse"
	}
	return ans.Step
}

// beforeSigningChange is written before the stored connection changes, and the
// change stops if it cannot be: a passed test of another account must not count
// for the new one (otherAccount), and a wish from my. that was waiting must not
// undo a change made at this till (atTill).
func beforeSigningChange(ctx context.Context, d *common.Deps, otherAccount, atTill bool) error {
	if otherAccount {
		if err := noteOtherAccount(ctx, d); err != nil {
			return err
		}
	}
	if atTill {
		return sdSet(ctx, d, signingChanged(map[string]string{}))
	}
	return nil
}

// noteOtherAccount marks the last test result: it was not made with the
// connection stored now.
func noteOtherAccount(ctx context.Context, d *common.Deps) error {
	fiscalStatusLastMu.Lock()
	defer fiscalStatusLastMu.Unlock()
	if _, _, err := d.Settings.Get(ctx, fiscal.SigningProviderStatusKey(d.CurrentState().Country)); err != nil {
		return err
	}
	last, ok := fiscalStatusLast(ctx, d)
	if !ok || last.OtherAccount {
		return nil
	}
	last.OtherAccount = true
	return storeFiscalStatusLast(ctx, d, last)
}

// recordConnectStep stores a failed test that never reached the signer
// (nothing to ask), so the page after the redirect can show it.
func recordConnectStep(ctx context.Context, d *common.Deps, step string) {
	fiscalStatusLastMu.Lock()
	defer fiscalStatusLastMu.Unlock()
	writeFiscalStatusLast(ctx, d, keepNeedsRecover(ctx, d, providerStatusLast{At: time.Now().UTC(), Status: "failed", Step: step}, false))
}

func activeProviderIs(ctx context.Context, d *common.Deps, provider string) bool {
	p, err := fiscal.ActiveProvider(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
	return err == nil && p == provider
}

// offeredEnvironments are the environments the signer reported at the last
// test; before any test (or when it reported none) only the test environment
// is offered. Production is never offered unless the plugin reported it.
func offeredEnvironments(ctx context.Context, d *common.Deps) []string {
	if last, ok := fiscalStatusLast(ctx, d); ok && len(last.Environments) > 0 {
		return last.Environments
	}
	return []string{fiscal.CloudEnvSandbox}
}

func connectAudit(ctx context.Context, d *common.Deps, actor, action string, payload map[string]any) {
	if d.Db == nil {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := data.NewPOSRepo(d.Db).InsertAudit(ctx, nil, actor, fiscalProviderAuditEntity, fiscal.ProviderFiskaltrust, action, payload, now, ""); err != nil {
		logging.L().Errorf("fiscal connect: audit %s: %v", action, err)
	}
}

// connectView carries one render's transient state. It never holds a token or
// a PIN: those are dropped from the request before anything else runs.
type connectView struct {
	accountID, environment string
	errKey, errField       string
}

func (v connectView) fail(keySuffix, field string) connectView {
	v.errKey, v.errField = keySuffix, field
	return v
}

func renderConnect(w http.ResponseWriter, r *http.Request, d *common.Deps, status int, v connectView) {
	ctx := r.Context()
	loc := httpx.RequestLocale(r)
	satellite := tillFollowsMain(ctx, d)
	owner := canPerform(d, r, fiscalProviderAction)
	rec, stored, _ := fiscal.NewCloudAccountCredentialStore().Load()
	accountID, env := v.accountID, v.environment
	if accountID == "" {
		accountID = rec.AccountID
	}
	if env == "" {
		env = rec.Environment
	}
	envs := offeredEnvironments(ctx, d)
	if env == "" || !slices.Contains(envs, env) {
		env = envs[0]
	}
	last, hasLast := fiscalStatusLast(ctx, d)
	hasLast = hasLast && !last.At.IsZero() // a raised flag alone is not a test result
	_, admin := signedInAdmin(r)
	view := map[string]any{
		// Save goes without the PIN; the field stays at hand for the live choice.
		"noPIN":       admin && !liveAccount(rec, stored),
		"liveOffered": slices.ContainsFunc(envs, func(e string) bool { return e != fiscal.CloudEnvSandbox }),
		"liveChosen":  env != fiscal.CloudEnvSandbox,
		"title":       httpx.T(loc, connectKeyPfx+"title"),
		"theme":       d.ResolvedTheme(r),
		"menuItems":   d.MenuSnapshot(),
		"satellite":   satellite,
		"ownerOK":     owner,
		"readOnly":    satellite || !owner,
		"unavailable": !fiscalStatusAvailable(ctx, d),
		"canTest":     fiscalStatusCanTest(ctx, d),
		"stored":      stored,
		"accountID":   accountID,
		"environment": env,
		"envs":        envs,
		"hasLast":     hasLast,
		"lastTime":    httpx.FormatDateTime(last.At.Local(), loc),
		"lastHost":    last.Host,
		"lastOK":      last.Status == "ok",
		// Queue line only for a passed test that reported a known state; a
		// passed test with a queue that is not ready is not "accepted".
		"queueState":    queueStateOf(last),
		"queueNotReady": queueStateOf(last) == QueueOutOfService,
		"queueReason":   last.QueueReason,
		"failedMode":    last.needsRecover(),
		"recover":       last.Recover,
		"errField":      v.errField,
	}
	// The two steps before real sales (ut-docs#8922), for the stored account only.
	if proof, err := fiscal.ReadProviderProof(ctx, fiscalSettingsReader(d), d.CurrentState().Country); err == nil && stored && proof.SameAccount(rec) {
		view["proofStarted"], view["proofDone"] = proof.StartReceiptAt != "", proof.Complete()
		// The stored state is that of the last test; a sale signed since says more.
		if proof.Complete() && view["queueState"] == QueueInitialOperationSent {
			view["queueState"] = QueueReady
		}
		view["proofSandbox"] = proof.Environment != fiscal.CloudEnvProduction
	}
	view["notReady"] = fiscalNotReady(ctx, d) && !cloudSignerOnMainTill(ctx, d)
	view["removeStopsSales"], _ = fiscal.LiveForRealSigning(ctx, fiscalSettingsReader(d), d.CurrentState().Country)
	// The success banner comes from the redirect (?msg=, known keys only).
	view["msgKey"] = httpx.QueryMsgKey(r)
	if hasLast && last.Status == "ok" {
		// ut-docs#8212: a working signer is the moment to remind the shop of
		// its own till + TSE registration.
		view["fiscalReminder"] = fiscalRegisterReminder(ctx, d)
	}
	if v.errKey != "" {
		view["errKey"] = connectKeyPfx + v.errKey
	}
	if hasLast && !last.OK() {
		view["lastStepKey"] = connectStepKeys[last.Step]
	}
	if last.Recover == "failed" {
		view["recoverStepKey"] = connectStepKeys[last.RecoverStep]
	}
	seller, _ := sellerConfig(ctx, d)
	view["sellerName"], view["sellerAddress"], view["sellerVATNo"] = seller.Name, seller.Address, seller.VATNo
	if st, err := loadTSEProvisioningState(ctx, d); err == nil && st != nil {
		view["shopTaxNo"] = st.Identity.TaxNumber // typed at setup, if at all
	}
	if view["canStart"] = canStartQueue(ctx, d); last.StartStep != "" {
		view["startStepKey"] = connectStepKeys[last.StartStep]
	}
	// The page holds account details: never cached. The status is written on
	// the first byte so the locale cookie ResolveLocale may set still goes out.
	w.Header().Set("Cache-Control", "no-store")
	httpx.Render("ui/pages/fiscal_provider_connect.html", view)(&statusWriter{ResponseWriter: w, code: status}, r)
}

// queueStateOf is the stored queue state of a passed test ("" = unknown).
func queueStateOf(l providerStatusLast) string {
	if l.Status != "ok" {
		return ""
	}
	return cleanQueueState(l.QueueState)
}
