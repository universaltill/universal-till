package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// tips.suggest.ask (ut-docs#7108, ADR-0149 §6): the payout form asks the
// plugins the operator granted payout:suggest for per-person amounts for a
// date range. The answer only SUGGESTS: core keeps rows whose user_id is a
// real till user and whose amount is positive, shows them, and the manager
// confirms or edits each one through the existing record-a-payout form. The
// plugin never writes worker_allocations (ADR-0063; the logbook is
// attribution, not the legal tip record).
const (
	tipsSuggestEvent      = "tips.suggest.ask"
	tipsSuggestPermission = "payout:suggest"
	tipsSuggestTimeout    = 5 * time.Second
	// maxTipsSuggestRows bounds what one answer can put on screen.
	maxTipsSuggestRows = 200
	// maxTipsSuggestLabelRunes caps an unmapped label (plugin text on a
	// manager's screen) after control/format characters are stripped.
	maxTipsSuggestLabelRunes = 80
	// maxTipsSuggestAmountMinor is the sanity ceiling for one suggested
	// amount (the same 1,000,000.00 ceiling as pos.MaxVoucherIssueAmount):
	// anything above it is a plugin bug, never a prefill.
	maxTipsSuggestAmountMinor = 100_000_000
)

type tipsSuggestPayload struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type tipsSuggestAnswer struct {
	Suggestions []struct {
		UserID      string `json:"user_id"`
		AmountMinor int64  `json:"amount_minor"`
	} `json:"suggestions"`
	Unmapped []struct {
		Label       string `json:"label"`
		AmountMinor int64  `json:"amount_minor"`
	} `json:"unmapped"`
}

type tipsSuggestRow struct {
	CashierID   string
	Name        string
	AmountMinor int64
	Plain       string // the amount as the form's text field reads it
}

type tipsUnmappedRow struct {
	Label       string
	AmountMinor int64
	Plain       string
}

