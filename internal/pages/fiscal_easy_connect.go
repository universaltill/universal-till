package pages

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscalconnect"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The easy connection (ut-docs architecture/fiskaltrust-easy-connect.md): the
// admin taps the provider, then a CashBox, and the till is connected. No id,
// key or PIN is typed or shown. The owner can also pick the CashBox in my.;
// that arrives as a directive and runs the same connectPickedCashbox.
//
// The cloud decides whether a shop has this. Without it, for an additional
// till, without a signed-in admin, and for a live connection, the pages stay as
// they were (fiscal_provider.html and Connect).

const (
	fiscalProviderPath = "/ui/settings/fiscal-provider"
	easyListPath       = "/ui/settings/fiscal-provider/cashboxes"

	easySourcePicked = "picked"       // tapped on this till
	easySourceMy     = "from_my"      // picked in my.
	easyActorMy      = "owner in my." // in the audit entry; its actor is a user of this till, so cloudActor

	easyNotEnabled  = "settings.fiscal_easy.error.not_enabled"
	easyInvalid     = "settings.fiscal_easy.error.invalid_request"
	easyNotMainTill = "settings.fiscal_easy.error.not_main_till"
	easyNotTied     = "settings.fiscal_easy.state.not_tied"
	easyTestOnly    = "settings.fiscal_easy.error.test_only"
	easySuperseded  = "settings.fiscal_easy.error.superseded"
	easyUnavailable = "settings.fiscal_connect.unavailable"
	easyBusy        = "settings.fiscal_connect.step.busy"

	easyListFresh = 30 * time.Second // from the first screen to the list, one question
	easyOfferWait = 4 * time.Second  // the first screen does not wait longer for the cloud
)

// easyCodeKeys maps the codes of the cloud to a sentence; any other code is
// "something went wrong". Literal keys so the i18n guards see them.
var easyCodeKeys = map[string]string{
	"unauthorized":               "settings.fiscal_easy.error.not_linked",
	"device_credential_required": "settings.fiscal_easy.error.not_linked",
	fiscalconnect.CodeNotLinked:  "settings.fiscal_easy.error.not_linked",
	"not_main_till":              easyNotMainTill,
	fiscalconnect.CodeNotEnabled: easyNotEnabled,
	"cashbox_not_found":          "settings.fiscal_easy.error.cashbox_not_found",
	"tie_ended":                  easyNotTied,
	"not_tied":                   easyNotTied,
	"request_not_valid":          "settings.fiscal_easy.error.request_not_valid",
	"till_key_conflict":          "settings.fiscal_easy.error.till_key_conflict",
	"no_till_key":                "settings.fiscal_easy.error.no_till_key",
	"rate_limited":               "settings.fiscal_easy.error.rate_limited",
	"provider_no_access":         "settings.fiscal_easy.error.provider_no_access",
	"provider_unavailable":       "settings.fiscal_easy.error.provider_unavailable",
	"not_configured":             "settings.fiscal_easy.error.provider_unavailable",
	fiscalconnect.CodeOffline:    "settings.fiscal_easy.error.offline",
	fiscalconnect.CodeTimeout:    "settings.fiscal_easy.error.timeout",
}

// easyRefusalKeys are the sentences the list page shows after a refused tap.
var easyRefusalKeys = func() map[string]bool {
	out := map[string]bool{easyInvalid: true, easyTestOnly: true, easyUnavailable: true, easyBusy: true, easySuperseded: true}
	for _, k := range easyCodeKeys {
		out[k] = true
	}
	for _, k := range []string{"open_shift", "open_sale", "open_transaction", "export_first", "card_unreadable"} {
		out["settings.fiscal_provider.blocked."+k] = true
	}
	return out
}()

func easyErrorKey(err error) string {
	var ce *fiscalconnect.Error
	if errors.As(err, &ce) && easyCodeKeys[ce.Code] != "" {
		return easyCodeKeys[ce.Code]
	}
	return easyInvalid
}

