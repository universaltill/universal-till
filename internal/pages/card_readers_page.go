package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#6566: the card reader picker (every signed-in operator, a cashier
// included: read + choose only) and the manager's reader management page
// (Settings > Payments > Card readers, `settings` action, cashier gets 403).

var methodKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// readerPickerRow is one reader in the picker.
type readerPickerRow struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Method       string `json:"method"`
	ProviderName string `json:"-"` // payment_methods.name (a translator key)
	Kind         string `json:"kind"`
	State        string `json:"state"`
	Reason       string `json:"reason"` // i18n key, "" when ready
	Selectable   bool   `json:"selectable"`
	Default      bool   `json:"default"`
	LastUsed     bool   `json:"last_used"` // a payment was taken on this reader (the "Last used" tag needs it)
	OfflineKey   string `json:"-"`         // i18n key of the offline note (template only)
	BuiltIn      bool   `json:"-"`         // the on-reader app's own reader (template shows short labels only)
}

// readerOfflineKey is the picker's offline note for a reader kind (ADR-0205
// §1 "Offline column"). Only external works without internet; every other
// kind, and any unknown one, needs internet (never claim offline by mistake).
func readerOfflineKey(kind string) string {
	if kind == data.CardReaderKindExternal {
		return "card_reader.offline.external"
	}
	return "card_reader.offline.needs_internet"
}

// readerPickerView is what the picker fragment and its JSON twin carry.
type readerPickerView struct {
	Method     string            `json:"method"`
	Rows       []readerPickerRow `json:"readers"`
	DefaultID  string            `json:"default"`
	Pinned     bool              `json:"pinned"`
	Auto       bool              `json:"auto"` // exactly one selectable reader, nothing pinned: no picker
	Selectable int               `json:"selectable"`
	Total      money.Money       `json:"-"`
	// WaitMinutes: the most minutes a card result can take (the shop's
	// card wait plus its closing margin, rounded up), for the cancel lines.
	WaitMinutes int `json:"-"`
}

func reasonKeyFor(s cardreaders.State, plugin string) string {
	if plugin != "" {
		return "tap.reason." + plugin
	}
	switch s {
	case cardreaders.Busy:
		return "tap.reason.reader_busy"
	case cardreaders.Offline:
		return "tap.reason.reader_unreachable"
	case cardreaders.NeedsSetup:
		return "tap.reason.reader_needs_setup"
	case cardreaders.Unknown, cardreaders.Unchecked:
		return "card_reader.reason.unknown"
	}
	return ""
}

