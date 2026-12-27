package pages

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/unsignedsales"
)

// Settings > Fiscal > Unsigned sales (owner decision 2026-12-11).
//
// A manager page that lists the sales that completed UNSIGNED because the
// signer was unreachable or switched off, downloads them as CSV or JSON, and
// (behind UNSIGNED_SALES_SEND_ENABLED, default off) sends the same list to a
// destination the shop sets. It never signs a sale afterwards and never
// changes a stored sale (ADR-0056). The recipient and format of any send are
// not agreed with anyone yet: with no destination set, nothing is ever sent.

const (
	// Per-till settings (data.PerTillSettingPrefixes "fiscal.unsigned_send.").
	keyUnsignedSendMode          = "fiscal.unsigned_send.mode"
	keyUnsignedSendDestination   = "fiscal.unsigned_send.destination"
	keyUnsignedSendConfirmedHost = "fiscal.unsigned_send.confirmed_host"
	// keyUnsignedSendConfirmToken holds "<token>|<host>|<expiry unix>" issued by
	// the confirm step for that exact destination host; one use.
	keyUnsignedSendConfirmToken = "fiscal.unsigned_send.confirm_token"
	unsignedConfirmTTL          = 10 * time.Minute

	unsignedPageSize = 50
	unsignedDateFmt  = "2006-01-02"

	// unsignedExportPageSize is the DB page the export streams in.
	unsignedExportPageSize = data.UnsignedSalesMaxPage
)

// unsignedSendEnabled is the feature switch for the whole send part.
func unsignedSendEnabled(d *common.Deps) bool {
	return d != nil && d.Cfg != nil && d.Cfg.UnsignedSalesSend
}

// unsignedSinkFactory builds the sink for a destination (test seam).
var unsignedSinkFactory = func(d *common.Deps, dest string) (unsignedsales.UnsignedSalesSink, error) {
	return unsignedsales.NewHTTPSink(dest, d != nil && d.Cfg != nil && d.Cfg.DevMode)
}

var unsignedSenders sync.Map // *common.Deps -> *unsignedsales.Sender

// unsignedSenderFor returns the one sender of this till.
func unsignedSenderFor(d *common.Deps) *unsignedsales.Sender {
	if s, ok := unsignedSenders.Load(d); ok {
		return s.(*unsignedsales.Sender)
	}
	s := &unsignedsales.Sender{
		Repo:    data.NewPOSRepo(d.Db),
		Enabled: func() bool { return unsignedSendEnabled(d) },
		Load: func(ctx context.Context) (unsignedsales.Setup, error) {
			return unsignedsales.Setup{Mode: sdGet(ctx, d, keyUnsignedSendMode), Destination: sdGet(ctx, d, keyUnsignedSendDestination)}, nil
		},
		NewSink: func(dest string) (unsignedsales.UnsignedSalesSink, error) { return unsignedSinkFactory(d, dest) },
	}
	got, _ := unsignedSenders.LoadOrStore(d, s)
	return got.(*unsignedsales.Sender)
}

// StartUnsignedSalesSender runs the background send tick. It starts nothing
// while the feature switch is off; it never runs inside a sale.
func StartUnsignedSalesSender(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	if !unsignedSendEnabled(d) || d.Db == nil || d.Settings == nil {
		return
	}
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.unsignedSalesSender")
		defer wg.Done()
		unsignedSenderFor(d).Loop(ctx, unsignedsales.TickEvery)
	}()
}

// --- outage log hooks (called by the breaker and the owner switch) ----------

const (
	signingOutageReasonBreaker = "breaker"
	signingOutageReasonSwitch  = "switch"

	// Country-neutral causes written by the declare path (ut-docs#8211).
	signingOutageReasonOffline     = "offline"
	signingOutageReasonUnreachable = "signer_unreachable"
	signingOutageReasonSignerError = "signer_error"
	signingOutageReasonNoSigner    = "no_signer"
)

// signingOutageReasonFor maps a sign result to the outage cause it stands for,
// or "" when it is not an outage (approved, no signer, cannot-sign).
func signingOutageReasonFor(res fiscalSignResult) string {
	switch res.Outcome {
	case fiscalSignFailedBackend:
		return signingOutageReasonUnreachable
	case fiscalSignFailedEntry:
		return signingOutageReasonSignerError
	case fiscalSignSkippedOffline:
		if res.OutageReason != "" {
			return res.OutageReason
		}
		return signingOutageReasonOffline
	case fiscalSignNoSigner, fiscalSignNoOpinion:
		return res.OutageReason // set by unsignedGap for a live shop only
	}
	return ""
}