func easyTarget(d *common.Deps) fiscalconnect.Target {
	t, ok := payBrokerTarget(d.Cfg)
	if !ok {
		return fiscalconnect.Target{}
	}
	m := enroll.Effective(d.Cfg).Marketplace
	return fiscalconnect.Target{BaseURL: t.BaseURL, Bearer: t.Bearer, StoreID: m.StoreID, DeviceID: m.DeviceID}
}

// easyOffer is what the cloud last said about this shop, in memory only.
type easyOffer struct {
	client *fiscalconnect.Client

	call sync.Mutex // one question at a time

	mu   sync.Mutex
	from fiscalconnect.Target // whose answer this is
	on   bool                 // the cloud offers the easy connection
	list fiscalconnect.List
	at   time.Time // of a good list
}

// ask returns the shop's CashBoxes; a list of the last seconds is used again.
func (o *easyOffer) ask(ctx context.Context, d *common.Deps) (fiscalconnect.List, error) {
	o.call.Lock()
	defer o.call.Unlock()
	target := easyTarget(d)
	o.mu.Lock()
	if o.from != target {
		o.from, o.on, o.list, o.at = target, false, fiscalconnect.List{}, time.Time{}
	}
	list, fresh := o.list, time.Since(o.at) < easyListFresh
	o.mu.Unlock()
	if fresh {
		return list, nil
	}
	list, err := o.client.List(ctx, target, fiscal.ProviderFiskaltrust)
	o.mu.Lock()
	defer o.mu.Unlock()
	switch key := easyErrorKey(err); {
	case err == nil:
		o.on, o.list = true, list
		if list.State == fiscalconnect.StateReady {
			o.at = time.Now()
		}
	case key == easyNotEnabled:
		o.on = false
	case key == easyCodeKeys["provider_no_access"] || key == easyCodeKeys["provider_unavailable"]:
		o.on = true // said after the switch was read
	}
	return list, err
}

