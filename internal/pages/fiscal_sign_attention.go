package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7021 (ADR-0044 D1 amendment): "Signed, no sale". A sale or refund the
// fiscal signer was asked to sign, whose CompleteSale then failed (or a restart
// interrupted), is listed for a manager on Settings -> Payments. The manager
// writes it down and marks it handled (refund permission + fresh manager PIN,
// audited). Marking it handled sends nothing to the signer and never signs,
// voids or re-records anything (ADR-0056); it only closes the list entry and
// the Problems item. Never blocks checkout.

// fiscalSignAttentionAction is the permission the list and the action need
// (a literal, so the permission page guard can see it): the same one the
// payment attention list uses.
const fiscalSignAttentionAction = "refund"

const (
	fiscalSignAttentionTarget = "#fiscal-sign-attention"
	fiscalSignAttentionMsg    = "#fiscal-sign-attention-msg"
	fiscalSignAttentionIDMax  = 200
)

// fiscalSignRow is one listed entry, ready for fiscal_sign_attention.html.
type fiscalSignRow struct {
	SaleID, Amount, TypeKey, ExplainKey string
	At                                  time.Time
	TxNumber, SigCounter                int64
}

// fiscalSignCardView is the data of fiscal_sign_attention.html.
type fiscalSignCardView struct {
	Rows      []fiscalSignRow
	ShowList  bool
	Flash     string
	FlashWarn bool
}

func fiscalSignExplainKey(e data.FiscalSignEntry) string {
	switch {
	case e.Reason == data.FiscalSignReasonRestart:
		return "pay.signedns.explain.restart"
	case e.Outcome == "approved":
		return "pay.signedns.explain.signed"
	}
	return "pay.signedns.explain.maybe"
}

func fiscalSignRows(entries []data.FiscalSignEntry, locale string) []fiscalSignRow {
	rows := make([]fiscalSignRow, 0, len(entries))
	for _, e := range entries {
		var ev fiscalTSEEvidence
		if e.EvidenceJSON != "" {
			_ = json.Unmarshal([]byte(e.EvidenceJSON), &ev) // best effort: the row still lists
		}
		typeKey := "pay.signedns.type.sale"
		if e.SaleType == "return" {
			typeKey = "pay.signedns.type.return"
		}
		rows = append(rows, fiscalSignRow{
			SaleID: e.SaleID, TypeKey: typeKey, ExplainKey: fiscalSignExplainKey(e), At: e.AskedAt,
			Amount:   httpx.FormatMoneyInDisplay(money.FromMinor(e.AmountMinor).Minor(), strings.ToUpper(e.Currency), locale),
			TxNumber: ev.TransactionNumber, SigCounter: ev.SignatureCounter,
		})
	}
	return rows
}

