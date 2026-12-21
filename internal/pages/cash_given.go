package pages

import (
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#8465 (owner 2026-12-16, we are live): the Pay tab's "Cash given"
// step. The one-tap Cash button still pays the exact amount; this panel asks
// what the customer handed over (a quick amount or a typed one), and the
// tender works out and records the change (pos.AssignCashChange). Offline-
// safe: it reads only the local basket and posts the local tender.

// cashQuickAmounts returns up to four round amounts above due that a customer
// is likely to hand over: the next multiple of 1, 2, 5, 10, 20, 50... major
// units, from a step of a tenth of the bill up to the first step at least the
// bill, plus one more. Any currency: the steps scale with the bill, so a rial
// bill gets rial-sized amounts.
func cashQuickAmounts(due money.Money, decimals int) []money.Money {
	if !due.IsPositive() {
		return nil
	}
	d := due.Minor()
	unit := int64(1)
	for i := 0; i < decimals; i++ {
		unit *= 10
	}
	minStep := (d + 9) / 10
	if minStep < unit {
		minStep = unit
	}
	var out []money.Money
	seen := map[int64]bool{}
	extra := false
	for base := unit; base > 0 && base < 1e15; base *= 10 {
		for _, m := range []int64{1, 2, 5} {
			s := base * m
			if s < minStep {
				continue
			}
			next := (d/s + 1) * s
			if !seen[next] {
				seen[next] = true
				out = append(out, money.FromMinor(next))
			}
			if extra || len(out) >= 4 {
				return out
			}
			if s >= d {
				extra = true
			}
		}
	}
	return out
}

type cashGivenQuick struct {
	Amount money.Money
	Change money.Money
}

type cashGivenView struct {
	Method   string
	Due      money.Money
	Quick    []cashGivenQuick
	Decimals int
}

func registerCashGiven(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/pos/cash-given", func(w http.ResponseWriter, r *http.Request) {
		method := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("method")))
		if method == "" {
			method = "cash"
		}
		cash, err := data.NewPOSRepo(d.Db).CashMethodIDs(r.Context())
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "pos.error.server", "cash-given", err)
			return
		}
		if !cash[method] {
			http.Error(w, "not a cash method", http.StatusBadRequest)
			return
		}
		due := d.Engine.Basket().Total
		decimals := httpx.ActiveCurrency().Decimals
		view := cashGivenView{Method: method, Due: due, Decimals: decimals}
		for _, a := range cashQuickAmounts(due, decimals) {
			view.Quick = append(view.Quick, cashGivenQuick{Amount: a, Change: a.Sub(due)})
		}
		httpx.RenderPartial("ui/partials/cash_given.html", view)(w, r)
	})
}