// unsignedGap reports whether the completed sale must be declared as not
// signed. In a market with a signing duty that includes a sale nobody signed:
// no add-on is active, or the active one has no opinion (ut-docs#8922). It is
// an outage only while the shop takes real sales.
func unsignedGap(ctx context.Context, d *common.Deps, res fiscalSignResult) (fiscalSignResult, bool) {
	if res.Outcome.isFailure() || res.Outcome == fiscalSignSkippedOffline {
		return res, true
	}
	if (res.Outcome != fiscalSignNoSigner && res.Outcome != fiscalSignNoOpinion) || !signingProviderMarket(d) {
		return res, false
	}
	if res.Reason == "" {
		res.Reason = "no signing add-on signed this sale"
	}
	// A failed read counts as real sales: the outage record is the safe side.
	if v, _, err := fiscalSettingsReader(d).Get(ctx, fiscal.KeySystemOfRecord); err != nil || formFlagTruthy(v) {
		res.OutageReason = signingOutageReasonNoSigner
	}
	return res, true
}

// closeSigningOutageOnApproval ends the open outage once a signature is
// approved. One cheap read on a tiny table per approved sale; it writes only
// when one is open. Best-effort, logged.
func closeSigningOutageOnApproval(ctx context.Context, d *common.Deps) {
	if d == nil || d.Db == nil {
		return
	}
	// The signer has already signed: a client that hangs up now must not keep
	// the outage open (the sale itself is recorded detached, ADR-0044 D1).
	ctx = context.WithoutCancel(ctx)
	open, err := data.NewPOSRepo(d.Db).HasOpenSigningOutage(ctx)
	if err != nil {
		logging.L().Warnf("fiscal signing: check open outage: %v", err)
		return
	}
	if open {
		recordSigningOutageClose(d)
	}
}

// signingOutageView is one outage-log row as the page shows it.
type signingOutageView struct {
	data.SigningOutage
	ReasonKey   string
	HasDuration bool
	Hours       int64
	Minutes     int64
}

func signingOutageViews(in []data.SigningOutage) []signingOutageView {
	out := make([]signingOutageView, 0, len(in))
	for _, o := range in {
		v := signingOutageView{SigningOutage: o, ReasonKey: signingOutageReasonKey(o.Reason)}
		if s, ok := o.DurationSeconds(); ok {
			v.HasDuration = true
			v.Hours = s / 3600
			v.Minutes = s % 3600 / 60
		}
		out = append(out, v)
	}
	return out
}

// signingOutageReasonKey names the label of a stored cause; an unknown or
// legacy code gets the generic label, never the raw code.
func signingOutageReasonKey(code string) string {
	switch code {
	case signingOutageReasonSwitch:
		return "settings.fiscal_unsigned.outage.reason_switch"
	case signingOutageReasonBreaker:
		return "settings.fiscal_unsigned.outage.reason_breaker"
	case signingOutageReasonOffline:
		return "settings.fiscal_unsigned.outage.reason_offline"
	case signingOutageReasonUnreachable:
		return "settings.fiscal_unsigned.outage.reason_signer_unreachable"
	case signingOutageReasonSignerError:
		return "settings.fiscal_unsigned.outage.reason_signer_error"
	case signingOutageReasonNoSigner:
		return "settings.fiscal_unsigned.outage.reason_no_signer"
	}
	return "settings.fiscal_unsigned.outage.reason_unknown"
}

func recordSigningOutageOpen(d *common.Deps, reason string) {
	if d == nil || d.Db == nil {
		return
	}
	if _, _, err := data.NewPOSRepo(d.Db).OpenSigningOutage(context.Background(), reason, time.Now()); err != nil {
		logging.L().Warnf("fiscal signing: record outage start: %v", err)
	}
}