// registerTipsSuggestAPI mounts GET /api/reports/tips-suggestions behind the
// same `worker_allocation` permission as the payout write.
func registerTipsSuggestAPI(mux *http.ServeMux, d *common.Deps) {
	authRepo := data.NewAuthRepo(d.Db)
	registerTipsPayeeManageAPI(mux, d) // ut-docs#7306: Remove payee, Correct name
	// POST /api/reports/tips-payees (ut-docs#7247, ADR-0063 amendment 1):
	// the manager's "create payee" confirmation for a staff member with no
	// till login. Only core creates the user; it is inactive, PIN-less and
	// holds no permission. A repeated label returns the same row.
	mux.HandleFunc("POST /api/reports/tips-payees", func(w http.ResponseWriter, r *http.Request) {
		// Identity write: same-origin only (SameSite=Lax does not stop a
		// same-site other-origin page, nor UT_AUTH=off).
		if !sameOriginRequest(r) {
			common.LocalizedError(w, r, http.StatusForbidden, "reports.tips.payee_cross_origin")
			return
		}
		if !canPerform(d, r, "worker_allocation") {
			common.LocalizedError(w, r, http.StatusForbidden, "reports.tips.payee_forbidden")
			return
		}
		label := tipsSuggestLabel(r.FormValue("label"))
		if label == "" {
			common.LocalizedError(w, r, http.StatusBadRequest, "reports.tips.payee_name_invalid")
			return
		}
		// users is a shop-wide table the main till owns (ADR-0115): a payee
		// created only here would be pruned by the next admin-bundle pull
		// while this till's own payout rows still name it. A till that
		// follows one reuses a payee it holds; otherwise the create is
		// written through to the main till (ensure_payee, ut-docs#7310) and
		// the answered row stored here. Main till unreachable: refused, no
		// local write.
		if tillFollowsMain(r.Context(), d) {
			id, found, err := authRepo.FindPayee(r.Context(), label)
			if err != nil {
				payeeLabelError(w, r, err, "tips_payee_find")
				return
			}
			name, created := "", false
			if found {
				name = storedPayeeName(r, authRepo, id, label)
			} else {
				id, name, created, err = payeeWriteThrough(r.Context(), d, authRepo, label, getSessionUserID(r))
				var me *payeeMirrorError
				if errors.As(err, &me) {
					common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "reports.tips.error.save", "tips_payee_mirror", err)
					return
				}
				if err != nil {
					status, key := payeeSyncRefusal(err)
					common.LocalizedError(w, r, status, key)
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": id, "name": name, "created": created}, "error": nil})
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		id, created, err := authRepo.EnsurePayeeAudited(r.Context(), label, getSessionUserID(r), now)
		if err != nil {
			payeeLabelError(w, r, err, "tips_payee_create")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": id, "name": storedPayeeName(r, authRepo, id, label), "created": created}, "error": nil})
	})
	mux.HandleFunc("GET /api/reports/tips-suggestions", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "worker_allocation") {
			common.LocalizedError(w, r, http.StatusForbidden, "reports.tips.payee_forbidden")
			return
		}
		from := strings.TrimSpace(r.URL.Query().Get("from"))
		to := strings.TrimSpace(r.URL.Query().Get("to"))
		if !validTipsDate(from) || !validTipsDate(to) || from > to {
			http.Error(w, "from and to must be YYYY-MM-DD dates, from not after to", http.StatusBadRequest)
			return
		}

		var ans tipsSuggestAnswer
		ctx, cancel := context.WithTimeout(r.Context(), tipsSuggestTimeout)
		defer cancel()
		resp, ok, err := plugins.SharedBus(d.Db).AskPermitted(ctx, tipsSuggestEvent, tipsSuggestPermission,
			tipsSuggestPayload{From: from, To: to})
		// A plugin that errors or answers garbage means "no suggestion": the
		// manager types the amounts as before. Never an error screen.
		if err == nil && ok {
			if json.Unmarshal(resp, &ans) != nil {
				ans = tipsSuggestAnswer{}
			}
		}

		cur := httpx.ActiveCurrency()
		users, _ := authRepo.ListUsers(ctx)
		names := workerAllocationDisplayNames(httpx.RequestLocale(r), users)
		notTarget := map[string]bool{}
		for _, u := range users {
			if !data.IsPayoutTarget(u) {
				notTarget[u.ID] = true // not a payout target: a "Use" button would be dead
			}
		}
		var rows []tipsSuggestRow
		seen := map[string]bool{}
		for _, s := range ans.Suggestions {
			name, real := names[s.UserID]
			if !real || notTarget[s.UserID] || s.AmountMinor <= 0 || s.AmountMinor > maxTipsSuggestAmountMinor || seen[s.UserID] || len(rows) >= maxTipsSuggestRows {
				continue
			}
			seen[s.UserID] = true
			if name == "" {
				name = s.UserID
			}
			rows = append(rows, tipsSuggestRow{CashierID: s.UserID, Name: name, AmountMinor: s.AmountMinor,
				Plain: httpx.FormatMajorPlain(s.AmountMinor, cur.Decimals)})
		}
		var unmapped []tipsUnmappedRow
		for _, u := range ans.Unmapped {
			label := tipsSuggestLabel(u.Label)
			if u.AmountMinor > 0 && u.AmountMinor <= maxTipsSuggestAmountMinor && label != "" && len(unmapped) < maxTipsSuggestRows {
				unmapped = append(unmapped, tipsUnmappedRow{Label: label, AmountMinor: u.AmountMinor,
					Plain: httpx.FormatMajorPlain(u.AmountMinor, cur.Decimals)})
			}
		}
		httpx.RenderPartial("ui/partials/reports_tips_suggest.html", map[string]any{
			"Rows": rows, "Unmapped": unmapped, "From": from, "To": to,
		})(w, r)
	})
}

// tipsSuggestLabel drops control and format characters (incl. bidi
// overrides) from a plugin's unmapped label, trims it and cuts it to
// maxTipsSuggestLabelRunes runes.
func tipsSuggestLabel(raw string) string {
	var b strings.Builder
	n := 0
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			continue
		}
		if n == maxTipsSuggestLabelRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

func validTipsDate(s string) bool {
	if !eodDateRe.MatchString(s) {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// payeeLabelError answers a payee create/find failure: a refused name is a
// translated 400/409 the manager can act on, anything else a logged 500.
func payeeLabelError(w http.ResponseWriter, r *http.Request, err error, op string) {
	switch {
	case errors.Is(err, data.ErrPayeeNameHeldByUser):
		common.LocalizedError(w, r, http.StatusConflict, "reports.tips.payee_name_held")
	case errors.Is(err, data.ErrPayeeKeyHeldByLogin):
		common.LocalizedError(w, r, http.StatusConflict, "reports.tips.payee_key_held")
	case errors.Is(err, data.ErrPayeeNameInvalid):
		common.LocalizedError(w, r, http.StatusBadRequest, "reports.tips.payee_name_invalid")
	default:
		common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "reports.tips.error.save", op, err)
	}
}

// storedPayeeName is the name as the payee row holds it (normalised, or the
// existing payee's own spelling on a reuse), so the reuse note and the worker
// list never show the text that was posted (ut-docs#7306, R3). Falls back to
// the posted label only when the row cannot be read.
func storedPayeeName(r *http.Request, repo *data.AuthRepo, id, posted string) string {
	if u, ok, err := repo.GetUser(r.Context(), id); err == nil && ok && u.DisplayName != "" {
		return u.DisplayName
	}
	return posted
}