// buildReaderPicker assembles the picker for method ("" = every managed
// method). The provider state is asked only here (never on a sell-screen
// render), cached briefly and bounded; core's own busy/pinned knowledge wins.
func buildReaderPicker(ctx context.Context, d *common.Deps, method string) (readerPickerView, error) {
	view := readerPickerView{Method: method}
	repo := data.NewCardReaderRepo(d.Db)
	all, err := repo.ListActive(ctx)
	if err != nil {
		return view, err
	}
	// An additional till also lists the main's phones (relayed, never stored).
	if onAdditionalTill(ctx, d) {
		for _, m := range relayMethods(ctx, d, method) {
			all = append(all, relayedReaders(ctx, d, m)...)
		}
	}
	names := map[string]string{}
	if pms, err := data.NewPOSRepo(d.Db).ListActivePaymentMethods(ctx); err == nil {
		for _, m := range pms {
			names[m.ID] = m.Name
		}
	}
	source := effectiveReaderSource(ctx, d, readerSourcePOS)
	managed := map[string]bool{}
	var rows []data.CardReader
	for _, c := range all {
		if method != "" && c.MethodKey != method {
			continue
		}
		ok, seen := managed[c.MethodKey]
		if !seen {
			ok, err = methodManaged(ctx, d, c.PluginID, c.MethodKey)
			if err != nil {
				return view, err
			}
			managed[c.MethodKey] = ok
		}
		if ok && readerEligible(c, source) {
			rows = append(rows, c)
		}
	}
	if d.Engine != nil {
		view.Total = d.Engine.Basket().Total
	}
	view.WaitMinutes = cardResultMinutes(ctx, d)

	// A tender locked on an unknown outcome is pinned to its reader.
	pinnedID := ""
	unknownRows := map[string]bool{}
	if d.Engine != nil && d.Engine.TenderLock() != "" {
		for _, u := range d.Engine.PendingTender().Unknown {
			if u.ReaderRowID == "" {
				continue
			}
			unknownRows[u.ReaderRowID] = true
			if method == "" || u.MethodID == method {
				pinnedID = u.ReaderRowID
			}
		}
	}
	if pinnedID != "" {
		if isRelayRowID(pinnedID) {
			for _, c := range rows {
				if c.ID == pinnedID {
					rows = []data.CardReader{c}
					view.Pinned = true
				}
			}
		} else if c, err := repo.Get(ctx, pinnedID); err == nil {
			rows = []data.CardReader{c}
			view.Pinned = true
		}
	}

	inflight := cardreaders.SharedInFlight()
	var probes []cardreaders.Probe
	if !view.Pinned {
		for _, c := range rows {
			if _, core := phoneState(ctx, d, c); core {
				continue // a phone's presence is core's own knowledge (hub or relay)
			}
			if c.Kind == data.CardReaderKindExternal {
				continue // nothing to probe: the shop's own terminal is always ready
			}
			if !inflight.Has(c.ID) && !unknownRows[c.ID] {
				probes = append(probes, cardreaders.Probe{ID: c.ID, Method: c.MethodKey, Ref: c.ReaderRef})
			}
		}
	}
	states := map[string]cardreaders.Answer{}
	if len(probes) > 0 {
		states = cardreaders.SharedCache().States(ctx, probes, readerStateQuerier(d))
	}

	bestAt := ""
	for _, c := range rows {
		a := states[c.ID]
		if a.State == "" {
			a.State = cardreaders.Unknown
		}
		if st, core := phoneState(ctx, d, c); core && !view.Pinned {
			a = phoneAnswer(st)
		}
		if c.Kind == data.CardReaderKindExternal {
			a = cardreaders.Answer{State: cardreaders.Ready}
		}
		// The on-reader app's own reader has nothing to probe (the plugin answers "not_managed"): it is
		// the device itself, so it reads Ready, never Unknown / "Could not check".
		builtIn := buildinfo.OnReaderApp() && c.Transport == data.CardReaderTransportDeviceOwn
		if builtIn {
			a = cardreaders.Answer{State: cardreaders.Ready}
		}
		switch {
		case view.Pinned:
			a = cardreaders.Answer{State: cardreaders.Unknown}
		case inflight.Has(c.ID) || unknownRows[c.ID]:
			a = cardreaders.Answer{State: cardreaders.Busy, Reason: "reader_busy"}
		}
		row := readerPickerRow{
			ID: c.ID, Name: c.Name, Method: c.MethodKey, ProviderName: names[c.MethodKey], Kind: c.Kind, OfflineKey: readerOfflineKey(c.Kind),
			State: string(a.State), Reason: reasonKeyFor(a.State, a.Reason), Selectable: a.State.Selectable(),
			LastUsed: c.LastUsedAt != "", BuiltIn: builtIn,
		}
		if builtIn {
			row.OfflineKey = ""
		}
		if row.State == string(cardreaders.Ready) {
			row.Reason = ""
		}
		if row.Selectable {
			view.Selectable++
			// default: the newest last-used selectable reader, else the first.
			if view.DefaultID == "" || c.LastUsedAt > bestAt {
				view.DefaultID, bestAt = c.ID, c.LastUsedAt
			}
		}
		view.Rows = append(view.Rows, row)
	}
	for i := range view.Rows {
		view.Rows[i].Default = view.Rows[i].ID == view.DefaultID
	}
	view.Auto = !view.Pinned && view.Selectable == 1
	return view, nil
}

func registerCardReaders(mux *http.ServeMux, d *common.Deps) {
	// The picker: any signed-in operator (a sale-only cashier picks a reader).
	mux.HandleFunc("GET /api/pos/card-readers", func(w http.ResponseWriter, r *http.Request) {
		method := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("method")))
		if method != "" && !methodKeyRe.MatchString(method) {
			http.Error(w, "invalid method", http.StatusBadRequest)
			return
		}
		// Only the cashier's till has a picker; the self-order kiosk never does.
		if s := r.URL.Query().Get("source"); s != "" && s != readerSourcePOS {
			http.Error(w, "no reader picker for this surface", http.StatusForbidden)
			return
		}
		view, err := buildReaderPicker(r.Context(), d, method)
		if err != nil {
			logging.L().Errorf("card readers: picker: %v", err)
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "pos.error.server", "card-readers", err)
			return
		}
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			w.Header().Set("Content-Type", "application/json")
			rows := view.Rows
			if rows == nil {
				rows = []readerPickerRow{}
			}
			view.Rows = rows
			_ = json.NewEncoder(w).Encode(map[string]any{"data": view, "error": nil})
			return
		}
		httpx.RenderPartial("ui/partials/card_reader_picker.html", view)(w, r)
	})

	// "Reader busy - Clear": stops the reader's leftover action (a stale
	// process_payment_intent left by a till that crashed or was updated) via the
	// provider's readers hook (op "clear"), then re-renders the picker. Refused
	// while this till itself holds the reader for a sale. Cashier-level: no
	// money moves; the worst case is the customer re-taps.
	mux.HandleFunc("POST /api/pos/card-readers/{id}/clear", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		c, err := data.NewCardReaderRepo(d.Db).Get(r.Context(), id)
		if err != nil || isRelayRowID(id) || !methodKeyRe.MatchString(c.MethodKey) {
			http.Error(w, "unknown reader", http.StatusNotFound)
			return
		}
		inflight := cardreaders.SharedInFlight()
		if !inflight.Acquire(c.ID) {
			http.Error(w, "reader in use by a sale on this till", http.StatusConflict)
			return
		}
		defer inflight.Release(c.ID)
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		if _, ok, err := blockingPaymentEventDispatch(ctx, d, c.MethodKey, "readers", "", map[string]any{"op": "clear", "readers": []string{c.ReaderRef}}); err != nil || !ok {
			logging.L().Warnf("card readers: clear %s failed (dispatched=%v): %v", c.ID, ok, err)
		}
		cardreaders.SharedCache().Reset()
		view, err := buildReaderPicker(r.Context(), d, strings.ToLower(strings.TrimSpace(r.URL.Query().Get("method"))))
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "pos.error.server", "card-readers", err)
			return
		}
		httpx.RenderPartial("ui/partials/card_reader_picker.html", view)(w, r)
	})

	registerCardReaderSettings(mux, d)
	registerConnectAllow(mux, d)
	registerTapSettings(mux, d) // ut-docs#6458: Settings > Payments > Tap to Pay
}