// recordSigningOutageClose ends the open outage unless the owner's switch is
// still off (that keeps the outage going).
func recordSigningOutageClose(d *common.Deps) {
	if d == nil || d.Db == nil {
		return
	}
	ctx := context.Background()
	if d.Settings != nil && sdGet(ctx, d, fiscalSigningSwitchKey) == fiscalSigningSwitchOff {
		return
	}
	if _, err := data.NewPOSRepo(d.Db).CloseSigningOutages(ctx, time.Now()); err != nil {
		logging.L().Warnf("fiscal signing: record outage end: %v", err)
	}
}

// --- page --------------------------------------------------------------------

func encodeUnsignedCursor(soldAt, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(soldAt + "|" + id))
}

func decodeUnsignedCursor(c string) (soldAt, id string) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return "", ""
	}
	parts := strings.SplitN(string(b), "|", 2)
	if len(parts) != 2 {
		return "", ""
	}
	return parts[0], parts[1]
}

// parseUnsignedDates validates the optional from/to dates.
func parseUnsignedDates(r *http.Request) (from, to string, ok bool) {
	from, to = strings.TrimSpace(r.URL.Query().Get("from")), strings.TrimSpace(r.URL.Query().Get("to"))
	for _, v := range []string{from, to} {
		if v == "" {
			continue
		}
		if _, err := time.Parse(unsignedDateFmt, v); err != nil {
			return "", "", false
		}
	}
	return from, to, true
}

func unsignedHostOf(dest string) string {
	if dest == "" {
		return ""
	}
	h, err := unsignedsales.ValidateDestination(dest, true)
	if err != nil {
		return ""
	}
	return h
}

// unsignedPageData builds the template data; pending is the confirm step.
func unsignedPageData(d *common.Deps, r *http.Request, msgKey string, pending map[string]string) (map[string]any, error) {
	ctx := r.Context()
	from, to, _ := parseUnsignedDates(r)
	repo := data.NewPOSRepo(d.Db)
	afterAt, afterID := decodeUnsignedCursor(r.URL.Query().Get("after"))
	rows, err := repo.ListUnsignedSales(ctx, data.UnsignedSalesFilter{From: from, To: to, AfterSoldAt: afterAt, AfterSaleID: afterID, Limit: unsignedPageSize + 1})
	if err != nil {
		return nil, err
	}
	next := ""
	if len(rows) > unsignedPageSize {
		rows = rows[:unsignedPageSize]
		last := rows[len(rows)-1]
		next = encodeUnsignedCursor(last.SoldAt, last.SaleID)
	}
	total, err := repo.CountUnsignedSales(ctx, from, to)
	if err != nil {
		return nil, err
	}
	afterwards, err := repo.CountSignedAfterwards(ctx, from, to)
	if err != nil {
		return nil, err
	}
	outages, err := repo.ListSigningOutages(ctx, 20)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"title":      httpx.T(httpx.RequestLocale(r), "settings.fiscal_unsigned.title"),
		"theme":      d.ResolvedTheme(r),
		"menuItems":  d.MenuSnapshot(),
		"rows":       rows,
		"total":      total,
		"afterwards": afterwards,
		"from":       from,
		"to":         to,
		"next":       next,
		"outages":    signingOutageViews(outages),
		"msgKey":     msgKey,
		"sendOn":     unsignedSendEnabled(d),
		"pending":    pending,
	}
	if unsignedSendEnabled(d) {
		mode := sdGet(ctx, d, keyUnsignedSendMode)
		if mode == "" {
			mode = unsignedsales.ModeOff
		}
		dest := sdGet(ctx, d, keyUnsignedSendDestination)
		stats, err := repo.UnsignedSendStats(ctx, unsignedsales.MaxAttempts)
		if err != nil {
			return nil, err
		}
		out["mode"] = mode
		out["hasDestination"] = dest != ""
		out["destinationHost"] = unsignedHostOf(dest)
		out["stats"] = stats
	}
	return out, nil
}