// offered: does the cloud offer this shop the easy connection? It waits only a
// moment; without an answer in time the last known one counts.
func (o *easyOffer) offered(ctx context.Context, d *common.Deps) bool {
	done := make(chan struct{})
	d.AsyncWork.Add(1)
	go func() {
		defer logging.RecoverAndLog("fiscal.easy_offer")
		defer d.AsyncWork.Done()
		defer close(done)
		_, _ = o.ask(context.WithoutCancel(ctx), d)
	}()
	wait := time.NewTimer(easyOfferWait)
	defer wait.Stop()
	select {
	case <-done:
	case <-wait.C:
	case <-ctx.Done():
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.on
}

// forget makes the next list page ask the cloud again.
func (o *easyOffer) forget() {
	o.mu.Lock()
	o.at = time.Time{}
	o.mu.Unlock()
}

// named is the CashBox with this id in the last list, however old.
func (o *easyOffer) named(id string) fiscalconnect.Cashbox {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, b := range o.list.Cashboxes {
		if b.ID == id {
			return b
		}
	}
	return fiscalconnect.Cashbox{}
}

// easyBox is one button; N names it when the CashBox has no description.
type easyBox struct {
	fiscalconnect.Cashbox
	N int
}

// easyPossible: this till could use the easy connection at all.
func easyPossible(ctx context.Context, d *common.Deps) bool {
	return signingProviderAvailable(ctx, d) &&
		fiscal.SelectableCloud(fiscal.ProviderFiskaltrust, signingProviderFlagOn(d), fiscalStatusAvailable(ctx, d))
}

// easyRefusal is why a CashBox was not connected: the text keys for this till's
// screen, and the code that my. knows (the contract's closed list).
type easyRefusal struct {
	code string
	keys []string
}

func refuseEasy(code string, keys ...string) *easyRefusal {
	return &easyRefusal{code: code, keys: keys}
}

// refuseCloud is a refusal of the cloud, or of its answer.
func refuseCloud(err error) *easyRefusal {
	key, code := easyErrorKey(err), "invalid_request"
	var ce *fiscalconnect.Error
	if errors.As(err, &ce) && key != easyInvalid {
		code = ce.Code
	}
	switch code { // my. knows the codes of the contract only
	case fiscalconnect.CodeNotLinked:
		code = "unauthorized"
	case fiscalconnect.CodeOffline, fiscalconnect.CodeTimeout:
		code = "provider_unavailable"
	}
	return refuseEasy(code, key)
}

// pickedCashbox is one choice, from a tap or from my.
type pickedCashbox struct {
	id, actor, source string
	client            *fiscalconnect.Client
	// directive is the id of the message from my.; "" for a tap.
	directive string
}

// A change at this till counts more than a wish from my. that was waiting at
// that moment. No clock decides it: the change sets a new mark, and while the
// mark is not settled every wish is refused. A check-in that started after the
// change settles it once all its messages were handled.
const (
	signingMarkKey    = "fiscal.connection_change"
	signingSettledKey = "fiscal.connection_change_settled"
)

// signingChanged adds the mark to the settings that are written with a change.
func signingChanged(kv map[string]string) map[string]string {
	kv[signingMarkKey] = uuid.NewString()
	return kv
}

// signingChangeWaits: a change at this till is not settled yet.
func signingChangeWaits(ctx context.Context, d *common.Deps) (bool, error) {
	mark, _, err := d.Settings.Get(ctx, signingMarkKey)
	if err != nil || mark == "" {
		return false, err
	}
	settled, _, err := d.Settings.Get(ctx, signingSettledKey)
	return settled != mark, err
}

// settleSigningChange is cloudsync.Hooks.CheckinStarted. Only the mark that was
// there before the check-in is settled: one set meanwhile stays.
func settleSigningChange(ctx context.Context, d *common.Deps) func() {
	mark, _, err := d.Settings.Get(ctx, signingMarkKey)
	if err != nil || mark == "" || sdGet(ctx, d, signingSettledKey) == mark {
		return func() {}
	}
	return func() {
		if err := sdSet(ctx, d, map[string]string{signingSettledKey: mark}); err != nil {
			logging.L().Errorf("fiscal easy connect: settle the change: %v", err)
		}
	}
}

// easyAsksPIN: a tap would leave a signer that only the owner's PIN leaves. The
// provider page asks for it.
const easyAsksPIN = "pin_needed"

// easyConnectBusy: one connection at a time, from whichever side.
var easyConnectBusy sync.Mutex

// connectPickedCashbox is the one way to connect a CashBox that was picked and
// not typed. A refusal means that nothing changed. Otherwise the connection is
// stored and step is the step of the connection test that failed ("" = passed).
func connectPickedCashbox(ctx context.Context, d *common.Deps, in pickedCashbox) (step string, refusal *easyRefusal) {
	switch {
	case tillFollowsMain(ctx, d):
		return "", refuseEasy("not_main_till", easyNotMainTill)
	case !easyPossible(ctx, d):
		return "", refuseEasy("not_available", easyUnavailable)
	case !fiscalconnect.ValidID(in.id):
		return "", refuseEasy("invalid_request", easyInvalid)
	}
	if !easyConnectBusy.TryLock() {
		return "", refuseEasy("busy", easyBusy)
	}
	defer easyConnectBusy.Unlock()

	country := d.CurrentState().Country
	store := fiscal.NewCloudAccountCredentialStore()
	serverError := func(what string, err error) *easyRefusal {
		logging.L().Errorf("fiscal easy connect: %s: %v", what, err)
		return refuseEasy("failed", easyInvalid)
	}
	// boundary: no live connection, no later change here, no signer that needs the
	// PIN, no open shift or sale. It returns the provider that is active now.
	var old fiscal.CloudAccount
	var stored bool
	boundary := func() (string, *easyRefusal) {
		var err error
		if old, stored, err = store.Load(); err != nil {
			return "", serverError("read the stored connection", err)
		}
		if in.source == easySourceMy {
			if proven, err := fiscal.ProvenForRealSigning(ctx, fiscalSettingsReader(d), country); err != nil || proven {
				return "", refuseEasy("change_at_till", "settings.fiscal_easy.error.change_at_till") // not known is a no
			}
			if waits, err := signingChangeWaits(ctx, d); err != nil || waits {
				return "", refuseEasy("replaced", easySuperseded)
			}
		}
		if liveAccount(old, stored) {
			return "", refuseEasy("live_account_present", easyTestOnly)
		}
		from, err := fiscal.ActiveProvider(ctx, fiscalSettingsReader(d), country)
		if err != nil {
			return "", serverError("read the provider", err)
		}
		if from != fiscal.ProviderFiskaltrust && signingNeedsPIN(ctx, d, from) {
			if in.source == easySourceMy {
				return "", refuseEasy("change_at_till", "settings.fiscal_easy.error.change_at_till")
			}
			return "", refuseEasy(easyAsksPIN, easyInvalid)
		}
		blockers, err := providerBoundaryBlockers(ctx, d, from, fiscal.ProviderFiskaltrust)
		if err != nil {
			return "", serverError("read shift and sales", err)
		}
		if len(blockers) > 0 {
			return "", refuseEasy("blocked_"+strings.TrimPrefix(blockers[0], "settings.fiscal_provider.blocked."), blockers...)
		}
		return from, nil
	}
	mark, _, err := d.Settings.Get(ctx, signingMarkKey)
	if err != nil {
		return "", serverError("read the last change", err)
	}
	if _, refusal := boundary(); refusal != nil {
		return "", refusal
	}
	token, err := in.client.Key(ctx, easyTarget(d), directivekey.Shared(), fiscal.ProviderFiskaltrust, in.id, uuid.NewString(), in.directive)
	if err != nil {
		return "", refuseCloud(err)
	}
	// From here on a closed page must not leave half a change. The cloud took
	// its time: a shift may be open by now, or the connection was changed.
	ctx = context.WithoutCancel(ctx)
	rec := fiscal.CloudAccount{Provider: fiscal.ProviderFiskaltrust, AccountID: in.id, AccessToken: token, Environment: fiscal.CloudEnvSandbox}
	change := func() *easyRefusal {
		signingChangeMu.Lock()
		defer signingChangeMu.Unlock()
		if now, _, err := d.Settings.Get(ctx, signingMarkKey); err != nil || now != mark {
			return refuseEasy("replaced", easySuperseded) // not known is a no
		}
		from, refusal := boundary()
		if refusal != nil {
			return refusal
		}
		proof, err := fiscal.ReadProviderProof(ctx, fiscalSettingsReader(d), country)
		if err == nil && !proof.SameAccount(rec) {
			err = clearSigningProof(ctx, d, in.actor, "account_changed")
		}
		if err != nil {
			return serverError("clear the old proof", err)
		}
		if err := beforeSigningChange(ctx, d, old != rec, in.source != easySourceMy); err != nil {
			return serverError("note the change", err)
		}
		if err := store.Save(rec); err != nil {
			return serverError("save", err)
		}
		env := map[string]string{fiscal.SigningProviderEnvKey(country): rec.Environment}
		if from == rec.Provider {
			err = sdSet(ctx, d, env)
		} else {
			err = changeSigningProvider(ctx, d, in.actor, from, rec.Provider, env)
		}
		if err != nil {
			// Saved but not in use: the test below says so (provider_inactive).
			logging.L().Errorf("fiscal easy connect: store provider: %v", err)
		}
		return nil
	}
	if refusal := change(); refusal != nil {
		return "", refusal
	}
	saved := map[string]any{"provider": rec.Provider, "environment": rec.Environment, "token_replaced": true, "source": in.source}
	if in.source == easySourceMy {
		saved["actor"] = easyActorMy
	}
	connectAudit(ctx, d, in.actor, "credential_saved", saved)
	step = testConnection(ctx, d, in.actor)
	if last, ok := fiscalStatusLast(ctx, d); step != "" && (!ok || last.OK()) {
		recordConnectStep(ctx, d, step) // the signer was not asked: no old result may stand
	}
	return step, nil
}

// cloudConnectFiscalProvider applies connect_fiscal_provider: the owner picked
// the CashBox in my. It refuses at once and never waits for a shift to close.
// The cloud keeps one code of a closed list and no other text. Applied means
// saved; whether it works is in this till's own signing report.
func cloudConnectFiscalProvider(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	refused := func(r *easyRefusal) error { return &cloudsync.ReasonError{Key: r.keys[0], Message: r.code} }
	id := p.ID("cashbox_id")
	if p.ID("provider") != fiscal.ProviderFiskaltrust || p.ID("environment") != fiscalconnect.Sandbox {
		return "", refused(refuseEasy("invalid_request", easyInvalid))
	}
	if acc, ok := signingAccount(ctx, d); ok && acc.AccountID == id && acc.Environment == fiscalconnect.Sandbox && easyTested(ctx, d) {
		return "already connected", nil
	}
	if _, refusal := connectPickedCashbox(ctx, d, pickedCashbox{id: id, actor: cloudActor, source: easySourceMy, client: fiscalconnect.New(), directive: cloudsync.DirectiveID(ctx)}); refusal != nil {
		return "", refused(refusal)
	}
	if err := sdSet(ctx, d, map[string]string{easyFromMyKey: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		logging.L().Errorf("fiscal easy connect: store the notice: %v", err)
	}
	return "saved", nil
}

// easyFromMyKey: when my. last connected a CashBox, until an admin or manager
// has seen the notice on the sale screen.
const easyFromMyKey = "fiscal.connected_from_my"

// easyFromMy: the sale screen of the main till says that the connection came
// from my. Nobody at the till did it.
func easyFromMy(ctx context.Context, d *common.Deps) bool {
	return signingProviderMarket(d) && !tillFollowsMain(ctx, d) && sdGet(ctx, d, easyFromMyKey) != ""
}

func registerFiscalEasyConnect(mux *http.ServeMux, d *common.Deps, offer *easyOffer) {
	gate := func(w http.ResponseWriter, r *http.Request) bool {
		if !signingProviderAvailable(r.Context(), d) {
			fiscalProviderUnavailable(w, r)
			return false
		}
		return requireSetupAdmin(w, r)
	}
	registerEasyNotice(mux, d)
	today := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, fiscalProviderPath, http.StatusSeeOther)
	}

	mux.HandleFunc("GET /ui/settings/fiscal-provider/cashboxes", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) || !requirePage(d, w, r, "settings") {
			return
		}
		ctx := r.Context()
		if _, admin := signedInAdmin(r); !admin || !easyPossible(ctx, d) {
			today(w, r)
			return
		}
		view := map[string]any{
			"title":     httpx.T(httpx.RequestLocale(r), "settings.fiscal_easy.title"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
		}
		var errs []string
		for _, k := range r.URL.Query()["err"] {
			if easyRefusalKeys[k] && len(errs) < 5 {
				errs = append(errs, k)
			}
		}
		acc, stored := signingAccount(ctx, d)
		connected := stored && easyTested(ctx, d)
		view["currentID"] = ""
		if connected {
			view["currentID"] = acc.AccountID
		}
		switch {
		case tillFollowsMain(ctx, d):
			errs = []string{easyNotMainTill}
			view["noRetry"] = true
		case r.URL.Query().Get("done") == "1" && stored:
			// What is stored decides what this screen says, not the address.
			view["done"], view["ok"] = true, connected
			view["cashbox"], view["cashboxID"] = offer.named(acc.AccountID), acc.AccountID
			if last, ok := fiscalStatusLast(ctx, d); ok && !connected {
				view["stepKey"] = connectStepKeys[last.Step]
			} else if ok {
				view["queueNotReady"] = queueStateOf(last) == QueueOutOfService
			}
		default:
			list, err := offer.ask(ctx, d)
			if err != nil && easyErrorKey(err) == easyNotTied {
				list, err = fiscalconnect.List{State: fiscalconnect.StateNotTied}, nil
			}
			if list.State == fiscalconnect.StateNotTied { // the page says it itself
				errs = slices.DeleteFunc(errs, func(k string) bool { return k == easyNotTied })
			}
			if err != nil {
				key := easyErrorKey(err)
				if key == easyNotEnabled {
					today(w, r)
					return
				}
				if len(errs) == 0 || errs[0] != key {
					errs = append(errs, key)
				}
				break
			}
			boxes := make([]easyBox, len(list.Cashboxes))
			for i, b := range list.Cashboxes {
				boxes[i] = easyBox{Cashbox: b, N: i + 1}
			}
			view["state"], view["company"], view["cashboxes"] = list.State, list.Company, boxes
		}
		view["errs"] = errs
		w.Header().Set("Cache-Control", "no-store")
		httpx.Render("ui/pages/fiscal_cashboxes.html", view)(w, r)
	})

	mux.HandleFunc("POST /api/settings/fiscal-provider/cashboxes/select", func(w http.ResponseWriter, r *http.Request) {
		if !ownPagePost(w, r) || !gate(w, r) {
			return
		}
		actor, admin := signedInAdmin(r)
		if !admin {
			today(w, r) // nobody to name: the typed way, with its PIN
			return
		}
		if !canPerform(d, r, fiscalProviderAction) {
			httpx.RenderError(w, r, http.StatusForbidden, connectKeyPfx+"owner_required", nil)
			return
		}
		_, refusal := connectPickedCashbox(r.Context(), d, pickedCashbox{id: r.PostFormValue("cashbox_id"), actor: actor, source: easySourcePicked, client: offer.client})
		if refusal == nil {
			http.Redirect(w, r, easyListPath+"?done=1", http.StatusSeeOther)
			return
		}
		if refusal.code == easyAsksPIN {
			today(w, r)
			return
		}
		switch refusal.keys[0] {
		case easyNotEnabled:
			offer.forget()
			today(w, r)
			return
		case easyCodeKeys["cashbox_not_found"], easyNotTied:
			offer.forget()
		}
		http.Redirect(w, r, easyListPath+"?"+url.Values{"err": refusal.keys}.Encode(), http.StatusSeeOther)
	})
}