// ---- manager page ----

type readerSettingsRow struct {
	data.CardReader
	ProviderName string // translator key
	KindKey      string
	NeedsUpdate  bool // plugin lacks the readers hook: listed read-only
	// UnattendedAllowed: the kiosk-default checkbox is offered (ticking it
	// would succeed). A row already ticked still shows it so it can be cleared.
	UnattendedAllowed bool
	LegacyKey         string // plugin setting that would be cleared on remove ("" = none)
	PluginName        string
}

type readerProviderOption struct{ Key, Name string }

type readerSettingsView struct {
	Rows         []readerSettingsRow
	Providers    []readerProviderOption
	Count, Max   int
	AtLimit      bool
	NeedsUpdate  []readerProviderOption
	Msg, MsgKind string
	MsgArg       string
	Restored     bool
	// CanFind: an installed plugin can list the account's readers (Find readers).
	CanFind bool
	// FindProviders: the methods Find readers can ask, only when there are two
	// or more to choose from.
	FindProviders []readerProviderOption
	// ConnectProviders: an installed payment plugin connects through its own
	// card (a connect block), so "no provider" is not what an empty Providers
	// list means.
	ConnectProviders bool
	// Found is the result of a Find readers action, nil before one ran.
	Found *readerFindView
}

// readerFindView is what a Find readers action shows (ADR-0260).
type readerFindView struct {
	Rows []foundReaderRow
	// Ran: the provider answered; an empty Rows then means no reader exists.
	Ran bool
	// Err is a known list error code ("" = none), shown as a label.
	Err string
	// AutoAdded names the reader a test shop got added for it.
	AutoAdded string
	// Replace: opened because a typed value was not a reader id.
	Replace bool
	// MethodKey is the payment method that was asked.
	MethodKey string
}

type foundReaderRow struct {
	ID, Label, DeviceType, Status, Mode string
	Online, Offline, Already            bool
}

func buildReaderSettings(ctx context.Context, d *common.Deps) (readerSettingsView, error) {
	view := readerSettingsView{Max: data.MaxActiveCardReaders}
	repo := data.NewCardReaderRepo(d.Db)
	plug := data.NewPluginRepo(d.Db)
	rows, err := repo.ListActive(ctx)
	if err != nil {
		return view, err
	}
	entries, err := plug.ListPaymentEntries(ctx)
	if err != nil {
		return view, err
	}
	hook := map[string]bool{}
	label := map[string]string{}
	pluginName := map[string]string{}
	var tapProviders []readerProviderOption
	for _, e := range entries {
		ok, err := plug.HasActiveHook(ctx, e.PluginID, readersHook(e.EntryKey))
		if err != nil {
			return view, err
		}
		hook[e.EntryKey] = ok
		label[e.EntryKey] = e.Label
		pluginName[e.EntryKey] = e.PluginName
		if hasConnectBlock(e.ConfigJSON) {
			view.ConnectProviders = true
		}
		if ok {
			opt := readerProviderOption{Key: e.EntryKey, Name: e.Label}
			if !plugins.IsTapEntryConfig(e.ConfigJSON) {
				view.FindProviders = append(view.FindProviders, opt)
			}
			switch {
			case relayCustodyEntry(e.ConfigJSON):
				// Paired through the cloud from the plugin's own card: a typed
				// reader id cannot work, so it is not offered (the POST refuses
				// it too: it accepts only a listed provider). Find readers stays.
			case plugins.IsTapEntryConfig(e.ConfigJSON):
				tapProviders = append(tapProviders, opt) // the phone, not a card reader: listed last
			default:
				view.Providers = append(view.Providers, opt)
			}
			view.CanFind = !buildinfo.OnReaderApp()
		}
	}
	view.Providers = append(view.Providers, tapProviders...)
	if len(view.FindProviders) < 2 {
		view.FindProviders = nil
	}
	seenUpdate := map[string]bool{}
	for _, c := range rows {
		row := readerSettingsRow{CardReader: c, ProviderName: label[c.MethodKey], KindKey: "card_reader.kind." + c.Kind, PluginName: pluginName[c.MethodKey], UnattendedAllowed: data.CardReaderUnattendedAllowed(c.Kind)}
		if c.Kind != data.CardReaderKindExternal && !hook[c.MethodKey] {
			row.NeedsUpdate = true
			if !seenUpdate[c.MethodKey] {
				seenUpdate[c.MethodKey] = true
				view.NeedsUpdate = append(view.NeedsUpdate, readerProviderOption{Key: c.MethodKey, Name: label[c.MethodKey]})
			}
		}
		if k, err := repo.LegacySettingKey(ctx, c); err == nil {
			row.LegacyKey = k
		}
		view.Rows = append(view.Rows, row)
	}
	view.Count = len(rows)
	view.AtLimit = view.Count >= data.MaxActiveCardReaders
	return view, nil
}