func registerFiscalUnsignedSales(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewPOSRepo(d.Db)

	mux.HandleFunc("GET /ui/fiscal/unsigned-sales", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		if _, _, ok := parseUnsignedDates(r); !ok {
			httpx.RenderError(w, r, http.StatusBadRequest, "settings.fiscal_unsigned.error.date", nil)
			return
		}
		pd, err := unsignedPageData(d, r, httpx.QueryMsgKey(r), nil)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		}
		renderUnsignedPage(w, r, d, pd)
	})

	mux.HandleFunc("GET /api/fiscal/unsigned-sales/export", func(w http.ResponseWriter, r *http.Request) {
		// The download changes state (exported_at), so a cross-site request is refused.
		if !sameOriginRequest(r) {
			common.LocalizedError(w, r, http.StatusForbidden, "settings.fiscal_unsigned.error.cross_origin")
			return
		}
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		from, to, ok := parseUnsignedDates(r)
		format := r.URL.Query().Get("format")
		if !ok || (format != "csv" && format != "json" && format != "outages") {
			common.LocalizedError(w, r, http.StatusBadRequest, "settings.fiscal_unsigned.error.date")
			return
		}
		ctx := r.Context()
		now := time.Now().UTC()
		name := "unsigned-sales-" + now.Format("20060102-150405")
		ext := format
		if format == "outages" {
			name, ext = "signing-outages-"+now.Format("20060102-150405"), "csv"
		}
		if ext == "csv" {
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		} else {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.`+ext+`"`)
		w.Header().Set("X-Content-Type-Options", "nosniff")

		count, err := streamUnsignedExport(ctx, repo, w, format, from, to, now)
		if err != nil {
			// Headers are already sent: stop the stream; the audit row says what was written.
			logging.L().Warnf("unsigned sales export: %v", err)
		}
		u, _ := auth.FromContext(ctx)
		if aerr := repo.InsertAudit(ctx, nil, u.ID, "fiscal_export", name, "unsigned_sales_export",
			map[string]any{"format": format, "from": from, "to": to, "count": count, "complete": err == nil},
			now.Format(time.RFC3339), ""); aerr != nil {
			logging.L().Warnf("unsigned sales export: audit: %v", aerr)
		}
	})

	if !unsignedSendEnabled(d) {
		return
	}

	// Every state-changing POST of the feature is same-origin only (a cross-site
	// form post must not switch sending on, SameSite=Lax does not stop a
	// same-site other-origin page, nor UT_AUTH=off).
	sameOrigin := func(w http.ResponseWriter, r *http.Request) bool {
		if sameOriginRequest(r) {
			return true
		}
		httpx.RenderError(w, r, http.StatusForbidden, "settings.fiscal_unsigned.error.cross_origin", nil)
		return false
	}
	// inlineError re-renders the page with the error beside the form and the
	// manager's input kept (reviewer finding 13).
	inlineError := func(w http.ResponseWriter, r *http.Request, errKey, mode, dest string) {
		pd, err := unsignedPageData(d, r, "", nil)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		}
		pd["formError"], pd["formMode"], pd["formDest"] = errKey, mode, dest
		w.WriteHeader(http.StatusBadRequest)
		renderUnsignedPage(w, r, d, pd)
	}

	mux.HandleFunc("POST /api/fiscal/unsigned-sales/send-settings", func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(w, r) {
			return
		}
		if !canPerform(d, r, "settings") {
			httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
			return
		}
		ctx := r.Context()
		dev := d.Cfg != nil && d.Cfg.DevMode
		mode := strings.TrimSpace(r.FormValue("mode"))
		dest := strings.TrimSpace(r.FormValue("destination"))
		clear := r.FormValue("clear_destination") != ""
		if mode != unsignedsales.ModeOff && mode != unsignedsales.ModeManual && mode != unsignedsales.ModeAuto {
			inlineError(w, r, "settings.fiscal_unsigned.error.mode", sdGet(ctx, d, keyUnsignedSendMode), dest)
			return
		}
		if clear {
			// An explicit clear drops the destination and the host that was confirmed for it.
			if err := sdSet(ctx, d, map[string]string{keyUnsignedSendMode: mode, keyUnsignedSendDestination: "", keyUnsignedSendConfirmedHost: "", keyUnsignedSendConfirmToken: ""}); err != nil {
				httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
				return
			}
			unsignedAudit(ctx, d, r, "unsigned_send_settings", map[string]any{"mode": mode, "host": "", "cleared": true})
			http.Redirect(w, r, "/ui/fiscal/unsigned-sales?msg=settings.fiscal_unsigned.cleared", http.StatusSeeOther)
			return
		}
		if dest == "" {
			// Left empty: the stored destination stays (it is never shown back).
			dest = sdGet(ctx, d, keyUnsignedSendDestination)
		}
		host := ""
		if dest != "" {
			h, err := unsignedsales.ValidateDestination(dest, dev)
			if err != nil {
				inlineError(w, r, "settings.fiscal_unsigned.error.destination", mode, strings.TrimSpace(r.FormValue("destination")))
				return
			}
			host = h
		}
		prevMode := sdGet(ctx, d, keyUnsignedSendMode)
		enabling := mode != unsignedsales.ModeOff && host != "" &&
			(prevMode == "" || prevMode == unsignedsales.ModeOff || sdGet(ctx, d, keyUnsignedSendConfirmedHost) != host)
		if enabling {
			if !consumeUnsignedConfirmToken(ctx, d, r.FormValue("confirm_token"), host) {
				// Step 1 (or a missing/expired/foreign token): show the host and
				// issue a token bound to exactly this host. Nothing is saved.
				tok, err := issueUnsignedConfirmToken(ctx, d, host)
				if err != nil {
					httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
					return
				}
				pd, err := unsignedPageData(d, r, "", map[string]string{"mode": mode, "destination": dest, "host": host, "token": tok})
				if err != nil {
					httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
					return
				}
				renderUnsignedPage(w, r, d, pd)
				return
			}
		}
		kv := map[string]string{keyUnsignedSendMode: mode, keyUnsignedSendDestination: dest}
		if host != "" && mode != unsignedsales.ModeOff {
			kv[keyUnsignedSendConfirmedHost] = host
		}
		if err := sdSet(ctx, d, kv); err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		}
		// The audit row names the mode and the host only, never the full URL.
		unsignedAudit(ctx, d, r, "unsigned_send_settings", map[string]any{"mode": mode, "host": host})
		http.Redirect(w, r, "/ui/fiscal/unsigned-sales?msg=settings.fiscal_unsigned.saved", http.StatusSeeOther)
	})

	mux.HandleFunc("POST /api/fiscal/unsigned-sales/send-now", func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(w, r) {
			return
		}
		if !canPerform(d, r, "settings") {
			httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
			return
		}
		res, err := unsignedSenderFor(d).Run(r.Context(), true)
		msg := "settings.fiscal_unsigned.sent_ok"
		switch {
		case err != nil:
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		case res.Skipped == "no_destination":
			msg = "settings.fiscal_unsigned.no_destination"
		case res.Skipped != "":
			msg = "settings.fiscal_unsigned.send_off"
		case res.Failed:
			msg = "settings.fiscal_unsigned.sent_failed"
		}
		unsignedAudit(r.Context(), d, r, "unsigned_send_now", map[string]any{"sent": res.Sent, "batches": res.Batches, "failed": res.Failed, "code": res.ErrCode})
		http.Redirect(w, r, "/ui/fiscal/unsigned-sales?msg="+msg, http.StatusSeeOther)
	})
}