// registerEasyNotice: the notice of easyFromMy goes when somebody who may
// change settings has seen it.
func registerEasyNotice(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/settings/fiscal-provider/cashboxes/notice-seen", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) || !canPerform(d, r, "settings") || tillFollowsMain(r.Context(), d) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if err := sdSet(r.Context(), d, map[string]string{easyFromMyKey: ""}); err != nil {
			logging.L().Errorf("fiscal easy connect: clear the notice: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// easyTested: the last connection test passed, with the connection stored now.
func easyTested(ctx context.Context, d *common.Deps) bool {
	last, ok := fiscalStatusLast(ctx, d)
	return ok && last.OK() && !last.OtherAccount
}

// easyCards reports whether the first screen is the two big cards, and fills
// what they show. Everything else keeps today's page.
func easyCards(r *http.Request, d *common.Deps, offer *easyOffer, current string, oldChoice bool, view map[string]any) bool {
	ctx := r.Context()
	if _, admin := signedInAdmin(r); !admin || oldChoice || tillFollowsMain(ctx, d) || !canPerform(d, r, fiscalProviderAction) ||
		current == fiscal.ProviderHardware || !easyPossible(ctx, d) {
		return false
	}
	acc, stored, err := fiscal.NewCloudAccountCredentialStore().Load()
	if err != nil || liveAccount(acc, stored) || !offer.offered(ctx, d) {
		return false
	}
	if _, ok := signingAccount(ctx, d); ok {
		view["connected"], view["cashbox"] = easyTested(ctx, d), offer.named(acc.AccountID)
	}
	return true
}