// settingsDenied is the cashier's 403 on a manager reader route.
func readerSettingsDenied(d *common.Deps, w http.ResponseWriter, r *http.Request) bool {
	if canPerform(d, r, "settings") {
		return false
	}
	httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
	return true
}

func readerAudit(d *common.Deps, r *http.Request, id, action string, payload map[string]any) {
	settingsAudit(r, data.NewPOSRepo(d.Db), elevationCheck{Outcome: allowed, ActorID: settingsActorID(r)}, "card_reader", id, action, payload)
}

// autoAddTestShopReaders is ADR-0260 §5: opening Settings > Payments > Card
// readers on a test shop adds a provider's single online reader (source auto).
// Best effort: it never fails the page (offline-first), and a live shop never
// reaches the provider.
func autoAddTestShopReaders(r *http.Request, d *common.Deps) {
	// The reader app never adds a reader (ADR-0235; the POST refuses too).
	if buildinfo.OnReaderApp() || !isTestShop(r.Context(), d) {
		return
	}
	// One deadline for the whole pass, so N providers on a dead network cost
	// one wait on page open, not N.
	ctx, cancel := context.WithTimeout(r.Context(), cardreaders.Deadline)
	defer cancel()
	plug := data.NewPluginRepo(d.Db)
	entries, err := plug.ListPaymentEntries(ctx)
	if err != nil {
		logging.L().Warnf("card readers: auto-add: %v", err)
		return
	}
	repo := data.NewCardReaderRepo(d.Db)
	for _, e := range entries {
		ok, err := plug.HasActiveHook(ctx, e.PluginID, readersHook(e.EntryKey))
		if err != nil || !ok {
			continue
		}
		// Only a method with no reader yet is ever auto-added: skip the
		// provider call entirely otherwise (AddDiscovered re-checks in its tx).
		if have, err := repo.ListActiveByMethod(ctx, e.EntryKey); err != nil || len(have) > 0 {
			continue
		}
		name := e.Label
		if name == "" {
			name = e.EntryKey
		}
		res := cardreaders.AutoAdd(ctx, cardreaders.AutoAddInput{Method: e.EntryKey, PluginID: e.PluginID, TestShop: true, FallbackName: name}, readerListQuerier(d), repo)
		if !res.Added {
			continue
		}
		cardreaders.SharedCache().Reset()
		readerAudit(d, r, res.ID, "card_reader_added", map[string]any{"method": e.EntryKey, "name": res.Name, "kind": res.Kind, "source": data.CardReaderSourceAuto})
	}
}