func renderUnsignedPage(w http.ResponseWriter, r *http.Request, d *common.Deps, pd map[string]any) {
	if httpx.IsFragmentSwap(w, r) {
		httpx.RenderContentFragment("ui/pages/fiscal_unsigned_sales.html", pd)(w, r)
		writeAdminTreeOOB(w, r, httpx.FuncsFor(httpx.RequestLocale(r)), "/ui/fiscal/unsigned-sales", adminTreeGroups(d, r))
		return
	}
	httpx.Render("ui/pages/fiscal_unsigned_sales.html", pd)(w, r)
}

// streamUnsignedExport writes the whole range page by page (never more than one
// page in memory) and marks each written page exported. Returns rows written.
func streamUnsignedExport(ctx context.Context, repo *data.POSRepo, w http.ResponseWriter, format, from, to string, now time.Time) (int, error) {
	if format == "outages" {
		outages, err := repo.SigningOutagesInDays(ctx, from, to, true)
		if err != nil {
			return 0, err
		}
		return len(outages), unsignedsales.WriteOutagesCSV(w, outages)
	}
	flusher, _ := w.(http.Flusher)
	count := 0
	var afterAt, afterID string
	wroteAny := false
	var cw *csv.Writer
	if format == "csv" {
		var err error
		if cw, err = unsignedsales.WriteCSVHeader(w); err != nil {
			return 0, err
		}
	} else {
		ver, _ := json.Marshal(unsignedsales.ExportVersion)
		gen, _ := json.Marshal(now.Format(time.RFC3339))
		if _, err := w.Write([]byte(`{"version":` + string(ver) + `,"generated_at":` + string(gen) + `,"sales":[`)); err != nil {
			return 0, err
		}
	}
	for {
		rows, err := repo.ListUnsignedSales(ctx, data.UnsignedSalesFilter{From: from, To: to, AfterSoldAt: afterAt, AfterSaleID: afterID, Limit: unsignedExportPageSize})
		if err != nil {
			return count, err
		}
		if len(rows) == 0 {
			break
		}
		if cw != nil {
			if err := unsignedsales.WriteCSVRows(cw, rows); err != nil {
				return count, err
			}
		} else {
			for i, row := range rows {
				b, _ := json.Marshal(unsignedsales.ToSale(row))
				if count+i > 0 {
					b = append([]byte(","), b...)
				}
				if _, err := w.Write(b); err != nil {
					return count, err
				}
			}
		}
		count += len(rows)
		if flusher != nil {
			flusher.Flush()
		}
		last := rows[len(rows)-1]
		afterAt, afterID = last.SoldAt, last.SaleID
		wroteAny = true
		if len(rows) < unsignedExportPageSize {
			break
		}
	}
	if cw == nil {
		outages, err := repo.SigningOutagesInDays(ctx, from, to, true)
		if err != nil {
			return count, err
		}
		b, err := json.Marshal(outages)
		if err != nil {
			return count, err
		}
		if _, err := w.Write([]byte(`],"signing_outages":` + string(b) + "}")); err != nil {
			return count, err
		}
	}
	// exported_at is stamped only now, after the whole stream was written
	// without error: it means "first included in a download that completed".
	if wroteAny {
		if err := repo.MarkUnsignedSalesExportedUpTo(ctx, from, to, afterAt, afterID, now); err != nil {
			return count, err
		}
	}
	return count, nil
}