func writeFiscalSignCard(w http.ResponseWriter, r *http.Request, d *common.Deps, status int, flash string, warn, showList bool) {
	locale := httpx.ResolveLocale(w, r)
	view := fiscalSignCardView{Flash: flash, FlashWarn: warn, ShowList: showList}
	if showList {
		entries, err := data.NewFiscalSignJournalRepo(d.Db).ListOpen(r.Context(), attentionListMax)
		if err != nil {
			logging.L().Errorf("fiscal sign attention list: %v", err)
			view.Flash, view.FlashWarn = httpx.T(locale, "common.error.server"), true
		} else {
			view.Rows = fiscalSignRows(entries, locale)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("HX-Retarget", fiscalSignAttentionTarget)
	w.Header().Set("HX-Reswap", "innerHTML")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	httpx.RenderPartial("ui/partials/fiscal_sign_attention.html", view)(w, r)
}

func registerFiscalSignAttention(mux *http.ServeMux, d *common.Deps) {
	// GET /ui/settings/fiscal-sign-attention: lazy-loaded card on Settings ->
	// Payments. Empty and silent for anyone without the refund permission and
	// when nothing is listed, so most tills never see it.
	mux.HandleFunc("GET /ui/settings/fiscal-sign-attention", func(w http.ResponseWriter, r *http.Request) {
		if !tapSignedIn(w, r) {
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !canPerform(d, r, fiscalSignAttentionAction) {
			return
		}
		entries, err := data.NewFiscalSignJournalRepo(d.Db).ListOpen(r.Context(), attentionListMax)
		if err != nil {
			logging.L().Errorf("fiscal sign attention list: %v", err)
			return
		}
		if len(entries) == 0 {
			return
		}
		locale := httpx.ResolveLocale(w, r)
		httpx.RenderPartial("ui/partials/fiscal_sign_attention.html", fiscalSignCardView{ShowList: true, Rows: fiscalSignRows(entries, locale)})(w, r)
	})

	// POST /api/fiscal/sign-journal/handled: close one entry. Permission, then
	// a fresh manager PIN (the PIN dialog names the sale), then one audit row.
	mux.HandleFunc("POST /api/fiscal/sign-journal/handled", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		fail := func(status int, key string) {
			writeFiscalSignCard(w, r, d, status, httpx.T(locale, key), true, status != http.StatusForbidden)
		}
		if !canPerform(d, r, fiscalSignAttentionAction) {
			fail(http.StatusForbidden, "pay.attention.forbidden")
			return
		}
		if err := r.ParseForm(); err != nil {
			fail(http.StatusBadRequest, "common.error.server")
			return
		}
		id := r.Form.Get("sale_id")
		note := strings.TrimSpace(r.Form.Get("note"))
		if id == "" || len(id) > fiscalSignAttentionIDMax || !validLegNote(note) {
			fail(http.StatusBadRequest, "pay.attention.gone")
			return
		}
		repo := data.NewFiscalSignJournalRepo(d.Db)
		cur, found, err := repo.Get(r.Context(), id)
		switch {
		case err != nil:
			logging.L().Errorf("fiscal sign attention %s: %v", id, err)
			fail(http.StatusInternalServerError, "common.error.server")
			return
		case !found || (cur.State != data.FiscalSignSignedNoSale && cur.State != data.FiscalSignWarned):
			fail(http.StatusNotFound, "pay.attention.gone")
			return
		}
		elev := checkStepUp(d, r, fiscalSignAttentionAction, strings.TrimSpace(r.Form.Get("override_pin")))
		if elev.Outcome != elevated {
			amount := httpx.FormatMoneyInDisplay(money.FromMinor(cur.AmountMinor).Minor(), strings.ToUpper(cur.Currency), locale)
			summary := fmt.Sprintf(httpx.T(locale, "pay.signedns.summary"), amount, id)
			renderElevationPrompt(w, r, "/api/fiscal/sign-journal/handled", fiscalSignAttentionMsg, summary,
				[]elevationHiddenField{{Name: "sale_id", Value: id}, {Name: "note", Value: note}}, elev)
			return
		}
		ctx := context.WithoutCancel(r.Context())
		closed, err := repo.MarkHandled(ctx, id)
		if err != nil {
			logging.L().Errorf("fiscal sign attention %s: %v", id, err)
			fail(http.StatusInternalServerError, "common.error.server")
			return
		}
		if !closed {
			fail(http.StatusConflict, "pay.attention.gone")
			return
		}
		logging.ResolveProblems(fiscalSignedNoSaleProblemPrefix + id)
		p := map[string]any{
			"prior_state": cur.State, "sale_type": cur.SaleType, "amount_minor": cur.AmountMinor, "currency": cur.Currency,
			"outcome": cur.Outcome, "manager_id": elev.ApproverID, "reason_text": httpx.T("en", "pay.signedns.audit"),
		}
		if note != "" {
			p["note"] = note
		}
		settingsAudit(r.WithContext(ctx), data.NewPOSRepo(d.Db), elev, "sale", id, "fiscal_signed_no_sale_handled", p)
		writeFiscalSignCard(w, r, d, http.StatusOK, httpx.T(locale, "pay.signedns.resolved"), false, true)
	})
}