func registerCardReaderSettings(mux *http.ServeMux, d *common.Deps) {
	renderBodyFound := func(w http.ResponseWriter, r *http.Request, status int, msgKey, msgKind, arg string, found *readerFindView) {
		view, err := buildReaderSettings(r.Context(), d)
		if err != nil {
			logging.L().Errorf("card readers: settings: %v", err)
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "common.error.server", "card-readers", err)
			return
		}
		view.Msg, view.MsgKind, view.MsgArg = msgKey, msgKind, arg
		view.Found = found
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		httpx.RenderPartial("ui/partials/card_reader_settings_body.html", view)(w, r)
	}
	renderBody := func(w http.ResponseWriter, r *http.Request, status int, msgKey, msgKind, arg string) {
		renderBodyFound(w, r, status, msgKey, msgKind, arg, nil)
	}
	fail := func(w http.ResponseWriter, r *http.Request, err error) {
		key, status := "common.error.server", http.StatusInternalServerError
		arg := ""
		switch {
		case errors.Is(err, data.ErrCardReaderName):
			key, status = "card_reader.settings.err_name", http.StatusUnprocessableEntity
		case errors.Is(err, data.ErrCardReaderRef), errors.Is(err, data.ErrCardReaderKind):
			key, status = "card_reader.settings.err_ref", http.StatusUnprocessableEntity
		case errors.Is(err, data.ErrCardReaderLimit):
			key, status, arg = "card_reader.settings.limit_reached", http.StatusUnprocessableEntity, fmt.Sprint(data.MaxActiveCardReaders)
		case errors.Is(err, data.ErrCardReaderNotFound):
			key, status = "card_reader.invalid", http.StatusNotFound
		default:
			logging.L().Errorf("card readers: %v", err)
		}
		renderBody(w, r, status, key, "error", arg)
	}

	mux.HandleFunc("GET /settings/card-readers", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		// requirePage already checked "settings"; this is the same gate as the
		// POST routes' readerSettingsDenied, kept explicit next to the write.
		if canPerform(d, r, "settings") {
			autoAddTestShopReaders(r, d)
			// A machine paired from its plugin's card is a reader at once.
			autoAddConnectedReaders(r, d, "")
		}
		view, err := buildReaderSettings(r.Context(), d)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		allow := connectAllowFor(d, r, "")
		httpx.Render("ui/pages/card_readers.html", map[string]any{
			"title":     httpx.T(locale, "page.title.card_readers"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"readers":   view,
			// payments.providers: a payment plugin's setup card, on a till that may connect.
			"providersSlot": providersSlotAvailable(r.Context(), d),
			// The heading over the slot, only when a plugin can fill it (nothing is asked here).
			"providerCards": providerCardsExpected(r.Context(), d, allow),
			// A payment plugin still waiting for the manager's permission to connect.
			"connectAllow": allow,
		})(w, r)
	})

	// The list alone, for the page to redraw it when a pairing card just
	// added the paired machine (HX-Trigger ut-card-readers-changed). A POST like
	// the list's other htmx answers: it is a fragment, never a page.
	mux.HandleFunc("POST /settings/card-readers/refresh", func(w http.ResponseWriter, r *http.Request) {
		if readerSettingsDenied(d, w, r) {
			return
		}
		renderBody(w, r, http.StatusOK, "", "", "")
	})

	mux.HandleFunc("POST /settings/card-readers", func(w http.ResponseWriter, r *http.Request) {
		if readerSettingsDenied(d, w, r) {
			return
		}
		if buildinfo.OnReaderApp() {
			// ADR-0235: the built-in reader is the only one; no second row of
			// any kind (cloud, phone, sdk, external) can be added.
			renderBody(w, r, http.StatusConflict, "card_reader.settings.err_ref", "error", "")
			return
		}
		if err := r.ParseForm(); err != nil {
			renderBody(w, r, http.StatusBadRequest, "card_reader.settings.err_ref", "error", "")
			return
		}
		if r.Form.Get("kind") == data.CardReaderKindExternal {
			// ut-docs#6755: the shop's own terminal: core's, no plugin, ref made by the repo.
			c, err := data.NewCardReaderRepo(d.Db).Create(r.Context(), data.CardReader{
				Name: r.Form.Get("name"), MethodKey: data.PaymentMethodCardExternal, Kind: data.CardReaderKindExternal,
			})
			if err != nil {
				fail(w, r, err)
				return
			}
			cardreaders.SharedCache().Reset()
			readerAudit(d, r, c.ID, "card_reader_added", map[string]any{"method": c.MethodKey, "name": c.Name, "kind": c.Kind, "source": data.CardReaderSourceManual})
			renderBody(w, r, http.StatusOK, "card_reader.settings.saved", "ok", "")
			return
		}
		method := strings.ToLower(strings.TrimSpace(r.Form.Get("method_key")))
		// ADR-0260: a typed label such as TESTS710 is not a reader id. Say so,
		// and offer the account's real readers to take instead (one tap).
		if typed := strings.TrimSpace(r.Form.Get("reader_ref")); method != "" && method == readersMethod(r.Context(), d, "") && !cardreaders.IsReaderID(typed) {
			fv := foundView(r.Context(), d, findReaders(r.Context(), d, method, false), true)
			renderBodyFound(w, r, http.StatusUnprocessableEntity, "card_reader.settings.not_reader_id", "error", "", fv)
			return
		}
		view, err := buildReaderSettings(r.Context(), d)
		if err != nil {
			fail(w, r, err)
			return
		}
		pluginID := ""
		if entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(r.Context()); err == nil {
			for _, e := range entries {
				if e.EntryKey == method {
					pluginID = e.PluginID
				}
			}
		}
		qualified := false
		for _, p := range view.Providers {
			if p.Key == method {
				qualified = true
			}
		}
		if !qualified || pluginID == "" {
			// A plugin without the readers hook can't honour reader_id.
			renderBody(w, r, http.StatusUnprocessableEntity, "card_reader.settings.err_ref", "error", "")
			return
		}
		c, err := data.NewCardReaderRepo(d.Db).Create(r.Context(), data.CardReader{
			Name: r.Form.Get("name"), MethodKey: method, PluginID: pluginID, ReaderRef: strings.TrimSpace(r.Form.Get("reader_ref")),
		})
		if err != nil {
			fail(w, r, err)
			return
		}
		cardreaders.SharedCache().Reset()
		readerAudit(d, r, c.ID, "card_reader_added", map[string]any{"method": method, "name": c.Name, "kind": c.Kind, "source": data.CardReaderSourceManual})
		renderBody(w, r, http.StatusOK, "card_reader.settings.saved", "ok", "")
	})

	// ADR-0260: Find readers asks the provider which readers the account has
	// (a test shop with one online reader gets it added), and Add takes one the
	// manager picked from that list. Both are manager-only; neither is in a sale.
	mux.HandleFunc("POST /settings/card-readers/find", func(w http.ResponseWriter, r *http.Request) {
		if readerSettingsDenied(d, w, r) {
			return
		}
		if buildinfo.OnReaderApp() {
			renderBody(w, r, http.StatusConflict, "card_reader.settings.err_ref", "error", "")
			return
		}
		res := findReaders(r.Context(), d, readersMethod(r.Context(), d, r.FormValue("method_key")), true)
		if res.Added != nil && res.AddedNew {
			readerAudit(d, r, res.Added.ID, "card_reader_added", map[string]any{"method": res.Added.MethodKey, "name": res.Added.Name, "kind": res.Added.Kind, "source": data.CardReaderSourceAuto, "found": true})
		}
		fv := foundView(r.Context(), d, res, false)
		msg, kind := "", "ok"
		switch {
		case res.Added != nil && res.AddedNew:
			// the found block says "Added <name>."
		case res.NoPlugin:
			msg, kind = "card_reader.settings.find_no_plugin", "error"
		case !res.Ran:
			msg, kind = "card_reader.settings.find_failed", "error"
		case res.Answer.Error != "":
			msg, kind = "card_reader.settings.find_err."+res.Answer.Error, "error"
		}
		renderBodyFound(w, r, http.StatusOK, msg, kind, "", fv)
	})

	mux.HandleFunc("POST /settings/card-readers/found", func(w http.ResponseWriter, r *http.Request) {
		if readerSettingsDenied(d, w, r) {
			return
		}
		if buildinfo.OnReaderApp() {
			renderBody(w, r, http.StatusConflict, "card_reader.settings.err_ref", "error", "")
			return
		}
		if err := r.ParseForm(); err != nil {
			renderBody(w, r, http.StatusBadRequest, "card_reader.settings.err_ref", "error", "")
			return
		}
		id := strings.TrimSpace(r.Form.Get("reader_ref"))
		if !cardreaders.IsReaderID(id) {
			renderBody(w, r, http.StatusUnprocessableEntity, "card_reader.settings.not_reader_id", "error", "")
			return
		}
		// Never trust the form: the reader must be in a fresh answer of the provider.
		res := findReaders(r.Context(), d, readersMethod(r.Context(), d, r.FormValue("method_key")), false)
		var pick *cardreaders.ListedReader
		for i := range res.Answer.Readers {
			if res.Answer.Readers[i].ID == id {
				pick = &res.Answer.Readers[i]
			}
		}
		if pick == nil {
			renderBodyFound(w, r, http.StatusUnprocessableEntity, "card_reader.settings.err_ref", "error", "", foundView(r.Context(), d, res, false))
			return
		}
		mode := res.Mode
		if mode == "" {
			mode = readerModeOf(*pick)
		}
		c, added, err := addFoundReader(r.Context(), d, res.MethodKey, res.PluginID, mode, *pick)
		if err != nil {
			fail(w, r, err)
			return
		}
		cardreaders.SharedCache().Reset()
		if added {
			readerAudit(d, r, c.ID, "card_reader_added", map[string]any{"method": c.MethodKey, "name": c.Name, "kind": c.Kind, "source": data.CardReaderSourceManual, "found": true})
		}
		renderBody(w, r, http.StatusOK, "card_reader.settings.saved", "ok", "")
	})

	mux.HandleFunc("POST /settings/card-readers/{id}", func(w http.ResponseWriter, r *http.Request) {
		if readerSettingsDenied(d, w, r) {
			return
		}
		id := r.PathValue("id")
		if err := r.ParseForm(); err != nil {
			renderBody(w, r, http.StatusBadRequest, "card_reader.settings.err_name", "error", "")
			return
		}
		repo := data.NewCardReaderRepo(d.Db)
		var err error
		switch {
		case r.Form.Has("name"):
			err = repo.Rename(r.Context(), id, r.Form.Get("name"))
		case r.Form.Get("move") == "up":
			err = repo.Move(r.Context(), id, -1)
		case r.Form.Get("move") == "down":
			err = repo.Move(r.Context(), id, 1)
		case r.Form.Has("unattended"):
			err = repo.SetUnattendedDefault(r.Context(), id, r.Form.Get("unattended") == "1")
		default:
			renderBody(w, r, http.StatusBadRequest, "card_reader.settings.err_name", "error", "")
			return
		}
		if err != nil {
			fail(w, r, err)
			return
		}
		readerAudit(d, r, id, "card_reader_changed", map[string]any{})
		renderBody(w, r, http.StatusOK, "card_reader.settings.saved", "ok", "")
	})

	mux.HandleFunc("POST /settings/card-readers/{id}/remove", func(w http.ResponseWriter, r *http.Request) {
		if readerSettingsDenied(d, w, r) {
			return
		}
		id := r.PathValue("id")
		// A payment running on the reader, or a locked (outcome unknown)
		// tender pinned to it, still needs it: the retry on that same reader
		// is how the till learns whether the card was charged (review, #6566).
		if readerNeededByAPayment(d, id) {
			renderBody(w, r, http.StatusConflict, "card_reader.settings.err_in_use", "error", "")
			return
		}
		repo := data.NewCardReaderRepo(d.Db).OnSettingsChanged(func() { bumpPluginSettings(d) })
		cleared, err := repo.SoftRemove(r.Context(), id)
		if err != nil {
			fail(w, r, err)
			return
		}
		cardreaders.SharedCache().Reset()
		readerAudit(d, r, id, "card_reader_removed", map[string]any{"legacy_setting_cleared": cleared})
		renderBody(w, r, http.StatusOK, "card_reader.settings.saved", "ok", "")
	})
}