func unsignedAudit(ctx context.Context, d *common.Deps, r *http.Request, action string, payload map[string]any) {
	u, _ := auth.FromContext(ctx)
	if err := data.NewPOSRepo(d.Db).InsertAudit(ctx, nil, u.ID, "fiscal_export", "unsigned_send", action, payload, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
		logging.L().Warnf("unsigned sales %s: audit: %v", action, err)
	}
}

// issueUnsignedConfirmToken makes a one-use, 10-minute token bound to host.
var unsignedConfirmMu sync.Mutex

func issueUnsignedConfirmToken(ctx context.Context, d *common.Deps, host string) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	unsignedConfirmMu.Lock()
	defer unsignedConfirmMu.Unlock()
	tok := hex.EncodeToString(raw[:])
	exp := strconv.FormatInt(time.Now().Add(unsignedConfirmTTL).Unix(), 10)
	return tok, sdSet(ctx, d, map[string]string{keyUnsignedSendConfirmToken: tok + "|" + host + "|" + exp})
}

// consumeUnsignedConfirmToken accepts the token only for the exact host it was
// issued for, only once and only before it expires.
func consumeUnsignedConfirmToken(ctx context.Context, d *common.Deps, token, host string) bool {
	// Check and burn under one lock: this process is the only writer of the key,
	// so two posts with the same token cannot both pass.
	unsignedConfirmMu.Lock()
	defer unsignedConfirmMu.Unlock()
	stored := sdGet(ctx, d, keyUnsignedSendConfirmToken)
	parts := strings.Split(stored, "|")
	if token == "" || len(parts) != 3 {
		return false
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	ok := err == nil && time.Now().Unix() <= exp &&
		subtle.ConstantTimeCompare([]byte(parts[0]), []byte(token)) == 1 && parts[1] == host
	if ok {
		_ = sdSet(ctx, d, map[string]string{keyUnsignedSendConfirmToken: ""})
	}
	return ok
}

// closeStaleSigningOutageAtBoot ends an outage a restart left open: a new
// process starts with a closed breaker, so unless the owner's switch is off,
// signing is not skipped any more.
func closeStaleSigningOutageAtBoot(d *common.Deps) { recordSigningOutageClose(d) }