// readerNeededByAPayment: the registry row is in flight, or a locked tender on
// the till's or the walk-up kiosk's engine is pinned to it.
func readerNeededByAPayment(d *common.Deps, id string) bool {
	if cardreaders.SharedInFlight().Has(id) {
		return true
	}
	for _, e := range []*pos.Service{d.Engine, d.KioskEngine} {
		if e == nil || e.TenderLock() == "" {
			continue
		}
		for _, u := range e.PendingTender().Unknown {
			if u.ReaderRowID == id {
				return true
			}
		}
	}
	return false
}

// bumpPluginSettings invalidates plugin-settings caches after a registry
// removal cleared a legacy `*_reader_id` setting.
func bumpPluginSettings(d *common.Deps) {
	if d != nil && d.Db != nil {
		plugins.SharedBus(d.Db).BumpGeneration()
	}
}

// cardReaderGridView is what the sale screen's tender grid needs: whether one
// "Card" button replaces the managed methods' own buttons (ut-docs#6566 UX
// 2.1), whether it leads (the shop's preferred method is one of them) and the
// last used reader's name (a plain DB read at render: no provider call).
type cardReaderGridView struct {
	Show        bool
	First       bool
	DefaultName string
	// DefaultBuiltIn: the default reader is the on-reader app's own reader, so
	// the pay button shows the short "Built-in reader" label, never the stored
	// name (which repeats the button's own "Card reader").
	DefaultBuiltIn bool
	// LegacyCard: the grid still carries the generic "card" method (no reader
	// involved), so two buttons would both read "Card"; the template then
	// labels the reader one "Card reader" (O1, #6566).
	LegacyCard bool
}

// cardReaderGrid removes the managed (multi-reader) methods from the grid's
// per-provider buttons. A method with no registry row, or whose plugin does
// not declare the readers hook, keeps its own button exactly as before.
func cardReaderGrid(ctx context.Context, d *common.Deps, grid []data.PaymentMethod, preferred string) ([]data.PaymentMethod, cardReaderGridView) {
	var view cardReaderGridView
	// card_external (ut-docs#6755) is never its own button: it is a row in the
	// "Which reader?" picker. Drop it unconditionally; with an external row it
	// counts as a removed managed method below.
	hadExternal := false
	stripped := make([]data.PaymentMethod, 0, len(grid))
	for _, m := range grid {
		if m.ID == data.PaymentMethodCardExternal {
			hadExternal = true
			continue
		}
		stripped = append(stripped, m)
	}
	grid = stripped
	ensureBuiltInReader(ctx, d)
	repo := data.NewCardReaderRepo(d.Db)
	rows, err := repo.ListActive(ctx)
	if err != nil || len(rows) == 0 {
		return grid, view
	}
	source := effectiveReaderSource(ctx, d, readerSourcePOS)
	managed := map[string]bool{}
	checked := map[string]bool{}
	newest, newestAt, newestBuiltIn := "", "", false
	for _, c := range rows {
		if !checked[c.MethodKey] {
			checked[c.MethodKey] = true
			ok, err := methodManaged(ctx, d, c.PluginID, c.MethodKey)
			managed[c.MethodKey] = err == nil && ok
		}
		if !managed[c.MethodKey] || !readerEligible(c, source) {
			continue
		}
		view.Show = true
		if c.LastUsedAt != "" && c.LastUsedAt > newestAt {
			newest, newestAt = c.Name, c.LastUsedAt
			newestBuiltIn = buildinfo.OnReaderApp() && c.Transport == data.CardReaderTransportDeviceOwn
		}
	}
	if !view.Show {
		return grid, view
	}
	view.DefaultName, view.DefaultBuiltIn = newest, newestBuiltIn
	kept := make([]data.PaymentMethod, 0, len(grid))
	for _, m := range grid {
		if managed[m.ID] {
			if m.ID == preferred {
				view.First = true
			}
			continue
		}
		if m.ID == "card" {
			view.LegacyCard = true
		}
		kept = append(kept, m)
	}
	extGone := hadExternal && managed[data.PaymentMethodCardExternal]
	if len(kept) == len(grid) && !extGone { // no grid method is managed (e.g. only a voucher grid): nothing to replace
		view.Show = false
		return grid, view
	}
	if len(kept) == 0 {
		view.First = true
	}
	return kept, view
}

// providerCardsExpected: a plugin fills the payments.providers slot and is not
// one still waiting for the manager's permission (it would draw nothing, and
// the heading would stand over an empty space under the Allow card).
func providerCardsExpected(ctx context.Context, d *common.Deps, allow connectAllowView) bool {
	waiting := map[string]bool{}
	for _, a := range allow.Asks {
		waiting[a.PluginID] = true
	}
	for _, e := range contentSlotEntries(ctx, d, plugins.ProvidersSlot) {
		if !waiting[e.PluginID] {
			return true
		}
	}
	return false
}

// relayCustodyEntry: the payment entry's provider keeps its credential in the
// cloud (config connect.custody "relay"), so its machine is paired from the
// plugin's own card, never added by a typed id.
func relayCustodyEntry(configJSON string) bool {
	var c struct {
		Connect *entryConnect `json:"connect"`
	}
	return configJSON != "" && json.Unmarshal([]byte(configJSON), &c) == nil && c.Connect != nil && c.Connect.Custody == "relay"
}

// foundView turns a Find readers result into the picker rows.
func foundView(ctx context.Context, d *common.Deps, res readerFind, replace bool) *readerFindView {
	fv := &readerFindView{Ran: res.Ran, Err: res.Answer.Error, Replace: replace, MethodKey: res.MethodKey}
	have := map[string]bool{}
	if rows, err := data.NewCardReaderRepo(d.Db).ListActiveByMethod(ctx, res.MethodKey); err == nil {
		for _, c := range rows {
			have[c.ReaderRef] = true
		}
	}
	for _, r := range res.Answer.Readers {
		fv.Rows = append(fv.Rows, foundReaderRow{ID: r.ID, Label: r.Label, DeviceType: r.DeviceType, Status: r.Status,
			Mode: readerModeOf(r), Online: r.Online(), Offline: r.Offline(), Already: have[r.ID]})
	}
	if res.Added != nil && res.AddedNew {
		fv.AutoAdded = res.Added.Name
	}
	return fv
}

// readersMethod is the payment method a Find readers action talks to: the
// requested one when its plugin has the readers hook, else the one card
// reader method that has it ("" when none, or several and none was asked
// for). A Tap to Pay entry (config "tap": true, the signed and
// install-validated phone capability) is the phone itself, not a card
// reader: it is picked only when asked for or when it is the only entry with
// the hook, so a plugin answering the hook for both its card reader entry and
// its tap entry is not ambiguous.
func readersMethod(ctx context.Context, d *common.Deps, want string) string {
	plug := data.NewPluginRepo(d.Db)
	entries, err := plug.ListPaymentEntries(ctx)
	if err != nil {
		return ""
	}
	want = strings.ToLower(strings.TrimSpace(want))
	const several = "\x00" // ambiguous unless asked for
	pick := func(found *string, key string) {
		if *found != "" && *found != key {
			*found = several
		} else {
			*found = key
		}
	}
	reader, tap := "", ""
	for _, e := range entries {
		if ok, err := plug.HasActiveHook(ctx, e.PluginID, readersHook(e.EntryKey)); err != nil || !ok {
			continue
		}
		if want != "" && e.EntryKey == want {
			return want
		}
		if plugins.IsTapEntryConfig(e.ConfigJSON) {
			pick(&tap, e.EntryKey)
		} else {
			pick(&reader, e.EntryKey)
		}
	}
	found := reader
	if found == "" {
		found = tap
	}
	if want != "" || found == several {
		return ""
	}
	return found
}

// cardResultMinutes is the most minutes a card result can take after Pay or
// Cancel: data.CardWait (the shop's minutes plus the closing margin), rounded
// up (ut-docs#8548).
func cardResultMinutes(ctx context.Context, d *common.Deps) int {
	raw := ""
	if d != nil && d.Settings != nil {
		raw, _, _ = d.Settings.Get(ctx, data.CardWaitMinutesKey)
	}
	return int(math.Ceil(data.CardWait(raw).Minutes()))
}
